package utils

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Conversion accuracy for rush.yml / fast.yml (2026-12-23 audit):
// whatever the author wrote, however they wrote it — quoting
// style, key order, key capitalisation, flow or block lists, a
// single value where a list belongs, quoted numbers/booleans,
// anchors, merge keys, extra/unknown keys, nested variants —
// must be read exactly and land in aixfy.yml in Aixfy format.
// Nothing is dropped silently and nothing is changed silently:
// a key Aixfy understands is written live, a key it does not is
// preserved verbatim as a comment block at the end of aixfy.yml
// and named in a loud warning, and a value that cannot be
// carried live (it would make aixfy.yml fail to load) is
// preserved the same way instead of being written broken.
//
// This file is the shared machinery: parse to a yaml.Node tree
// (order preserved), normalise keys/values in place, then split
// the tree into handled keys (the caller's struct), live
// pass-through keys (Aixfy keys written verbatim) and preserved
// keys (commented out, warned about).

type ymlKind int

const (
	kindAny ymlKind = iota
	kindBool
	kindInt
	kindString
	kindList // list of strings; a single scalar wraps
	kindMap
)

// preservedYML is one key (or nested key path) kept as a comment
// in aixfy.yml because Aixfy has no live equivalent for it.
type preservedYML struct {
	path string     // e.g. "default_args" or "build.release.strip"
	node *yaml.Node // single-key mapping to render
	why  string     // optional reason, shown in the warning
}

type migrateYML struct {
	label     string // "fast.yml" / "rush.yml", for messages
	minSdk    int    // effective min_sdk, for compile_sdk validation
	root      *yaml.Node
	live      []string
	preserved []preservedYML
	notes     []string
}

// parseMigrateYML parses data into an ordered mapping tree.
// A second YAML document, a non-mapping root and duplicate keys
// (at any level) are loud errors: the old struct Unmarshal
// silently ignored every document after the first, and a
// duplicate key silently overwrote the earlier value.
func parseMigrateYML(data []byte, label string) (*migrateYML, error) {
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if err == io.EOF {
			return &migrateYML{label: label, root: emptyMapping()}, nil
		}
		return nil, fmt.Errorf("failed to parse %s: %v", label, err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != nil && err != io.EOF {
		return nil, fmt.Errorf("failed to parse %s: %v", label, err)
	} else if err == nil && !isEmptyNode(&extra) {
		return nil, fmt.Errorf("invalid %s: more than one YAML document (only a single document is supported) — merge them into one", label)
	}
	root := &doc
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return &migrateYML{label: label, root: emptyMapping()}, nil
		}
		root = root.Content[0]
	}
	if isNullNode(root) {
		return &migrateYML{label: label, root: emptyMapping()}, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("invalid %s: expected a mapping of keys at the top level", label)
	}
	m := &migrateYML{label: label, root: root}
	if err := m.prepare(root, ""); err != nil {
		return nil, err
	}
	return m, nil
}

func emptyMapping() *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
}

func isNullNode(n *yaml.Node) bool {
	return n == nil || n.Kind == 0 || (n.Tag == "!!null")
}

func isEmptyNode(n *yaml.Node) bool {
	if n == nil || n.Kind == 0 {
		return true
	}
	if n.Kind == yaml.DocumentNode {
		return len(n.Content) == 0 || isEmptyNode(n.Content[0])
	}
	return isNullNode(n) && n.Value == ""
}

