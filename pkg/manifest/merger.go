package manifest

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	AndroidNS = "http://schemas.android.com/apk/res/android"
	ToolsNS   = "http://schemas.android.com/tools"
)

var namespaceMap = map[string]string{
	AndroidNS: "android",
	ToolsNS:   "tools",
}

// Node represents an XML element node in the manifest tree.
type Node struct {
	Name     xml.Name
	Attrs    []xml.Attr
	Children []*Node
	Content  string
	// fromLib marks a node cloned from a library manifest (as opposed
	// to the extension's own manifest). processNodeTree rewrites
	// themes only on library nodes — the main manifest's themes are
	// the extension author's own and must be left alone.
	fromLib bool
}

// attr returns the value of the attribute with the given local name
// whose namespace is one of spaces, or "" when absent. With no
// spaces it matches any namespace. One scan serves the three
// lookups below, which used to be three copies of the same loop:
// androidAttr (android namespace, either spelling), GetAttr (one
// exact namespace, or "*" for any) and GetAndroidName.
func (n *Node) attr(local string, spaces ...string) string {
	for _, attr := range n.Attrs {
		if attr.Name.Local != local {
			continue
		}
		if len(spaces) == 0 {
			return attr.Value
		}
		for _, sp := range spaces {
			if attr.Name.Space == sp {
				return attr.Value
			}
		}
	}
	return ""
}

// androidAttr returns the value of an android-namespaced attribute,
// "" when absent. Only the android namespace counts — a bare
// attribute (or one in another namespace) is not the Android one,
// so it must never stand in for android:required, android:authorities
// or the SDK versions.
func (n *Node) androidAttr(local string) string {
	return n.attr(local, AndroidNS, "android")
}

// GetAttr retrieves the value of the attribute with the given local name.
// If space is "*" it ignores the namespace check. A specific space
// matches only that namespace: an unprefixed attribute is a different
// attribute, not the namespaced one — a bare required="false" must
// never read as android:required="false".
func (n *Node) GetAttr(space, local string) string {
	if space == "*" {
		return n.attr(local)
	}
	return n.attr(local, space)
}

// GetAndroidName retrieves the value of the 'android:name' attribute.
// An unprefixed name="..." is not the android:name attribute.
func (n *Node) GetAndroidName() string {
	return n.androidAttr("name")
}

// ParseXML parses XML bytes into a Node tree. NOTE on lossy parts:
// XML comments and processing instructions are dropped — the Node
// tree has no field to carry them, and manifests do not rely on them.
// Mixed content (text alongside child elements) IS preserved: CharData
// accumulates into Content and serializeNode now emits it even when
// the node also has children (repositioned before the children,
// since the tree does not record where in the child list the text
// sat — a faithful-enough round-trip for manifest text nodes).
func ParseXML(data []byte) (*Node, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var stack []*Node
	var root *Node

	for {
		token, err := decoder.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}

		switch t := token.(type) {
		case xml.StartElement:
			node := &Node{
				Name:  t.Name,
				Attrs: make([]xml.Attr, len(t.Attr)),
			}
			copy(node.Attrs, t.Attr)

			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, node)
			} else if root == nil {
				root = node
			} else {
				// A second top-level element used to be parsed
				// and then silently dropped (never attached to
				// the tree): a malformed manifest lost content
				// without a word. Fail loudly instead.
				return nil, fmt.Errorf("multiple root elements: <%s> after <%s>", t.Name.Local, root.Name.Local)
			}
			stack = append(stack, node)

		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}

		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Content += string(t)
			}
		}
	}
	// An empty file, or one holding only a declaration/comments,
	// used to return (nil, nil) here, and Merge dereferenced the
	// nil root unchecked — a panic instead of an error.
	if root == nil {
		return nil, fmt.Errorf("no root element found: empty manifest")
	}
	return root, nil
}

// Serialize converts a Node tree back into a formatted XML string.
// Namespace prefixes declared anywhere in the tree
// (xmlns:foo="uri") are preserved: Go's decoder resolves prefixes
// to URIs, so without the recorded mapping an unknown namespace
// would serialize as a bare local name and the prefix would be
// lost. The map used to be built from the root element's attrs
// only, so a prefix declared on a non-root element (a library
// manifest declaring xmlns:app on <application>) lost its prefix
// on serialization — app:foo came out as plain foo.
func Serialize(node *Node, indent int) string {
	var buf bytes.Buffer
	prefixes := map[string]string{}
	collectPrefixes(node, prefixes)
	serializeNode(&buf, node, levelIndent(indent), 0, prefixes)
	return buf.String()
}

