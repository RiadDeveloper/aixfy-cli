package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// applyComponentOrder reorders the components.json file at path so the
// components named in order appear first, in that order; components not
// named keep their original relative order after them. Names that match
// no component are reported through warn (may be nil) and ignored.
// An empty order — or an order the file already satisfies — leaves
// the file untouched, byte for byte. Entries are reordered through
// the JSON scanner's splice, so every byte outside the component
// spans (brackets, commas, indentation) is copied verbatim: only
// the order changes. The old RawMessage re-join claimed the same
// but dropped the leading indent of every entry, so a
// pretty-printed components.json came back flattened.
func applyComponentOrder(path string, order []string, warn func(string)) error {
	if len(order) == 0 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	s := &jsonScanner{data: data}
	s.skipWS()
	if s.pos >= len(data) || data[s.pos] != '[' {
		return fmt.Errorf("parse components.json: top level is not an array")
	}
	s.pos++
	elems, err := s.arrayElementSpans()
	if err != nil {
		return fmt.Errorf("parse components.json: %w", err)
	}
	type named struct {
		Name string `json:"name"`
	}
	index := make(map[string]int, len(elems))
	for i, sp := range elems {
		var n named
		if json.Unmarshal(data[sp.start:sp.end], &n) == nil && n.Name != "" {
			if _, dup := index[n.Name]; !dup {
				index[n.Name] = i
			}
		}
	}
	placed := make([]bool, len(elems))
	perm := make([]int, 0, len(elems))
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
		perm = append(perm, i)
	}
	for i := range elems {
		if !placed[i] {
			perm = append(perm, i)
		}
	}
	// Already in the requested order: leave the file untouched.
	identity := true
	for i, idx := range perm {
		if idx != i {
			identity = false
			break
		}
	}
	if identity {
		return nil
	}
	// Reorder through splice: the separator between two elements
	// is reused from the first one, so a file whose separators
	// differ between entries is normalised to the first — the
	// entries themselves and everything around them stay verbatim.
	reordered, err := s.splice(elems, func(elem []byte) ([]byte, error) { return elem, nil }, perm)
	if err != nil {
		return err
	}
	return replaceFileAtomic(path, reordered)
}

// syncDirBestEffort flushes a directory to disk after a rename, so
// the rename itself survives a crash — not just the file content
// (tmp.Sync covers the content). Best-effort on purpose: the content
// is already synced, so a failed dir sync only risks falling back
// to the previous file — a safe state — never a torn one. Returning
// an error here would be worse: the rename already happened, so a
// caller that treats the error as "did not happen" would roll back
// a file that is already in place.
func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// replaceFileAtomic writes data to path through a temp file in the
// same directory and renames it into place: a kill mid-write must
// never leave a corrupt components.json in the build dir (same
// pattern as copyFile in build.go).
func replaceFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".components-order-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	// FIMP-22: flush the content to disk before the rename (same
	// tmp.Sync-before-Close as WriteLastBuild, D-P2-38): without
	// it a crash can leave a zero-length file behind after the
	// rename, even though the write "succeeded".
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// CreateTemp makes the temp file 0600; without a chmod the
	// renamed file ends up 0600. Preserve the mode the file
	// already had, or 0644 for a new file, so a replace never
	// silently changes who can read it.
	mode := os.FileMode(0644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	syncDirBestEffort(dir)
	return nil
}

// blockSortKeys are the per-component arrays in components.json that
// hold blocks: methods, events and blockProperties (the property
// getter/setter blocks — the processor merges a property's getter
// and setter into one blockProperties entry, so it sorts as one
// item). The Designer `properties` list is not a block list — it
// holds Designer-panel settings with no block — so it is left
// alone, as is the order of the components themselves.
var blockSortKeys = map[string]bool{
	"methods":         true,
	"events":          true,
	"blockProperties": true,
}