// prepare expands merge keys, resolves aliases to deep copies
// (so a preserved key never renders as a dangling *anchor) and
// rejects duplicate keys at every mapping level.
func (m *migrateYML) prepare(n *yaml.Node, path string) error {
	switch n.Kind {
	case yaml.MappingNode:
		// Expand `<<` merge keys first: merged entries are real
		// config and must not vanish behind the merge.
		var content []*yaml.Node
		present := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value != "<<" {
				present[n.Content[i].Value] = true
			}
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Value != "<<" {
				content = append(content, k, v)
				continue
			}
			src := v
			if src.Kind == yaml.AliasNode {
				src = src.Alias
			}
			var maps []*yaml.Node
			if src != nil && src.Kind == yaml.MappingNode {
				maps = []*yaml.Node{src}
			} else if src != nil && src.Kind == yaml.SequenceNode {
				for _, item := range src.Content {
					if item.Kind == yaml.AliasNode {
						item = item.Alias
					}
					if item != nil && item.Kind == yaml.MappingNode {
						maps = append(maps, item)
					}
				}
			}
			if len(maps) == 0 {
				return fmt.Errorf("invalid %s: merge key << at %s does not name a mapping", m.label, pathOrRoot(path))
			}
			for _, mm := range maps {
				for j := 0; j+1 < len(mm.Content); j += 2 {
					mk := mm.Content[j].Value
					if present[mk] {
						continue // explicit key wins, as YAML says
					}
					present[mk] = true
					content = append(content, cloneNode(mm.Content[j]), cloneNode(mm.Content[j+1]))
				}
			}
		}
		n.Content = content
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode {
				return fmt.Errorf("invalid %s: non-scalar key at %s", m.label, pathOrRoot(path))
			}
			if line, dup := seen[k.Value]; dup {
				return fmt.Errorf("invalid %s: key %q is defined twice (lines %d and %d) — keep one", m.label, joinPath(path, k.Value), line, k.Line)
			}
			seen[k.Value] = k.Line
			if err := m.prepareValue(n.Content[i+1], joinPath(path, k.Value)); err != nil {
				return err
			}
			// prepareValue may have replaced an alias in place.
			n.Content[i+1] = resolvedNode(n.Content[i+1])
		}
	case yaml.SequenceNode:
		for i, item := range n.Content {
			if err := m.prepareValue(item, path); err != nil {
				return err
			}
			n.Content[i] = resolvedNode(item)
		}
	}
	return nil
}

func (m *migrateYML) prepareValue(n *yaml.Node, path string) error {
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return fmt.Errorf("invalid %s: dangling alias at %s", m.label, path)
		}
		clone := cloneNode(n.Alias)
		*n = *clone
	}
	return m.prepare(n, path)
}

func resolvedNode(n *yaml.Node) *yaml.Node { return n }

func cloneNode(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		return cloneNode(n.Alias)
	}
	c := *n
	c.Alias = nil
	c.Anchor = ""
	if n.Content != nil {
		c.Content = make([]*yaml.Node, len(n.Content))
		for i, ch := range n.Content {
			c.Content[i] = cloneNode(ch)
		}
	}
	return &c
}

func pathOrRoot(p string) string {
	if p == "" {
		return "the top level"
	}
	return p
}

func joinPath(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}

// get returns the value node for a top-level key, or nil.
func (m *migrateYML) get(key string) *yaml.Node {
	return mapGet(m.root, key)
}

func mapGet(mapNode *yaml.Node, key string) *yaml.Node {
	if mapNode == nil || mapNode.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		if mapNode.Content[i].Value == key {
			return mapNode.Content[i+1]
		}
	}
	return nil
}

func mapSet(mapNode *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		if mapNode.Content[i].Value == key {
			mapNode.Content[i+1] = value
			return
		}
	}
	mapNode.Content = append(mapNode.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

func mapDelete(mapNode *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		if mapNode.Content[i].Value == key {
			v := mapNode.Content[i+1]
			mapNode.Content = append(mapNode.Content[:i], mapNode.Content[i+2:]...)
			return v
		}
	}
	return nil
}

func mapKeys(mapNode *yaml.Node) []string {
	var keys []string
	if mapNode == nil {
		return keys
	}
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		keys = append(keys, mapNode.Content[i].Value)
	}
	return keys
}

// normalize renames top-level keys to their canonical spelling
// (aliases maps a lower-cased written key to the canonical key,
// so Min_SDK / r8 / Author read exactly like min_sdk / R8 /
// author) and coerces each known key's value to its kind
// (quoted "21" / "true", a single value where a list belongs,
// 21.0 for an int). Two written keys landing on the same
// canonical key are a loud error, never a silent overwrite.
// A fractional number for an int key is a loud error, never a
// silent truncation.
func (m *migrateYML) normalize(aliases map[string]string, kinds map[string]ymlKind) error {
	return m.normalizeMap(m.root, "", aliases, kinds)
}