// carryNamespaces appends every xmlns:prefix="uri" declaration
// found anywhere in src's tree onto dst's attrs, unless dst
// already declares that URI (first declaration per URI wins, same
// rule as the old root-only loop). Used by Merge so a library
// prefix declared on a non-root element survives serialization.
//
// R2-M2: a prefix is only unique per URI, not per document —
// when dst already binds the same prefix to a DIFFERENT URI,
// appending the library's declaration verbatim puts two
// xmlns:foo attributes on one element, which is malformed XML
// (aapt rejects the merged manifest). The colliding library
// prefix is rebound to a fresh prefix (foo2, foo3, ...) instead,
// and every declaration of that prefix for that URI in src's
// tree is renamed with it, so the clones Merge makes afterwards
// carry the new prefix too.
func carryNamespaces(dst, src *Node) {
	if src == nil || dst == nil {
		return
	}
	for i := range src.Attrs {
		attr := &src.Attrs[i]
		if attr.Name.Space == "xmlns" && attr.Name.Local != "" {
			declared := false
			for _, dstAttr := range dst.Attrs {
				if dstAttr.Name.Space == "xmlns" && dstAttr.Value == attr.Value {
					declared = true
					break
				}
			}
			if declared {
				continue
			}
			prefix := attr.Name.Local
			if dstHasPrefix(dst, prefix) {
				// Same prefix, different URI (the same-URI
				// case was skipped above): rebind the
				// library side to a fresh prefix.
				prefix = freshPrefix(dst, prefix)
				renamePrefixInTree(src, attr.Name.Local, attr.Value, prefix)
			}
			carried := *attr
			carried.Name.Local = prefix
			dst.Attrs = append(dst.Attrs, carried)
		}
	}
	for _, child := range src.Children {
		carryNamespaces(dst, child)
	}
}

// dstHasPrefix reports whether dst already declares an xmlns
// prefix (for any URI).
func dstHasPrefix(dst *Node, prefix string) bool {
	for _, attr := range dst.Attrs {
		if attr.Name.Space == "xmlns" && attr.Name.Local == prefix {
			return true
		}
	}
	return false
}

// freshPrefix returns base+"2", base+"3", ... — the first spelling
// dst does not already declare as an xmlns prefix.
func freshPrefix(dst *Node, base string) string {
	for i := 2; ; i++ {
		candidate := base + strconv.Itoa(i)
		if !dstHasPrefix(dst, candidate) {
			return candidate
		}
	}
}

// renamePrefixInTree renames every xmlns:old="uri" declaration in
// the tree to xmlns:new="uri". Element/attribute names need no
// change: Go's decoder records them by URI, and serialization
// re-derives the prefix from the URI via collectPrefixes.
func renamePrefixInTree(node *Node, old, uri, fresh string) {
	if node == nil {
		return
	}
	for i := range node.Attrs {
		if node.Attrs[i].Name.Space == "xmlns" && node.Attrs[i].Name.Local == old && node.Attrs[i].Value == uri {
			node.Attrs[i].Name.Local = fresh
		}
	}
	for _, child := range node.Children {
		renamePrefixInTree(child, old, uri, fresh)
	}
}

// collectPrefixes records every xmlns:prefix="uri" declaration in
// the tree, first declaration per URI wins (same rule the old
// root-only loop used, extended to the whole tree).
func collectPrefixes(node *Node, prefixes map[string]string) {
	if node == nil {
		return
	}
	for _, attr := range node.Attrs {
		if attr.Name.Space == "xmlns" && attr.Name.Local != "" {
			if _, ok := prefixes[attr.Value]; !ok {
				prefixes[attr.Value] = attr.Name.Local
			}
		}
	}
	for _, child := range node.Children {
		collectPrefixes(child, prefixes)
	}
}

func levelIndent(spaces int) string {
	return strings.Repeat(" ", spaces)
}

func serializeNode(w *bytes.Buffer, node *Node, indentStr string, level int, prefixes map[string]string) {
	currentIndent := strings.Repeat(indentStr, level)

	w.WriteString(currentIndent)
	w.WriteString("<")
	w.WriteString(formatName(node.Name, prefixes))

	for _, attr := range node.Attrs {
		w.WriteString(" ")
		w.WriteString(formatName(attr.Name, prefixes))
		w.WriteString("=\"")
		w.WriteString(escapeAttrValue(attr.Value))
		w.WriteString("\"")
	}

	hasChildren := len(node.Children) > 0
	hasContent := strings.TrimSpace(node.Content) != ""

	if !hasChildren && !hasContent {
		w.WriteString(" />\n")
		return
	}

	w.WriteString(">")

	if hasContent && hasChildren {
		// Mixed content: emit the text before the children. Its
		// original position among the children is not recorded,
		// so this preserves the text (previously it was dropped
		// whenever a node had children) at the cost of position.
		w.WriteString(escapeContent(node.Content))
	}
	if hasChildren {
		w.WriteString("\n")
		for _, child := range node.Children {
			serializeNode(w, child, indentStr, level+1, prefixes)
		}
		w.WriteString(currentIndent)
	} else if hasContent {
		w.WriteString(escapeContent(node.Content))
	}

	w.WriteString("</")
	w.WriteString(formatName(node.Name, prefixes))
	w.WriteString(">\n")
}

func formatName(name xml.Name, prefixes map[string]string) string {
	if name.Space == "xmlns" {
		return "xmlns:" + name.Local
	}
	if prefix, ok := namespaceMap[name.Space]; ok {
		return prefix + ":" + name.Local
	}
	// An unknown namespace keeps the prefix it was declared with
	// (recorded from the root's xmlns declarations by Serialize).
	// Without a recorded prefix there is nothing to restore, so the
	// bare local name is the only honest output.
	if prefix, ok := prefixes[name.Space]; ok {
		return prefix + ":" + name.Local
	}
	if name.Space != "" && !strings.Contains(name.Space, "/") {
		return name.Space + ":" + name.Local
	}
	return name.Local
}