// applyAlphabeticalBlockOrder sorts each component's methods, events
// and blockProperties alphabetically by name (case-insensitive,
// stable) inside components.json at path, so the docs, the block
// images and the Designer flyout all show the blocks A–Z — they all
// read their order from this file. Entries keep their exact bytes:
// only their order changes. A file that is already sorted is left
// untouched.
func applyAlphabeticalBlockOrder(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !json.Valid(data) {
		return fmt.Errorf("parse components.json: invalid JSON")
	}
	sorted, err := sortBlockArraysInComponentsJSON(data)
	if err != nil {
		return err
	}
	if bytes.Equal(sorted, data) {
		return nil
	}
	return replaceFileAtomic(path, sorted)
}

// sortBlockArraysInComponentsJSON returns data with every
// component's block arrays sorted, preserving every other byte.
// data must be a JSON array of component objects.
func sortBlockArraysInComponentsJSON(data []byte) ([]byte, error) {
	s := &jsonScanner{data: data}
	s.skipWS()
	if s.pos >= len(data) || data[s.pos] != '[' {
		return nil, fmt.Errorf("parse components.json: top level is not an array")
	}
	s.pos++
	elems, err := s.arrayElementSpans()
	if err != nil {
		return nil, fmt.Errorf("parse components.json: %w", err)
	}
	return s.splice(elems, func(elem []byte) ([]byte, error) {
		return sortComponentBlockArrays(elem)
	})
}

// sortComponentBlockArrays returns one component object with its
// block arrays sorted, preserving every other byte. A value that is
// not an object is returned unchanged.
func sortComponentBlockArrays(comp []byte) ([]byte, error) {
	s := &jsonScanner{data: comp}
	s.skipWS()
	if s.pos >= len(comp) || comp[s.pos] != '{' {
		return comp, nil
	}
	return spliceObjectBlockArrays(comp)
}

// spliceObjectBlockArrays walks one component object and returns it
// with the block arrays sorted, preserving every other byte:
// whitespace, commas and member order are copied verbatim.
func spliceObjectBlockArrays(comp []byte) ([]byte, error) {
	s := &jsonScanner{data: comp}
	s.skipWS()
	s.pos++ // '{'
	var out bytes.Buffer
	out.Write(comp[:s.pos])
	// copyFrom is the offset up to which the output has been
	// written; the gap to the next member (whitespace, comma) is
	// copied verbatim when the member is written.
	copyFrom := s.pos
	for {
		s.skipWS()
		if s.pos >= len(comp) {
			return nil, fmt.Errorf("parse components.json: unterminated object")
		}
		if comp[s.pos] == '}' {
			out.Write(comp[copyFrom:])
			return out.Bytes(), nil
		}
		if comp[s.pos] == ',' {
			s.pos++
			s.skipWS()
			if s.pos >= len(comp) || comp[s.pos] == '}' {
				return nil, fmt.Errorf("parse components.json: trailing comma in object")
			}
		}
		memberStart := s.pos
		key, _, err := s.stringValue()
		if err != nil {
			return nil, fmt.Errorf("parse components.json: %w", err)
		}
		s.skipWS()
		if s.pos >= len(comp) || comp[s.pos] != ':' {
			return nil, fmt.Errorf("parse components.json: expected ':' after object key")
		}
		s.pos++
		s.skipWS()
		valStart := s.pos
		valEnd, err := s.valueEnd()
		if err != nil {
			return nil, fmt.Errorf("parse components.json: %w", err)
		}
		value := comp[valStart:valEnd]
		if blockSortKeys[key] {
			sorted, err := sortNamedJSONArray(value)
			if err != nil {
				return nil, err
			}
			value = sorted
		}
		out.Write(comp[copyFrom:memberStart])
		out.Write(comp[memberStart:valStart])
		out.Write(value)
		copyFrom = valEnd
		s.pos = valEnd
	}
}