func (m *migrateYML) normalizeMap(mapNode *yaml.Node, path string, aliases map[string]string, kinds map[string]ymlKind) error {
	seen := map[string]string{} // canonical -> written
	for i := 0; i+1 < len(mapNode.Content); i += 2 {
		k := mapNode.Content[i]
		canonical, known := aliases[strings.ToLower(k.Value)]
		if !known {
			continue
		}
		if prev, dup := seen[canonical]; dup {
			return fmt.Errorf("invalid %s: keys %q and %q both set %s — keep one", m.label, prev, k.Value, joinPath(path, canonical))
		}
		seen[canonical] = k.Value
		k.Value = canonical
		k.Tag = "!!str"
		if kind, ok := kinds[canonical]; ok {
			if err := coerceNode(mapNode.Content[i+1], kind, m.label, joinPath(path, canonical)); err != nil {
				return err
			}
		}
	}
	return nil
}

func coerceNode(n *yaml.Node, kind ymlKind, label, path string) error {
	if isNullNode(n) || kind == kindAny {
		return nil
	}
	switch kind {
	case kindBool:
		if n.Kind != yaml.ScalarNode {
			return fmt.Errorf("invalid %s: %s must be true or false", label, path)
		}
		if n.Tag == "!!bool" {
			return nil
		}
		switch strings.ToLower(strings.TrimSpace(n.Value)) {
		case "true", "yes", "on", "1":
			n.Tag, n.Value, n.Style = "!!bool", "true", 0
		case "false", "no", "off", "0":
			n.Tag, n.Value, n.Style = "!!bool", "false", 0
		default:
			return fmt.Errorf("invalid %s: %s must be true or false, got %q", label, path, n.Value)
		}
	case kindInt:
		if n.Kind != yaml.ScalarNode {
			return fmt.Errorf("invalid %s: %s must be a whole number", label, path)
		}
		if n.Tag == "!!int" {
			return nil
		}
		if v, err := strconv.ParseInt(strings.TrimSpace(n.Value), 0, 64); err == nil {
			n.Tag, n.Value, n.Style = "!!int", strconv.FormatInt(v, 10), 0
			return nil
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(n.Value), 64); err == nil {
			if f == float64(int64(f)) {
				n.Tag, n.Value, n.Style = "!!int", strconv.FormatInt(int64(f), 10), 0
				return nil
			}
			return fmt.Errorf("invalid %s: %s must be a whole number, got %q", label, path, n.Value)
		}
		return fmt.Errorf("invalid %s: %s must be a whole number, got %q", label, path, n.Value)
	case kindString:
		if n.Kind != yaml.ScalarNode {
			return fmt.Errorf("invalid %s: %s must be a single value", label, path)
		}
		// Keep the written text exactly (1.10 stays 1.10), as a string.
		n.Tag = "!!str"
	case kindList:
		if n.Kind == yaml.ScalarNode {
			item := cloneNode(n)
			item.Tag = "!!str"
			*n = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{item}}
			return nil
		}
		if n.Kind != yaml.SequenceNode {
			return fmt.Errorf("invalid %s: %s must be a list", label, path)
		}
		for _, item := range n.Content {
			if item.Kind != yaml.ScalarNode {
				return fmt.Errorf("invalid %s: %s entries must be single values", label, path)
			}
			item.Tag = "!!str"
		}
	case kindMap:
		if n.Kind != yaml.MappingNode {
			return fmt.Errorf("invalid %s: %s must be a mapping", label, path)
		}
	}
	return nil
}

// Value helpers, valid after normalize/coerce. A null value
// reads as absent.
func nodeString(n *yaml.Node) (string, bool) {
	if n == nil || isNullNode(n) || n.Kind != yaml.ScalarNode {
		return "", false
	}
	return n.Value, true
}

func nodeBool(n *yaml.Node) (bool, bool) {
	if n == nil || isNullNode(n) {
		return false, false
	}
	return n.Value == "true", true
}

func nodeInt(n *yaml.Node) (int, bool) {
	if n == nil || isNullNode(n) {
		return 0, false
	}
	v, err := strconv.Atoi(n.Value)
	return v, err == nil
}

func nodeList(n *yaml.Node) ([]string, bool) {
	if n == nil || isNullNode(n) {
		return nil, false
	}
	if n.Kind == yaml.ScalarNode {
		return []string{n.Value}, true
	}
	if n.Kind != yaml.SequenceNode {
		return nil, false
	}
	out := make([]string, 0, len(n.Content))
	for _, item := range n.Content {
		out = append(out, item.Value)
	}
	return out, true
}