func escapeAttrValue(s string) string {
	var buf bytes.Buffer
	xml.EscapeText(&buf, []byte(s))
	res := buf.String()
	res = strings.ReplaceAll(res, "\"", "&quot;")
	return res
}

func escapeContent(s string) string {
	var buf bytes.Buffer
	xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func findOrCreateChild(parent *Node, space, local string) *Node {
	for _, child := range parent.Children {
		if child.Name.Local == local && (space == "*" || child.Name.Space == space || child.Name.Space == "") {
			return child
		}
	}
	newChild := &Node{
		Name: xml.Name{Space: space, Local: local},
	}
	parent.Children = append(parent.Children, newChild)
	return newChild
}

func findDuplicateNode(nodes []*Node, elementLocal string, nameAttr string) *Node {
	for _, node := range nodes {
		if node.Name.Local == elementLocal {
			if node.GetAndroidName() == nameAttr {
				return node
			}
		}
	}
	return nil
}

func nodesEqual(n1, n2 *Node) bool {
	if n1.Name.Local != n2.Name.Local || n1.Name.Space != n2.Name.Space {
		return false
	}
	if len(n1.Attrs) != len(n2.Attrs) {
		return false
	}
	for _, a1 := range n1.Attrs {
		found := false
		for _, a2 := range n2.Attrs {
			if a1.Name.Local == a2.Name.Local && a1.Name.Space == a2.Name.Space && a1.Value == a2.Value {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(n1.Children) != len(n2.Children) {
		return false
	}
	// Children are compared as a set, not in order: structurally
	// identical children in a different order are the same node,
	// and order-sensitive comparison duplicated them on merge.
	used := make([]bool, len(n2.Children))
	for _, c1 := range n1.Children {
		matched := false
		for j, c2 := range n2.Children {
			if !used[j] && nodesEqual(c1, c2) {
				used[j] = true
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return strings.TrimSpace(n1.Content) == strings.TrimSpace(n2.Content)
}

// findUsesFeatureDuplicate finds a <uses-feature> with the same
// android:name AND the same android:required value. android:required
// defaults to true when absent, so an absent value and "true" are
// the same — but "false" is different: a library's required="false"
// entry must not be dropped just because the main manifest declares
// the same feature as required.
func findUsesFeatureDuplicate(nodes []*Node, nameAttr, required string) *Node {
	if required == "" {
		required = "true"
	}
	for _, node := range nodes {
		if node.Name.Local != "uses-feature" {
			continue
		}
		if node.GetAndroidName() != nameAttr {
			continue
		}
		req := node.androidAttr("required")
		if req == "" {
			req = "true"
		}
		if req == required {
			return node
		}
	}
	return nil
}

// findUsesPermissionSdkDuplicate finds a <uses-permission-sdk-23>,
// <uses-permission-sdk-m> or plain <uses-permission> entry that is
// the same permission with the same android:maxSdkVersion. Like the
// Android manifest merger, the dedup key for these elements is name
// + maxSdkVersion: the same permission with a different
// maxSdkVersion applies to a different SDK range, so both entries
// survive. An absent maxSdkVersion ("") means no cap, and only
// matches another absent one. (Plain <uses-permission> joined this
// key in FP2-9: it legally carries maxSdkVersion too, and the old
// name-only dedup dropped the library's uncapped entry.)
func findUsesPermissionSdkDuplicate(nodes []*Node, elementLocal, nameAttr, maxSdk string) *Node {
	for _, node := range nodes {
		if node.Name.Local != elementLocal {
			continue
		}
		if node.GetAndroidName() != nameAttr {
			continue
		}
		if node.androidAttr("maxSdkVersion") == maxSdk {
			return node
		}
	}
	return nil
}

func cloneNode(n *Node) *Node {
	clone := &Node{
		Name:    n.Name,
		Content: n.Content,
		Attrs:   make([]xml.Attr, len(n.Attrs)),
		// Clones only ever come from library manifests (see Merge),
		// so every clone is a library node for the theme rewrite.
		fromLib: true,
	}
	copy(clone.Attrs, n.Attrs)
	clone.Children = make([]*Node, len(n.Children))
	for i, child := range n.Children {
		clone.Children[i] = cloneNode(child)
	}
	return clone
}

// hasAttr reports whether node carries an attribute with the given
// namespace and local name.
func hasAttr(node *Node, space, local string) bool {
	for _, attr := range node.Attrs {
		if attr.Name.Local == local && (space == "*" || attr.Name.Space == space) {
			return true
		}
	}
	return false
}

// findChild returns the first direct child with the given local name,
// or nil.
func findChild(parent *Node, local string) *Node {
	for _, child := range parent.Children {
		if child.Name.Local == local {
			return child
		}
	}
	return nil
}

// mergeUsesSdk merges a library's <uses-sdk> into the main manifest:
// with no main <uses-sdk> the library's is taken whole; otherwise the
// bounds are widened to satisfy both — the lower minSdkVersion, the
// higher targetSdkVersion, the lower maxSdkVersion. An attribute the
// main manifest does not set is copied from the library.
func mergeUsesSdk(dest *Node, src *Node) {
	main := findChild(dest, "uses-sdk")
	if main == nil {
		dest.Children = append(dest.Children, cloneNode(src))
		return
	}
	// minSdkVersion: lower wins; targetSdkVersion: higher wins;
	// maxSdkVersion: lower wins. "lower"/"higher" only apply to
	// plain numbers — a codename keeps the main value.
	mergeSdkAttr := func(local string, pickLower bool) {
		libVal := src.androidAttr(local)
		if libVal == "" {
			return
		}
		mainVal := main.androidAttr(local)
		if mainVal == "" {
			main.Attrs = append(main.Attrs, xml.Attr{Name: xml.Name{Space: AndroidNS, Local: local}, Value: libVal})
			return
		}
		libN, libErr := strconv.Atoi(libVal)
		mainN, mainErr := strconv.Atoi(mainVal)
		if libErr != nil || mainErr != nil {
			return
		}
		picked := mainN
		if pickLower {
			if libN < mainN {
				picked = libN
			}
		} else if libN > mainN {
			picked = libN
		}
		for i, a := range main.Attrs {
			if a.Name.Local == local {
				main.Attrs[i].Value = strconv.Itoa(picked)
			}
		}
	}
	mergeSdkAttr("minSdkVersion", true)
	mergeSdkAttr("targetSdkVersion", false)
	mergeSdkAttr("maxSdkVersion", true)
}

// usesLibraryRequired returns a <uses-library> node's
// android:required value, defaulting to "true" when absent —
// Android treats a missing android:required as true, so an absent
// value and "true" agree with each other but not with "false".
func usesLibraryRequired(n *Node) string {
	req := n.androidAttr("required")
	if req == "" {
		return "true"
	}
	return req
}

// checkUsesLibraryConflict fails loudly when two <uses-library> (or
// <uses-native-library>) entries share an android:name but disagree
// on android:required. Gradle's manifest merger fails on exactly
// this conflict, and MIT has no uses-library dedup at all, so
// silently picking one value would change whether the app installs
// on devices without the library. When the values agree the entries
// dedup name-only (main wins) as before.
// FP2-11: the check used to return nil unless *both* nodes were
// <uses-library>, so two <uses-native-library> entries with the
// same name and different android:required merged silently — the
// same install-eligibility hazard, one element type over.
func checkUsesLibraryConflict(existing, incoming *Node) error {
	if existing.Name.Local != incoming.Name.Local {
		return nil
	}
	switch existing.Name.Local {
	case "uses-library", "uses-native-library":
	default:
		return nil
	}
	name := incoming.GetAndroidName()
	if name == "" || name != existing.GetAndroidName() {
		return nil
	}
	want := usesLibraryRequired(existing)
	got := usesLibraryRequired(incoming)
	if want == got {
		return nil
	}
	return fmt.Errorf("conflicting android:required for <%s android:name=%q>: existing %q vs incoming %q — make the values agree, the merge cannot pick one", existing.Name.Local, name, want, got)
}

// attrDisplayName renders an attribute as it appears in a
// manifest (android:protectionLevel, tools:replace, or a bare
// local name) for conflict errors.
func attrDisplayName(a xml.Attr) string {
	if prefix, ok := namespaceMap[a.Name.Space]; ok {
		return prefix + ":" + a.Name.Local
	}
	if a.Name.Space != "" {
		return a.Name.Space + ":" + a.Name.Local
	}
	return a.Name.Local
}

// checkNamedChildAttrConflict fails loudly when a library's named
// manifest-level element (e.g. <permission>, manifest-level
// <meta-data>) shares an android:name with an element already
// merged from ANOTHER library but disagrees on an attribute both
// set. The sharp case is a <permission> whose
// android:protectionLevel differs — a `signature` permission
// downgraded to `normal` (or vice versa) changes whether other
// apps can hold it, an install-time behaviour change from a green
// build. Gradle's manifest merger fails on exactly this kind of
// attribute conflict, and the <uses-library> android:required
// rule above already fails the same way; silently picking the
// first library's value is not a merge. Only library-vs-library
// conflicts fail: when the existing entry is the main manifest's
// own (fromLib false) the main manifest wins by policy and the
// conflict is not an error — mergeNamedChild merges in only the
// attributes the main entry lacks.
func checkNamedChildAttrConflict(existing, incoming *Node) error {
	if !existing.fromLib {
		return nil
	}
	for _, a := range incoming.Attrs {
		if a.Name.Space == "xmlns" {
			continue
		}
		for _, e := range existing.Attrs {
			if e.Name.Space == a.Name.Space && e.Name.Local == a.Name.Local && e.Value != a.Value {
				return fmt.Errorf("conflicting %s for <%s android:name=%q>: existing %q vs incoming %q — make the values agree, the merge cannot pick one", attrDisplayName(a), existing.Name.Local, incoming.GetAndroidName(), e.Value, a.Value)
			}
		}
	}
	return nil
}

// mergeNamedChild merges one library manifest child into dest: when
// it carries an android:name it is deduplicated by (element, name);
// otherwise it is deduplicated by full structural equality. Used for
// <permission>, <permission-group>, <uses-library>,
// <instrumentation> and manifest-level <meta-data>. A <uses-library>
// whose android:required conflicts with the existing entry for the
// same name is a hard error, not a silent pick (see
// checkUsesLibraryConflict). Any other differing attribute on a
// duplicate is a hard error too when the existing entry came from
// another library (see checkNamedChildAttrConflict); when the
// existing entry is the main manifest's own, the main manifest wins
// and only the attributes it lacks are merged in — mirroring
// mergeChildren for application-level duplicates, so a library
// element's extra attributes are not silently dropped with the
// whole element.
// mergeNodeAttrs copies the attributes of src into dest that dest
// does not already set. Existing attributes win — the main manifest
// is authoritative. xmlns declarations are never copied (they are
// carried separately by carryNamespaces).
func mergeNodeAttrs(dest, src *Node) {
	for _, a := range src.Attrs {
		if a.Name.Space == "xmlns" {
			continue
		}
		if hasAttr(dest, a.Name.Space, a.Name.Local) {
			continue
		}
		// A theme coming from the library is rewritten like any
		// other library-contributed theme (see the
		// application-attribute merge): the @style/ it names does
		// not exist in the built app.
		if a.Name.Local == "theme" && (a.Name.Space == AndroidNS || a.Name.Space == "android" || a.Name.Space == "") && strings.HasPrefix(a.Value, "@style/") {
			a.Value = "@android:style/Theme.Translucent.NoTitleBar"
		}
		dest.Attrs = append(dest.Attrs, a)
	}
}

func mergeNamedChild(dest *Node, src *Node) error {
	name := src.GetAndroidName()
	if name != "" {
		if duplicate := findDuplicateNode(dest.Children, src.Name.Local, name); duplicate != nil {
			if err := checkUsesLibraryConflict(duplicate, src); err != nil {
				return err
			}
			if err := checkNamedChildAttrConflict(duplicate, src); err != nil {
				return err
			}
			// Same android:name with no conflicting attribute:
			// merge the library child's attributes the existing
			// node lacks into it (main wins on conflict) and
			// recurse into its children, so a library element's
			// extra attributes are not silently dropped with the
			// whole element — the mergeChildren rule, for
			// manifest-level duplicates.
			mergeNodeAttrs(duplicate, src)
			if err := mergeChildren(duplicate, src); err != nil {
				return err
			}
			return nil
		}
		dest.Children = append(dest.Children, cloneNode(src))
		return nil
	}
	for _, destChild := range dest.Children {
		if nodesEqual(destChild, src) {
			return nil
		}
	}
	dest.Children = append(dest.Children, cloneNode(src))
	return nil
}

func mergeChildren(dest, src *Node) error {
	for _, srcChild := range src.Children {
		srcName := srcChild.GetAndroidName()
		if srcName != "" {
			duplicate := findDuplicateNode(dest.Children, srcChild.Name.Local, srcName)
			if duplicate != nil {
				// A <uses-library> nested under <application>
				// conflicts the same way as a manifest-level
				// one (see checkUsesLibraryConflict).
				if err := checkUsesLibraryConflict(duplicate, srcChild); err != nil {
					return err
				}
				// A7-L3: the same lib-vs-lib attribute
				// conflict check the manifest-level path
				// applies (A2-L4) — two libraries declaring
				// the same activity/service/receiver/provider
				// with different attributes used to merge
				// silently first-wins. The main manifest's
				// own entry still wins by policy
				// (checkNamedChildAttrConflict returns nil
				// when the existing entry is not from a
				// library).
				if err := checkNamedChildAttrConflict(duplicate, srcChild); err != nil {
					return err
				}
				// Same android:name but different attributes:
				// merge the library child's attributes the
				// existing node lacks into it (main wins on
				// conflict) and recurse into its children, so
				// a library activity's extra intent-filter,
				// exported flag or theme is not silently
				// dropped with the whole element.
				mergeNodeAttrs(duplicate, srcChild)
				if err := mergeChildren(duplicate, srcChild); err != nil {
					return err
				}
				continue
			}
			dest.Children = append(dest.Children, cloneNode(srcChild))
		} else {
			found := false
			for _, destChild := range dest.Children {
				if nodesEqual(destChild, srcChild) {
					found = true
					break
				}
			}
			if !found {
				dest.Children = append(dest.Children, cloneNode(srcChild))
			}
		}
	}
	return nil
}

func mergeQueriesChildren(dest, src *Node) error {
	for _, srcChild := range src.Children {
		if srcChild.Name.Local == "package" {
			name := srcChild.GetAndroidName()
			if name == "" {
				// R2-M6: a <queries><package> without
				// android:name is invalid input, and there
				// is nothing to dedup on: the old code fell
				// through silently and dropped it — the
				// sibling provider branch fails loudly, so
				// this one does too.
				return fmt.Errorf("library manifest declares a <queries><package> without android:name — a queries package must name its package")
			}
			duplicate := findDuplicateNode(dest.Children, "package", name)
			if duplicate == nil {
				dest.Children = append(dest.Children, cloneNode(srcChild))
			}
		} else if srcChild.Name.Local == "provider" {
			auth := srcChild.androidAttr("authorities")
			if auth == "" {
				// A <queries><provider> without android:authorities
				// is invalid input, and there is nothing to dedup
				// on: the old code matched it against the first
				// authority-less provider already merged and
				// silently dropped it.
				return fmt.Errorf("library manifest declares a <queries><provider> without android:authorities — a queries provider must name its authorities")
			}
			duplicate := findQueriesProviderByAuth(dest.Children, auth)
			if duplicate == nil {
				dest.Children = append(dest.Children, cloneNode(srcChild))
			}
		} else {
			found := false
			for _, destChild := range dest.Children {
				if nodesEqual(destChild, srcChild) {
					found = true
					break
				}
			}
			if !found {
				dest.Children = append(dest.Children, cloneNode(srcChild))
			}
		}
	}
	return nil
}

func findQueriesProviderByAuth(nodes []*Node, auth string) *Node {
	// An empty authority never matches: two authority-less
	// providers are distinct invalid entries, not duplicates.
	if auth == "" {
		return nil
	}
	for _, node := range nodes {
		if node.Name.Local == "provider" && node.androidAttr("authorities") == auth {
			return node
		}
	}
	return nil
}

// Merge reads the main AndroidManifest.xml and a slice of library manifest paths,
// merges them together, replaces standard placeholders and themes, and writes
// the output manifest file.
func Merge(mainPath string, libPaths []string, outputPath string) error {
	mainData, err := os.ReadFile(mainPath)
	if err != nil {
		return fmt.Errorf("failed to read main manifest: %v", err)
	}

	mainRoot, err := ParseXML(mainData)
	if err != nil {
		return fmt.Errorf("failed to parse main manifest: %v", err)
	}
	if mainRoot == nil {
		return fmt.Errorf("failed to parse main manifest: empty manifest")
	}

	if mainRoot.Name.Local != "manifest" {
		return fmt.Errorf("invalid manifest root element: %s", mainRoot.Name.Local)
	}

	mainApp := findOrCreateChild(mainRoot, "", "application")

	// R2-M4: the android:name Application subclass contributed by
	// a library, and which library it came from. The main
	// manifest's own android:name always wins (see below); but
	// two libraries declaring DIFFERENT subclasses used to merge
	// silently with the first one winning, so the second
	// library's Application onCreate never ran.
	var libAppName, libAppNameSource string
	libAppNameSet := false

	for _, libPath := range libPaths {
		libData, err := os.ReadFile(libPath)
		if err != nil {
			return fmt.Errorf("failed to read library manifest %s: %v", libPath, err)
		}

		libRoot, err := ParseXML(libData)
		if err != nil {
			return fmt.Errorf("failed to parse library manifest %s: %v", libPath, err)
		}
		if libRoot == nil {
			return fmt.Errorf("failed to parse library manifest %s: empty manifest", libPath)
		}

		if libRoot.Name.Local != "manifest" {
			// A library manifest whose root is not <manifest>
			// used to be silently skipped: the library
			// contributed nothing and the build said nothing.
			// A non-manifest root is corrupt input — fail loudly.
			return fmt.Errorf("invalid library manifest %s: root element is <%s>, not <manifest>", libPath, libRoot.Name.Local)
		}

		libPackage := libRoot.GetAttr("", "package")
		if libPackage == "" {
			libPackage = libRoot.GetAttr("*", "package")
		}
		if libPackage != "" {
			resolveRelativeClassNames(libRoot, libPackage)
		}

		// Carry the library's namespace declarations onto the merged
		// root, so elements/attributes in those namespaces keep their
		// prefix when serialized (see formatName). A URI the main
		// manifest already declares keeps the main prefix. The
		// declarations are collected from the WHOLE library tree,
		// not just its root: a prefix declared on a non-root
		// element (a library manifest declaring xmlns:app on
		// <application>) used to be dropped here AND by the
		// application-merge below (which skips xmlns attrs), so
		// app:foo serialized as plain foo.
		carryNamespaces(mainRoot, libRoot)

		for _, libChild := range libRoot.Children {
			switch libChild.Name.Local {
			case "uses-permission", "uses-permission-sdk-23", "uses-permission-sdk-m", "uses-feature":
				name := libChild.GetAndroidName()
				if name != "" {
					var duplicate *Node
					switch libChild.Name.Local {
					case "uses-feature":
						// <uses-feature> dedup includes
						// android:required (default true): a
						// required="false" entry is not a
						// duplicate of a required one.
						duplicate = findUsesFeatureDuplicate(mainRoot.Children, name, libChild.androidAttr("required"))
					case "uses-permission-sdk-23", "uses-permission-sdk-m":
						// Dedup key is name + maxSdkVersion
						// (see findUsesPermissionSdkDuplicate):
						// the same permission with a different
						// maxSdkVersion is a different entry.
						duplicate = findUsesPermissionSdkDuplicate(mainRoot.Children, libChild.Name.Local, name, libChild.androidAttr("maxSdkVersion"))
					case "uses-permission":
						// FP2-9: plain <uses-permission> legally
						// carries android:maxSdkVersion too — the
						// same name + maxSdkVersion key as the
						// sdk-23/sdk-m elements (C-P2-7). The
						// old name-only dedup dropped the
						// library's uncapped entry when the main
						// manifest capped the same permission,
						// losing a grant the library expected on
						// newer SDKs.
						duplicate = findUsesPermissionSdkDuplicate(mainRoot.Children, libChild.Name.Local, name, libChild.androidAttr("maxSdkVersion"))
					default:
						duplicate = findDuplicateNode(mainRoot.Children, libChild.Name.Local, name)
					}
					if duplicate == nil {
						mainRoot.Children = append(mainRoot.Children, cloneNode(libChild))
					}
				} else {
					found := false
					for _, mainChild := range mainRoot.Children {
						if nodesEqual(mainChild, libChild) {
							found = true
							break
						}
					}
					if !found {
						mainRoot.Children = append(mainRoot.Children, cloneNode(libChild))
					}
				}

			case "uses-sdk":
				// Merge SDK bounds: the merged manifest must satisfy
				// both manifests, so minSdkVersion is the lower of
				// the two and targetSdkVersion the higher (and
				// maxSdkVersion the lower, when both set one). A
				// non-numeric value (API codename) keeps the main
				// manifest's value — it cannot be compared.
				mergeUsesSdk(mainRoot, libChild)

			case "uses-native-library", "supports-gl-texture", "uses-configuration":
				// Dedup by android:name when present, else by full
				// structural equality (uses-configuration carries
				// no name, only requirement attributes).
				if err := mergeNamedChild(mainRoot, libChild); err != nil {
					return err
				}

			case "compatible-screens":
				// At most one, like supports-screens: the main
				// manifest's wins when present, otherwise the
				// library's is taken.
				if findChild(mainRoot, "compatible-screens") == nil {
					mainRoot.Children = append(mainRoot.Children, cloneNode(libChild))
				}

			case "permission", "permission-group", "permission-tree", "protected-broadcast", "uses-library", "instrumentation":
				// Custom permissions, permission groups and trees,
				// protected broadcasts, required libraries and test
				// instrumentation a library declares must reach the
				// merged manifest, or the app build silently loses them.
				if err := mergeNamedChild(mainRoot, libChild); err != nil {
					return err
				}

			case "meta-data":
				// Manifest-level <meta-data> (not inside
				// <application>): same dedup by android:name.
				if err := mergeNamedChild(mainRoot, libChild); err != nil {
					return err
				}

			case "supports-screens":
				// At most one: the main manifest's wins when present,
				// otherwise the library's is taken. Attributes are
				// not merged — the main manifest is authoritative.
				if findChild(mainRoot, "supports-screens") == nil {
					mainRoot.Children = append(mainRoot.Children, cloneNode(libChild))
				}

			case "queries":
				mainQueries := findOrCreateChild(mainRoot, "", "queries")
				if err := mergeQueriesChildren(mainQueries, libChild); err != nil {
					return err
				}

			case "application":
				// Merge the library's <application> attributes into
				// the main one: an attribute the main manifest does
				// not set is copied (e.g. the library's android:name
				// Application subclass, usesCleartextTraffic,
				// networkSecurityConfig). Conflict policy: the main
				// (extension) manifest always wins.
				for _, a := range libChild.Attrs {
					if a.Name.Space == "xmlns" {
						continue
					}
					if a.Name.Local == "name" && (a.Name.Space == AndroidNS || a.Name.Space == "android" || a.Name.Space == "") {
						// R2-M4: a second library declaring a
						// different Application subclass than
						// the one an earlier library already
						// contributed is a conflict (Gradle
						// fails on it too) — fail loudly instead
						// of silently dropping the second
						// library's Application. When the main
						// manifest sets android:name itself,
						// libAppNameSet is never set, so the
						// main-wins policy below is unaffected.
						if libAppNameSet && libAppName != a.Value {
							return fmt.Errorf("libraries declare conflicting android:name Application subclasses: %q (from %s) and %q (from %s) — only one Application subclass can be merged; declare android:name in the main manifest to choose one", libAppName, libAppNameSource, a.Value, libPath)
						}
						if !hasAttr(mainApp, a.Name.Space, a.Name.Local) {
							libAppName, libAppNameSource, libAppNameSet = a.Value, libPath, true
						}
					}
					if !hasAttr(mainApp, a.Name.Space, a.Name.Local) {
						// A library application theme is a library
						// contribution even though it lands on the
						// main node: rewrite it here, since
						// processNodeTree only rewrites library nodes.
						if a.Name.Local == "theme" && (a.Name.Space == AndroidNS || a.Name.Space == "android" || a.Name.Space == "") && strings.HasPrefix(a.Value, "@style/") {
							a.Value = "@android:style/Theme.Translucent.NoTitleBar"
						}
						mainApp.Attrs = append(mainApp.Attrs, a)
					}
				}
				if err := mergeChildren(mainApp, libChild); err != nil {
					return err
				}

			default:
				// FP2-10: any other top-level element used to
				// vanish with only a stderr warning — <overlay>
				// (RRO), <attribution> (Android 12),
				// <supports-input>, <key-sets> and <uses-split>
				// all disappeared from the merged manifest while
				// the build succeeded. Preserve the element
				// instead, deduped by structural equality like
				// mergeNamedChild does for nameless nodes, so a
				// library declaring the same element twice still
				// merges to one.
				found := false
				for _, mainChild := range mainRoot.Children {
					if nodesEqual(mainChild, libChild) {
						found = true
						break
					}
				}
				if !found {
					mainRoot.Children = append(mainRoot.Children, cloneNode(libChild))
				}
			}
		}
	}

	// Process the node tree to strip tools, replace placeholders and themes
	processNodeTree(mainRoot)

	// Serialize merged manifest to string
	mergedXML := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n" + Serialize(mainRoot, 4)

	// Ensure parent directory exists
	parentDir := strings.ReplaceAll(outputPath, "\\", "/")
	if lastIdx := strings.LastIndex(parentDir, "/"); lastIdx != -1 {
		pDir := parentDir[:lastIdx]
		if err := os.MkdirAll(pDir, 0755); err != nil {
			return fmt.Errorf("failed to create output parent directory: %v", err)
		}
	}

	// Atomic write (tmp + rename): a kill mid-write must never leave
	// a torn merged manifest in the build dir. Unpredictable temp
	// name (os.CreateTemp, O_EXCL): the old PID+timestamp name was
	// guessable, and os.WriteFile follows a pre-planted symlink at
	// that name.
	tmpFile, err := os.CreateTemp(filepath.Dir(outputPath), ".aixfy-save-*")
	if err != nil {
		return fmt.Errorf("failed to write merged manifest: %v", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write([]byte(mergedXML)); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("failed to write merged manifest: %v", err)
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("failed to write merged manifest: %v", err)
	}
	// CreateTemp makes the temp file 0600; without a chmod the
	// renamed manifest ends up 0600. Preserve the mode the file
	// already had, or 0644 for a new file.
	mode := os.FileMode(0644)
	if fi, err := os.Stat(outputPath); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("failed to write merged manifest: %v", err)
	}
	if err := os.Rename(tmpPath, outputPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("failed to write merged manifest: %v", err)
	}

	return nil
}

func processNodeTree(node *Node) {
	// Filter children to remove elements in tools namespace
	var cleanChildren []*Node
	for _, child := range node.Children {
		if child.Name.Space == ToolsNS || child.Name.Space == "tools" {
			continue
		}
		// tools:node="remove" (Android manifest merger): the
		// element is dropped from the merged output. Only
		// "remove" is honoured here — "replace"/"merge"/"strict"
		// need full manifest-merger conflict semantics, which
		// this merger does not implement.
		if child.GetAttr(ToolsNS, "node") == "remove" || child.GetAttr("tools", "node") == "remove" {
			continue
		}
		processNodeTree(child)
		cleanChildren = append(cleanChildren, child)
	}
	node.Children = cleanChildren

	// Filter attributes to remove tools namespace and perform replacements
	var cleanAttrs []xml.Attr
	for _, attr := range node.Attrs {
		if attr.Name.Space == ToolsNS || attr.Name.Space == "tools" || (attr.Name.Space == "xmlns" && attr.Name.Local == "tools") {
			continue
		}
		// Theme rewrite applies ONLY to library-contributed nodes:
		// the extension's own manifest themes are the author's and
		// must be left alone (rewriting them all to
		// Theme.Translucent.NoTitleBar broke extensions that set
		// their own theme).
		if node.fromLib && attr.Name.Local == "theme" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			if strings.HasPrefix(attr.Value, "@style/") {
				attr.Value = "@android:style/Theme.Translucent.NoTitleBar"
			}
		}
		attr.Value = strings.ReplaceAll(attr.Value, "${applicationId}", "%packageName%")
		cleanAttrs = append(cleanAttrs, attr)
	}
	node.Attrs = cleanAttrs

	node.Content = strings.ReplaceAll(node.Content, "${applicationId}", "%packageName%")
}

func resolveClassName(value string, packageName string) string {
	if value == "" || packageName == "" {
		return value
	}
	if strings.HasPrefix(value, ".") {
		return packageName + value
	}
	if !strings.Contains(value, ".") {
		return packageName + "." + value
	}
	return value
}

func resolveRelativeClassNames(node *Node, packageName string) {
	for i, attr := range node.Attrs {
		isClassName := false
		if attr.Name.Local == "name" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			switch node.Name.Local {
			case "application", "activity", "service", "receiver", "provider", "instrumentation", "activity-alias":
				isClassName = true
			}
		} else if attr.Name.Local == "targetActivity" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			isClassName = true
		} else if attr.Name.Local == "parentActivityName" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			// android:parentActivityName on <activity> is a class
			// name too: ".Parent" must resolve against the library
			// package, or the merged manifest points at a class
			// that does not exist.
			isClassName = true
		} else if attr.Name.Local == "backupAgent" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			isClassName = true
		} else if attr.Name.Local == "manageSpaceActivity" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			// R2-M3: android:manageSpaceActivity on <application>
			// is a class name too: ".ManageSpace" must resolve
			// against the library package, or the merged manifest
			// points at a class that does not exist.
			isClassName = true
		} else if attr.Name.Local == "appComponentFactory" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			// R2-M3: same for android:appComponentFactory on
			// <application>.
			isClassName = true
		}

		if isClassName {
			node.Attrs[i].Value = resolveClassName(attr.Value, packageName)
		}
	}

	for _, child := range node.Children {
		resolveRelativeClassNames(child, packageName)
	}
}