// sortNamedJSONArray sorts the objects of a JSON array by their
// "name" field, case-insensitively, keeping the original relative
// order of equal names (stable sort). Every entry keeps its exact
// bytes and the separators around them are reused, so an already
// sorted array comes back byte-identical. A value that is not an
// array, or an array with fewer than two entries, is returned
// unchanged.
func sortNamedJSONArray(arr []byte) ([]byte, error) {
	s := &jsonScanner{data: arr}
	s.skipWS()
	if s.pos >= len(arr) || arr[s.pos] != '[' {
		return arr, nil
	}
	s.pos++
	elems, err := s.arrayElementSpans()
	if err != nil {
		return nil, fmt.Errorf("parse components.json: %w", err)
	}
	if len(elems) < 2 {
		return arr, nil
	}
	order := make([]int, len(elems))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		return strings.ToLower(blockEntryName(arr[elems[order[a]].start:elems[order[a]].end])) <
			strings.ToLower(blockEntryName(arr[elems[order[b]].start:elems[order[b]].end]))
	})
	sorted := true
	for i, idx := range order {
		if idx != i {
			sorted = false
			break
		}
	}
	if sorted {
		return arr, nil
	}
	return s.splice(elems, func(elem []byte) ([]byte, error) { return elem, nil }, order)
}

// blockEntryName returns the "name" field of one block entry. An
// entry without a name sorts first, stably — it is never dropped
// or rewritten.
func blockEntryName(entry []byte) string {
	var named struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(entry, &named)
	return named.Name
}

// jsonSpan is the byte span [start, end) of one JSON value inside
// the scanned input.
type jsonSpan struct {
	start, end int
}

// jsonScanner walks JSON bytes and records the exact spans of
// values, so callers can reorder entries without re-marshalling
// anything: every byte outside the reordered entries is copied
// verbatim.
type jsonScanner struct {
	data []byte
	pos  int
}

func (s *jsonScanner) skipWS() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\n', '\r':
			s.pos++
		default:
			return
		}
	}
}

// valueEnd parses one JSON value starting at s.pos (after
// whitespace) and returns the offset just past it.
func (s *jsonScanner) valueEnd() (int, error) {
	if s.pos >= len(s.data) {
		return 0, fmt.Errorf("unexpected end of input")
	}
	switch c := s.data[s.pos]; {
	case c == '{':
		return s.objectEnd()
	case c == '[':
		return s.arrayEnd()
	case c == '"':
		_, end, err := s.stringValue()
		return end, err
	case c == 't':
		return s.literalEnd("true")
	case c == 'f':
		return s.literalEnd("false")
	case c == 'n':
		return s.literalEnd("null")
	default:
		return s.numberEnd()
	}
}

// objectEnd parses an object starting at s.pos ('{') and returns
// the offset just past its closing brace.
func (s *jsonScanner) objectEnd() (int, error) {
	s.pos++ // '{'
	s.skipWS()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		return s.pos, nil
	}
	for {
		s.skipWS()
		if _, _, err := s.stringValue(); err != nil {
			return 0, err
		}
		s.skipWS()
		if s.pos >= len(s.data) || s.data[s.pos] != ':' {
			return 0, fmt.Errorf("expected ':' in object")
		}
		s.pos++
		s.skipWS()
		if _, err := s.valueEnd(); err != nil {
			return 0, err
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return 0, fmt.Errorf("unterminated object")
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case '}':
			s.pos++
			return s.pos, nil
		default:
			return 0, fmt.Errorf("expected ',' or '}' in object")
		}
	}
}

// arrayEnd parses an array starting at s.pos ('[') and returns the
// offset just past its closing bracket.
func (s *jsonScanner) arrayEnd() (int, error) {
	s.pos++ // '['
	s.skipWS()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		return s.pos, nil
	}
	for {
		s.skipWS()
		if _, err := s.valueEnd(); err != nil {
			return 0, err
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return 0, fmt.Errorf("unterminated array")
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case ']':
			s.pos++
			return s.pos, nil
		default:
			return 0, fmt.Errorf("expected ',' or ']' in array")
		}
	}
}