func boolNode(v bool) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(v)}
}

func stringNode(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func listNode(items []string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, it := range items {
		n.Content = append(n.Content, stringNode(it))
	}
	return n
}

// note records a loud, user-visible migration note. Notes print
// immediately (stderr, like the existing migration warnings) so
// they are seen even if a later step fails.
func (m *migrateYML) note(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	m.notes = append(m.notes, msg)
	fmt.Fprintf(os.Stderr, "note: %s\n", msg)
}

// preserve moves a top-level key into the preserved comment
// block and removes it from the tree.
func (m *migrateYML) preserve(key, why string) {
	v := mapDelete(m.root, key)
	if v == nil {
		return
	}
	m.preserveNode(key, key, v, why)
}

func (m *migrateYML) preserveNode(path, key string, value *yaml.Node, why string) {
	single := emptyMapping()
	single.Content = []*yaml.Node{stringNode(key), cloneNode(value)}
	m.preserved = append(m.preserved, preservedYML{path: path, node: single, why: why})
}

// preserveNested extracts unknown sub-keys of a mapping key
// (build.release.*, version.*, assets.*, kotlin.*, native.*)
// into the preserved block as parent: {sub: ...}, leaving only
// the known sub-keys in the tree. Nested capitalisation is
// normalised through aliases first.
func (m *migrateYML) preserveNested(parent string, aliases map[string]string, kinds map[string]ymlKind) error {
	node := m.get(parent)
	if node == nil || isNullNode(node) {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return nil // caller's shape handling deals with it
	}
	if err := m.normalizeMap(node, parent, aliases, kinds); err != nil {
		return err
	}
	known := map[string]bool{}
	for _, canonical := range aliases {
		known[canonical] = true
	}
	var unknown []*yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		if !known[node.Content[i].Value] {
			unknown = append(unknown, node.Content[i], node.Content[i+1])
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	kept := node.Content[:0]
	for i := 0; i+1 < len(node.Content); i += 2 {
		if known[node.Content[i].Value] {
			kept = append(kept, node.Content[i], node.Content[i+1])
		}
	}
	node.Content = kept
	inner := emptyMapping()
	inner.Content = unknown
	var subKeys []string
	for i := 0; i+1 < len(unknown); i += 2 {
		subKeys = append(subKeys, unknown[i].Value)
	}
	m.preserveNode(parent+"."+strings.Join(subKeys, ","), parent, inner, "unknown sub-key(s) under "+parent)
	return nil
}

// aixfyPassthrough lists Aixfy keys a Rush/Fast project may
// already carry (both tools share much of the vocabulary) that
// are written live into aixfy.yml verbatim. Keys the scaffold
// writes itself (version, min_sdk, authors, dependencies,
// provided_dependencies, repositories, assets, proguard,
// deannonate, R8, desugar_dex, gen_docs, shadow_blocks,
// auto_version, filter_mit_classes, desugar, kotlin) are NOT
// here — the callers route those through the scaffold/extras so
// no key is ever written twice.
var aixfyPassthrough = map[string]ymlKind{
	"name":              kindString,
	"package":           kindString,
	"language":          kindString,
	"homepage":          kindString,
	"license":           kindString,
	"obfuscate_strings": kindBool,
	"desugar_jdk_libs":  kindBool,
	"desugar_sources":   kindBool,
	"desugar_deps":      kindBool,
	"collect_rules":     kindBool,
	"versioned_aix":     kindBool,
	"optimize_aars":     kindBool,
	"xtend":             kindBool,
	"compile_sdk":       kindInt,
	"java_version":      kindInt,
	"resolver":          kindString,
	"target_platform":   kindString,
	"java_home":         kindString,
	"shared_deps":       kindList,
	"excludes":          kindList,
	"app_assets":        kindList,
	"xmls":              kindList,
	"components":        kindList,
	"override":          kindList,
	"relocate":          kindList,
	"repackage_aars":    kindList,
	"original_names":    kindList,
	"native":            kindMap,
}

// finish splits whatever is left in the tree: handled keys stay
// (the caller already read them), Aixfy pass-through keys are
// written live, everything else is preserved as a comment and
// named in a warning. A pass-through value Aixfy would reject
// at load time (resolver: banana, java_version: 9, a native:
// block with unknown sub-keys...) is preserved instead of
// written live-and-broken, with the reason in the warning.
func (m *migrateYML) finish(handled map[string]bool) error {
	for _, key := range mapKeys(m.root) {
		if handled[key] {
			continue
		}
		kind, isPassthrough := aixfyPassthrough[key]
		if !isPassthrough {
			m.preserve(key, "Aixfy has no equivalent setting")
			continue
		}
		node := m.get(key)
		if isNullNode(node) {
			mapDelete(m.root, key)
			continue
		}
		if err := coerceNode(node, kind, m.label, key); err != nil {
			m.preserve(key, err.Error())
			continue
		}
		if why := m.validatePassthrough(key, node); why != "" {
			m.preserve(key, why)
			continue
		}
		if key == "native" {
			if err := m.finishNative(node); err != nil {
				return err
			}
			if len(node.Content) == 0 {
				mapDelete(m.root, key)
				continue
			}
		}
		m.live = append(m.live, renderYMLKey(key, node)...)
		mapDelete(m.root, key)
	}
	if len(m.preserved) > 0 {
		paths := make([]string, 0, len(m.preserved))
		for _, p := range m.preserved {
			paths = append(paths, p.path)
		}
		sort.Strings(paths)
		fmt.Fprintf(os.Stderr, "warning: %s setting(s) %s have no Aixfy equivalent — preserved as comments at the end of aixfy.yml, not applied; review them before building\n",
			m.label, strings.Join(paths, ", "))
	}
	return nil
}

// validatePassthrough mirrors the value checks Aixfy's config
// loader applies, so a carried-over value never makes the
// migrated aixfy.yml unloadable. Returns "" when live is safe.
func (m *migrateYML) validatePassthrough(key string, node *yaml.Node) string {
	switch key {
	case "resolver":
		if v, _ := nodeString(node); v != "gradle" && v != "maven" {
			return fmt.Sprintf("resolver %q is not supported by Aixfy (want gradle or maven)", v)
		}
	case "target_platform":
		v, _ := nodeString(node)
		norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(v)), " ", "")
		switch norm {
		case "appinventor", "kodular", "niotron", "androidbuilder":
			node.Value = norm // Fast writes AppInventor/Kodular capitalised
		default:
			return fmt.Sprintf("target_platform %q is not supported by Aixfy", v)
		}
	case "compile_sdk":
		if v, ok := nodeInt(node); !ok || v < 0 || v > 37 {
			return "compile_sdk is out of range (0 = default, or 1-37)"
		} else if v != 0 && m.minSdk > 0 && v < m.minSdk {
			return fmt.Sprintf("compile_sdk %d is below min_sdk %d", v, m.minSdk)
		}
	case "java_version":
		if v, ok := nodeInt(node); !ok || (v != 11 && v != 17 && v != 21) {
			return "Aixfy java_version accepts only 11, 17 or 21 (omit it for Java 8)"
		}
	}
	return ""
}

