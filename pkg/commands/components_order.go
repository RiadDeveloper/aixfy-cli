package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// applyComponentOrder reorders the components.json file at path so the
// components named in order appear first, in that order; components not
// named keep their original relative order after them. Names that match
// no component are reported through warn (may be nil) and ignored.
// An empty order leaves the file untouched, so projects without a
// `components:` list in aixfy.yml build byte-identically to before.
// Entries are reordered as raw JSON, so each component's bytes are
// preserved exactly — only the order changes.
func applyComponentOrder(path string, order []string, warn func(string)) error {
	if len(order) == 0 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil {
		return fmt.Errorf("parse components.json: %w", err)
	}
	type named struct {
		Name string `json:"name"`
	}
	index := make(map[string]int, len(entries))
	for i, e := range entries {
		var n named
		if json.Unmarshal(e, &n) == nil && n.Name != "" {
			if _, dup := index[n.Name]; !dup {
				index[n.Name] = i
			}
		}
	}
	placed := make([]bool, len(entries))
	ordered := make([]json.RawMessage, 0, len(entries))
	for _, name := range order {
		i, ok := index[name]
		if !ok {
			if warn != nil {
				warn(fmt.Sprintf("components: no component named %q — ignoring it", name))
			}
			continue
		}
		if placed[i] {
			continue
		}
		placed[i] = true
		ordered = append(ordered, entries[i])
	}
	for i, e := range entries {
		if !placed[i] {
			ordered = append(ordered, e)
		}
	}
	// Join the raw entries back together instead of re-marshalling:
	// each component's bytes stay exactly as the processor wrote
	// them, so only the order changes.
	var b strings.Builder
	b.WriteString("[\n")
	for i, e := range ordered {
		if i > 0 {
			b.WriteString(",\n")
		}
		b.Write(e)
	}
	b.WriteString("\n]\n")
	// Write to a temp file in the same directory and rename it into
	// place: a kill mid-write must never leave a corrupt
	// components.json in the build dir (same pattern as copyFile in
	// build.go).
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".components-order-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write([]byte(b.String())); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0644); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