// arrayElementSpans returns the spans of the elements of the array
// whose '[' s.pos has just moved past. s.pos ends just past the
// closing ']'.
func (s *jsonScanner) arrayElementSpans() ([]jsonSpan, error) {
	var spans []jsonSpan
	s.skipWS()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		return spans, nil
	}
	for {
		s.skipWS()
		start := s.pos
		end, err := s.valueEnd()
		if err != nil {
			return nil, err
		}
		spans = append(spans, jsonSpan{start: start, end: end})
		s.skipWS()
		if s.pos >= len(s.data) {
			return nil, fmt.Errorf("unterminated array")
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case ']':
			s.pos++
			return spans, nil
		default:
			return nil, fmt.Errorf("expected ',' or ']' in array")
		}
	}
}

// stringValue parses a JSON string starting at s.pos ('"') and
// returns its decoded value and the offset just past its closing
// quote.
func (s *jsonScanner) stringValue() (string, int, error) {
	if s.pos >= len(s.data) || s.data[s.pos] != '"' {
		return "", 0, fmt.Errorf("expected string")
	}
	// Find the closing quote, honouring backslash escapes, then
	// let encoding/json decode the literal.
	i := s.pos + 1
	for i < len(s.data) {
		switch s.data[i] {
		case '\\':
			i += 2
		case '"':
			var str string
			if err := json.Unmarshal(s.data[s.pos:i+1], &str); err != nil {
				return "", 0, err
			}
			s.pos = i + 1
			return str, s.pos, nil
		default:
			i++
		}
	}
	return "", 0, fmt.Errorf("unterminated string")
}

// literalEnd parses a JSON literal (true, false, null) starting at
// s.pos and returns the offset just past it.
func (s *jsonScanner) literalEnd(lit string) (int, error) {
	if s.pos+len(lit) > len(s.data) || string(s.data[s.pos:s.pos+len(lit)]) != lit {
		return 0, fmt.Errorf("invalid literal, want %s", lit)
	}
	s.pos += len(lit)
	return s.pos, nil
}

// numberEnd parses a JSON number starting at s.pos and returns the
// offset just past it.
func (s *jsonScanner) numberEnd() (int, error) {
	start := s.pos
	for s.pos < len(s.data) {
		switch c := s.data[s.pos]; {
		case c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E' ||
			(c >= '0' && c <= '9'):
			s.pos++
		default:
			if s.pos == start {
				return 0, fmt.Errorf("invalid JSON value at offset %d", start)
			}
			return s.pos, nil
		}
	}
	if s.pos == start {
		return 0, fmt.Errorf("invalid JSON value at offset %d", start)
	}
	return s.pos, nil
}

// splice rebuilds the scanned input with each element span
// replaced by rewrite(elem). Bytes outside the spans — brackets,
// commas, whitespace — are copied verbatim. When order is given,
// the rewritten elements are emitted in that order (a permutation
// of the element indexes); otherwise they keep their order.
func (s *jsonScanner) splice(elems []jsonSpan, rewrite func(elem []byte) ([]byte, error), order ...[]int) ([]byte, error) {
	if len(elems) == 0 {
		return s.data, nil
	}
	idxs := make([]int, len(elems))
	for i := range idxs {
		idxs[i] = i
	}
	if len(order) > 0 {
		idxs = order[0]
	}
	rewritten := make([][]byte, len(elems))
	for i, sp := range elems {
		r, err := rewrite(s.data[sp.start:sp.end])
		if err != nil {
			return nil, err
		}
		rewritten[i] = r
	}
	var out bytes.Buffer
	// Everything before the first element (the opening bracket
	// and its indent) is copied verbatim.
	out.Write(s.data[:elems[0].start])
	for i, idx := range idxs {
		if i > 0 {
			// The separator between two elements: reuse the one
			// that followed the first element in the original.
			out.Write(s.data[elems[0].end:elems[1].start])
		}
		out.Write(rewritten[idx])
	}
	// Everything after the last element (its indent and the
	// closing bracket) is copied verbatim.
	out.Write(s.data[elems[len(elems)-1].end:])
	return out.Bytes(), nil
}