// finishNative normalises a native: block (sub-key
// capitalisation, target_abis as a comma-separated string like
// Fast's wiki example) and preserves unknown sub-keys.
func (m *migrateYML) finishNative(node *yaml.Node) error {
	aliases := map[string]string{
		"jni_libs": "jni_libs", "target_abis": "target_abis",
		"strip": "strip", "compile": "compile",
		"ndk_path": "ndk_path", "platform": "platform",
	}
	kinds := map[string]ymlKind{
		"jni_libs": kindList, "strip": kindBool, "compile": kindBool,
		"ndk_path": kindString, "platform": kindInt,
	}
	if err := m.preserveNested("native", aliases, kinds); err != nil {
		return err
	}
	if abis := mapGet(node, "target_abis"); abis != nil && !isNullNode(abis) {
		items, ok := nodeList(abis)
		if !ok {
			return fmt.Errorf("invalid %s: native.target_abis must be a list", m.label)
		}
		var cleaned []string
		seen := map[string]bool{}
		for _, abi := range splitCommaList(items) {
			abi = strings.ToLower(abi)
			switch abi {
			case "armeabi", "armeabi-v7a", "arm64-v8a", "x86_64":
			default:
				inner := emptyMapping()
				inner.Content = []*yaml.Node{stringNode("target_abis"), cloneNode(abis)}
				m.preserveNode("native.target_abis", "native", inner, fmt.Sprintf("unknown ABI %q (want armeabi, armeabi-v7a, arm64-v8a or x86_64)", abi))
				cleaned = nil
				goto abisDone
			}
			if !seen[abi] {
				seen[abi] = true
				cleaned = append(cleaned, abi)
			}
		}
		mapSet(node, "target_abis", listNode(cleaned))
	abisDone:
		if cleaned == nil {
			mapDelete(node, "target_abis")
		}
	}
	if platform := mapGet(node, "platform"); platform != nil && !isNullNode(platform) {
		if v, ok := nodeInt(platform); !ok || (v != 0 && (v < 21 || v > 37)) {
			inner := emptyMapping()
			inner.Content = []*yaml.Node{stringNode("platform"), cloneNode(platform)}
			m.preserveNode("native.platform", "native", inner, "native platform must be 21-37")
			mapDelete(node, "platform")
		}
	}
	return nil
}

// validRepositories mirrors Aixfy's loader check: every entry
// must be an http(s) URL with a host, or a file:// URL.
func validRepositories(items []string) string {
	for _, repo := range items {
		u, err := url.Parse(repo)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "file") ||
			(u.Scheme != "file" && u.Host == "") {
			return repo
		}
	}
	return ""
}

// splitCommaList splits "arm64-v8a, x86_64" style entries (the
// form Fast's wiki documents for target_abis) into single items.
func splitCommaList(items []string) []string {
	var out []string
	for _, it := range items {
		for _, part := range strings.Split(it, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// renderYMLKey renders one key/value as aixfy.yml lines. String
// scalars are quoted when a plain spelling would read back as
// something else (yes, 1.0, a: b); the value text itself is
// never altered.
func renderYMLKey(key string, value *yaml.Node) []string {
	single := emptyMapping()
	single.Content = []*yaml.Node{stringNode(key), quoteStrings(cloneNode(value))}
	b, err := marshalYMLIndent2(single)
	if err != nil {
		return []string{key + ": " + yamlQuote(value.Value)}
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// quoteStrings marks string scalars double-quoted when yaml
// would otherwise emit them plain and a re-read could change
// their type (yes/no/true/numbers/dates) or break the file.
func quoteStrings(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
		if needsYAMLQuotes(n.Value) {
			n.Style = yaml.DoubleQuotedStyle
		} else {
			n.Style = 0
		}
	}
	for _, ch := range n.Content {
		quoteStrings(ch)
	}
	return n
}

func needsYAMLQuotes(s string) bool {
	if s == "" {
		return true
	}
	// Round-trip check: marshal as a plain string node and see
	// whether yaml itself decides to quote it, or whether the
	// plain spelling would re-read as a non-string.
	b, err := yaml.Marshal(s)
	if err != nil {
		return true
	}
	out := strings.TrimRight(string(b), "\n")
	if strings.HasPrefix(out, "\"") || strings.HasPrefix(out, "'") || strings.Contains(out, "\n") {
		return true
	}
	var back any
	if err := yaml.Unmarshal([]byte(out), &back); err != nil {
		return true
	}
	_, isStr := back.(string)
	return !isStr
}

func marshalYMLIndent2(n *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// preservedLines renders the preserved block for aixfy.yml:
// every preserved key verbatim, commented out, under a header
// naming the source file. Nothing here is applied by the build;
// it exists so no setting is ever lost in migration.
func (m *migrateYML) preservedLines() []string {
	if len(m.preserved) == 0 {
		return nil
	}
	lines := []string{
		"",
		"# ---------------------------------------------------------------------------",
		fmt.Sprintf("# Preserved from %s — Aixfy has no equivalent for these settings, so", m.label),
		"# they are NOT applied. They are kept here so nothing is lost in",
		"# migration; delete them once you have reviewed each one.",
		"# ---------------------------------------------------------------------------",
	}
	for _, p := range m.preserved {
		if p.why != "" {
			lines = append(lines, "# "+p.path+": "+p.why)
		}
		b, err := marshalYMLIndent2(p.node)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			lines = append(lines, "# "+line)
		}
	}
	return lines
}

// extras folds the live pass-through lines and the preserved
// block into ScaffoldExtras for ScaffoldConfigs.
func (m *migrateYML) extras(base *ScaffoldExtras) *ScaffoldExtras {
	if base == nil {
		base = &ScaffoldExtras{}
	}
	base.LiveLines = append(base.LiveLines, m.live...)
	base.PreservedLines = append(base.PreservedLines, m.preservedLines()...)
	return base
}

// boolExtras pulls the boolean build settings the scaffold
// writes from ScaffoldExtras (R8, desugar_dex, gen_docs,
// shadow_blocks, auto_version, deannonate, filter_mit_classes)
// out of the tree, so a Rush project carrying Fast-style keys
// (or vice versa) keeps them instead of dropping them or
// writing the key twice. Returns the handled key set additions.
func (m *migrateYML) boolExtras(extras *ScaffoldExtras, handled map[string]bool) {
	fields := map[string]**bool{
		"R8": &extras.R8, "desugar_dex": &extras.DesugarDex,
		"gen_docs": &extras.GenDocs, "shadow_blocks": &extras.ShadowBlocks,
		"auto_version": &extras.AutoVersion, "deannonate": &extras.Deannonate,
		"filter_mit_classes": &extras.FilterMitClasses,
	}
	for key, dst := range fields {
		node := m.get(key)
		if node == nil {
			continue
		}
		handled[key] = true
		if v, ok := nodeBool(node); ok && *dst == nil {
			vv := v
			*dst = &vv
		}
	}
}

// validKotlinPin reports whether a declared kotlin_version can
// be written live: Aixfy's loader rejects pins below 2.0 (the
// bundled 2.4 compiler dropped 1.x language versions), pins
// newer than the bundled engine, and non-version strings. Such
// a pin is preserved as a comment with a loud note instead of
// making the migrated project unloadable.
func validKotlinPin(v string) bool {
	parts := strings.Split(strings.TrimSpace(v), ".")
	if len(parts) < 2 || len(parts) > 3 {
		return false
	}
	nums := make([]int, len(parts))
	for i, p := range parts {
		if i == len(parts)-1 {
			if j := strings.IndexAny(p, "-+"); j >= 0 {
				p = p[:j]
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return false
		}
		nums[i] = n
	}
	if nums[0] < 2 {
		return false
	}
	// Compare against the bundled engine version.
	bundled := strings.Split(DefaultKtVersion, ".")
	for i := 0; i < len(nums) && i < len(bundled); i++ {
		b, _ := strconv.Atoi(bundled[i])
		if nums[i] != b {
			return nums[i] < b
		}
	}
	return true
}

// copyExtraProjectDirs copies the project directories a Fast or
// Rush project may carry beyond src/assets/deps/out (cpp/ for
// native code, res/, aidl/, jni/, xml/, app_assets/) into an
// out-of-place destination, and warns loudly about any other
// top-level entry that is not copied, so nothing is silently
// left behind. In place everything already sits in the
// destination, so this is a no-op there.
func copyExtraProjectDirs(sourceDir, destDir, ymlName string) error {
	if sameAbsPath(sourceDir, destDir) {
		return nil
	}
	extraDirs := map[string]bool{
		"cpp": true, "res": true, "aidl": true, "jni": true,
		"xml": true, "app_assets": true, "libs": true,
	}
	handled := map[string]bool{
		"src": true, "assets": true, "deps": true, "out": true,
		".git": true, "Rush-LegacySource": true, "Fast-LegacySource": true,
		ymlName: true,
	}
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		return err
	}
	var skipped []string
	for _, e := range entries {
		name := e.Name()
		if handled[name] {
			continue
		}
		if e.IsDir() && extraDirs[name] {
			if err := CopyDir(filepath.Join(sourceDir, name), filepath.Join(destDir, name)); err != nil {
				return fmt.Errorf("failed to copy %s folder: %v", name, err)
			}
			continue
		}
		skipped = append(skipped, name)
	}
	if len(skipped) > 0 {
		sort.Strings(skipped)
		fmt.Fprintf(os.Stderr, "warning: not copied into the migrated project (left in the original): %s\n", strings.Join(skipped, ", "))
	}
	return nil
}
