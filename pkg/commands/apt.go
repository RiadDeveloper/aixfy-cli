package commands

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/services"
)

// Annotation-processing wiring for the editors (the typing-time half
// of the extension-category rule).
//
// A wrong category in @DesignerComponent is a build error (the
// annotation processor enforces it), but the build only runs when
// the author asks. The editors can flag it while typing instead:
// they run annotation processors themselves, from their own
// configuration — IntelliJ reads .idea/compiler.xml, Eclipse and
// VS Code (through JDT LS, which reads the Eclipse project files)
// read .factorypath plus .settings/org.eclipse.jdt.apt.core.prefs.
// `aixfy ide`, `aixfy sync` and `aixfy create` write those three
// files, pointing the editors at tools/aixfy-category-check.jar.
//
// The jar is a tiny diagnostic-only processor (see
// aixfy-category-check/): it reports the same error the build
// reports, with the same wording, and nothing else. It is
// deliberately NOT the full processor jar — the full one demands a
// per-spawn HMAC token the editors cannot mint, writes
// components.json, and needs build-time environment variables.
// The check jar needs none of that, so it runs ungated.
//
// The check jar is NOT on any compile classpath: it is a build
// tool, not a compile dependency (the same reason the processor
// jar stays out of the editor classpath in ide.go). It only appears
// in the annotation-processing configuration.
//
// Kotlin sources get no typing-time check: kotlin-lsp has no
// annotation-processing configuration, so a wrong category in a
// Kotlin component is still caught only by the build. Java
// components get the red underline in all three editors.

// aptProfileName is the IntelliJ annotation-processing profile
// this tool owns inside .idea/compiler.xml. The name marks the
// profile as generated; the merge never touches any other profile.
const aptProfileName = "Aixfy annotation processors"

// categoryCheckJar resolves tools/aixfy-category-check.jar for the
// editor files, or "" when it is unavailable — in which case warn
// is called once and the caller writes the other editor files
// without the annotation-processing wiring. A missing jar must
// never fail `aixfy ide`/`sync`/`create`: the editor files are
// still usable without the typing-time check, and the build still
// enforces the rule. The warning names the fix.
func categoryCheckJar(lib *services.LibService, warn func(string)) string {
	if lib == nil {
		return ""
	}
	path, err := lib.CategoryCheckJar()
	if err != nil {
		if warn != nil {
			warn("Category check is not wired into the editor files (" + err.Error() + ") — run scripts/rebuild-category-check-jar.sh or restore tools/aixfy-category-check.jar from git, then run `aixfy ide` again. The build still enforces the category rule.")
		}
		return ""
	}
	// Editor files carry slash-separated paths on every OS.
	return filepath.ToSlash(path)
}

// ijCompilerXml is the .idea/compiler.xml for a project: the
// default empty profile plus the Aixfy annotation-processing
// profile, which points IntelliJ at the category-check jar.
// It mirrors the shape IntelliJ itself writes — a default profile,
// then a named profile with its modules listed. The processor
// generates no sources, but the profile carries the output dirs
// IntelliJ expects.
func ijCompilerXml(checkJar, moduleName string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <component name="CompilerConfiguration">
    <annotationProcessing>
      <profile default="true" name="Default" enabled="true" />
      <profile name="Aixfy annotation processors" enabled="true">
        <processorPath useClasspath="false">
          <entry name="` + xmlEscape(checkJar) + `" />
        </processorPath>
        <sourceOutputDir name=".apt_generated" />
        <sourceTestOutputDir name=".apt_generated_tests" />
        <outputRelativeToContentRoot value="true" />
        <processorOptions />
        <module name="` + xmlEscape(moduleName) + `" />
      </profile>
    </annotationProcessing>
  </component>
</project>
`
}

// dotFactorypath is the Eclipse .factorypath: the single entry is
// the category-check jar, enabled, not batch mode. Eclipse runs
// the processors listed here while editing, and VS Code's JDT
// language server reads the same file for the same purpose.
func dotFactorypath(checkJar string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<factorypath>
    <factorypathentry kind="EXTJAR" id="` + xmlEscape(checkJar) + `" enabled="true" runInBatchMode="false"/>
</factorypath>
`
}

// aptPrefsContent is .settings/org.eclipse.jdt.apt.core.prefs:
// annotation processing on, reconcile (typing-time) processing on,
// generated sources under .apt_generated. The processor generates
// no sources, but APT wants the directory set.
const aptPrefsContent = `eclipse.preferences.version=1
org.eclipse.jdt.apt.aptEnabled=true
org.eclipse.jdt.apt.genSrcDir=.apt_generated
org.eclipse.jdt.apt.reconcileEnabled=true
`

// aptPrefsOwned are the four APT keys this tool owns in
// .settings/org.eclipse.jdt.apt.core.prefs. Everything else in
// that file belongs to the author (processor options, custom
// generated-source dirs, ...) and must survive a sync.
var aptPrefsOwned = []struct{ key, val string }{
	{"eclipse.preferences.version", "1"},
	{"org.eclipse.jdt.apt.aptEnabled", "true"},
	{"org.eclipse.jdt.apt.genSrcDir", ".apt_generated"},
	{"org.eclipse.jdt.apt.reconcileEnabled", "true"},
}

// mergeAptPrefs merges the four owned APT keys into an existing
// prefs file, preserving every other line byte-for-byte (comments,
// blank lines, the author's own processor options and generated
// dirs). An owned key present with a different value is replaced;
// a missing one is appended. A missing file yields the fresh
// content. The prefs file is shared with the author's own APT
// settings — rewriting it whole would silently drop them.
func mergeAptPrefs(data []byte) []byte {
	if len(bytes.TrimSpace(data)) == 0 {
		return []byte(aptPrefsContent)
	}
	seen := make(map[string]bool)
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if eq := strings.Index(line, "="); eq > 0 {
			key := strings.TrimSpace(line[:eq])
			for _, owned := range aptPrefsOwned {
				if key == owned.key {
					lines[i] = owned.key + "=" + owned.val
					seen[owned.key] = true
				}
			}
		}
	}
	for _, owned := range aptPrefsOwned {
		if !seen[owned.key] {
			lines = append(lines, owned.key+"="+owned.val)
		}
	}
	out := strings.Join(lines, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return []byte(out)
}

// isCategoryCheckJarEntry reports whether an editor-file entry
// points at the category-check jar this tool writes. The tool
// always writes the jar under <tool-root>/tools/ (current layout)
// or <tool-root>/lib/tools/ (legacy layout), so the identifier is
// the tools/ suffix, not the bare file name: a same-named jar
// kept anywhere else — the author's own fork, or another tool's
// jar that happens to share the name — is the author's entry and
// must survive merges and strips (B-R6). A stale entry from a
// moved install still matches: it was written under tools/ too,
// just under a different root.
func isCategoryCheckJarEntry(path string) bool {
	p := filepath.ToSlash(path)
	return p == "tools/aixfy-category-check.jar" ||
		strings.HasSuffix(p, "/tools/aixfy-category-check.jar")
}

// isOwnCheckJarEntry reports whether an editor-file entry is one
// this merge may replace: either it matches the tools/ suffix
// above, or it points at exactly the jar path this run is wiring
// in (an entry pointing at the jar about to be written is ours
// by definition, whatever layout spelled it).
func isOwnCheckJarEntry(path, checkJar string) bool {
	if isCategoryCheckJarEntry(path) {
		return true
	}
	return checkJar != "" && filepath.ToSlash(path) == filepath.ToSlash(checkJar)
}

// mergeFactorypath merges the category-check jar into an existing
// Eclipse .factorypath, preserving every other processor entry:
// .factorypath is the shared factory path, where authors add their
// own processors (Lombok, MapStruct, Dagger, ...), so rewriting it
// whole would silently drop them. Entries pointing at the check
// jar are replaced with the current path; all others survive
// untouched — "the check jar" means an entry under tools/ (see
// isCategoryCheckJarEntry) or exactly the path being wired in, so
// a same-named jar the author keeps elsewhere is never touched.
// With checkJar == "" the check-jar entries are removed
// and nothing is added (the jar failed verification — the editor
// must not keep executing a refused jar). A missing file yields the
// fresh single-entry content; a malformed file, or a root that is
// not <factorypath>, is an error and the file is left untouched.
func mergeFactorypath(data []byte, checkJar string) ([]byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		if checkJar == "" {
			// No file and nothing to wire: nothing to write.
			return nil, nil
		}
		return []byte(dotFactorypath(checkJar)), nil
	}
	root, err := parseXMLTree(data)
	if err != nil {
		return nil, fmt.Errorf(".factorypath is not well-formed XML: %w", err)
	}
	if root.name != "factorypath" {
		return nil, fmt.Errorf(".factorypath root element is <%s>, not <factorypath>", root.name)
	}
	kept := root.children[:0]
	for _, c := range root.children {
		if c.name == "factorypathentry" && isOwnCheckJarEntry(c.attr("id"), checkJar) {
			continue
		}
		kept = append(kept, c)
	}
	root.children = kept
	if checkJar != "" {
		root.children = append(root.children, &xmlNode{name: "factorypathentry", attrs: []xml.Attr{
			{Name: xml.Name{Local: "kind"}, Value: "EXTJAR"},
			{Name: xml.Name{Local: "id"}, Value: checkJar},
			{Name: xml.Name{Local: "enabled"}, Value: "true"},
			{Name: xml.Name{Local: "runInBatchMode"}, Value: "false"},
		}})
	}
	return []byte(root.serialize()), nil
}

// xmlNode is a minimal generic XML element tree, for merging
// generated settings into an existing editor file without dropping
// the user's other settings. Element order, attributes, text and
// comments are preserved; only the annotation-processing profile
// this tool owns is replaced. Whitespace between elements is
// formatting and is re-emitted on write. Namespaces are refused
// outright by parseXMLTree (a namespaced element or attribute is
// an error) — compiler.xml and .factorypath have none, and
// rewriting a namespaced file prefix-less would corrupt it.
type xmlNode struct {
	name     string
	attrs    []xml.Attr
	children []*xmlNode
	text     string
	comment  string // non-empty when this node is a comment
}

// parseXMLTree parses data into a tree. A processing instruction
// (the <?xml ...?> header) is dropped — the writer emits the
// standard one. A DOCTYPE or any other directive is an error: it
// would be silently lost on write, so the merge refuses the file
// instead of rewriting it.
func parseXMLTree(data []byte) (*xmlNode, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var stack []*xmlNode
	var root *xmlNode
	for {
		tok, err := dec.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			// Namespaces are refused outright: the tree keeps
			// local names only, so a namespaced file would be
			// silently rewritten prefix-less. compiler.xml and
			// .factorypath have no namespaces; anything else is
			// left untouched by the caller.
			if t.Name.Space != "" {
				return nil, fmt.Errorf("namespaced element <%s:%s> is not supported by the merge", t.Name.Space, t.Name.Local)
			}
			for _, a := range t.Attr {
				if a.Name.Space != "" {
					return nil, fmt.Errorf("namespaced attribute %s:%s is not supported by the merge", a.Name.Space, a.Name.Local)
				}
			}
			n := &xmlNode{name: t.Name.Local, attrs: t.Attr}
			if len(stack) == 0 {
				root = n
			} else {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, n)
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, fmt.Errorf("unexpected closing tag </%s>", t.Name.Local)
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) == 0 {
				continue
			}
			if s := strings.TrimSpace(string(t)); s != "" {
				cur := stack[len(stack)-1]
				if cur.text != "" {
					cur.text += " "
				}
				cur.text += s
			}
		case xml.Comment:
			if len(stack) == 0 {
				continue
			}
			parent := stack[len(stack)-1]
			parent.children = append(parent.children, &xmlNode{comment: string(t)})
		case xml.ProcInst:
			// The <?xml ...?> header: re-emitted on write.
		case xml.Directive:
			return nil, fmt.Errorf("unsupported directive %q in XML", string(t))
		}
	}
	if root == nil {
		return nil, fmt.Errorf("no root element in XML")
	}
	if len(stack) != 0 {
		return nil, fmt.Errorf("unclosed element <%s>", stack[len(stack)-1].name)
	}
	return root, nil
}

// serialize renders the tree with two-space indent and the standard
// XML header. Childless elements are self-closing, matching the
// shape IntelliJ itself writes.
func (n *xmlNode) serialize() string {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	n.write(&sb, 0)
	return sb.String()
}

func (n *xmlNode) write(sb *strings.Builder, depth int) {
	indent := strings.Repeat("  ", depth)
	if n.comment != "" {
		sb.WriteString(indent + "<!--" + n.comment + "-->\n")
		return
	}
	sb.WriteString(indent + "<" + n.name)
	for _, a := range n.attrs {
		sb.WriteString(" " + a.Name.Local + `="` + xmlEscape(a.Value) + `"`)
	}
	if len(n.children) == 0 && n.text == "" {
		sb.WriteString(" />\n")
		return
	}
	sb.WriteString(">")
	if n.text != "" {
		sb.WriteString(xmlEscape(n.text))
	}
	if len(n.children) > 0 {
		sb.WriteString("\n")
		for _, c := range n.children {
			c.write(sb, depth+1)
		}
		sb.WriteString(indent)
	}
	sb.WriteString("</" + n.name + ">\n")
}

// attr returns the value of the named attribute, or "" when absent.
func (n *xmlNode) attr(name string) string {
	for _, a := range n.attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// setAttr sets the named attribute, adding it when absent.
func (n *xmlNode) setAttr(name, value string) {
	for i, a := range n.attrs {
		if a.Name.Local == name {
			n.attrs[i].Value = value
			return
		}
	}
	n.attrs = append(n.attrs, xml.Attr{Name: xml.Name{Local: name}, Value: value})
}

// findChild returns the first child with the given name whose
// attribute attrKey equals attrVal (any value when attrVal is "").
func (n *xmlNode) findChild(name, attrKey, attrVal string) *xmlNode {
	for _, c := range n.children {
		if c.name != name || c.comment != "" {
			continue
		}
		if attrKey == "" || c.attr(attrKey) == attrVal {
			return c
		}
	}
	return nil
}

// findOrCreateChild returns the child, creating and appending it
// when missing.
func (n *xmlNode) findOrCreateChild(name string) *xmlNode {
	if c := n.findChild(name, "", ""); c != nil {
		return c
	}
	c := &xmlNode{name: name}
	n.children = append(n.children, c)
	return c
}

// ensureAixfyAnnotationProfile merges the Aixfy annotation-processing
// profile into an existing .idea/compiler.xml, preserving every
// other setting in the file: other components, other profiles, and
// other modules listed in this profile all survive. A profile that
// already exists keeps its shape — only the category-check entry in
// its processor path is replaced (a stale jar path refreshes, the
// author's other processors survive) and this module is ensured
// in its module list. A named child (sourceOutputDir, ...) carries
// one value: an existing child with the same name but a different
// value is replaced, not duplicated. Merging twice yields the same
// bytes.
// A malformed file, or a root element that is not <project>, is an
// error: the file is left untouched rather than rewritten from a
// guess.
func ensureAixfyAnnotationProfile(data []byte, checkJar, moduleName string) ([]byte, error) {
	root, err := parseXMLTree(data)
	if err != nil {
		return nil, fmt.Errorf("compiler.xml is not well-formed XML: %w", err)
	}
	if root.name != "project" {
		return nil, fmt.Errorf("compiler.xml root element is <%s>, not <project>", root.name)
	}
	comp := root.findChild("component", "name", "CompilerConfiguration")
	if comp == nil {
		comp = &xmlNode{name: "component", attrs: []xml.Attr{{Name: xml.Name{Local: "name"}, Value: "CompilerConfiguration"}}}
		root.children = append(root.children, comp)
	}
	ap := comp.findOrCreateChild("annotationProcessing")
	prof := ap.findChild("profile", "name", aptProfileName)
	if prof == nil {
		prof = &xmlNode{name: "profile", attrs: []xml.Attr{
			{Name: xml.Name{Local: "name"}, Value: aptProfileName},
			{Name: xml.Name{Local: "enabled"}, Value: "true"},
		}}
		ap.children = append(ap.children, prof)
	}
	prof.setAttr("enabled", "true")

	pp := prof.findOrCreateChild("processorPath")
	pp.setAttr("useClasspath", "false")
	// Preserve the author's own processors: only the
	// category-check entry is replaced, the rest survive.
	kept := pp.children[:0]
	for _, c := range pp.children {
		if c.name == "entry" && isOwnCheckJarEntry(c.attr("name"), checkJar) {
			continue
		}
		kept = append(kept, c)
	}
	pp.children = append(kept, &xmlNode{name: "entry", attrs: []xml.Attr{
		{Name: xml.Name{Local: "name"}, Value: checkJar},
	}})

	// A named child carries exactly one value: an existing child
	// with the same name but a different value is replaced, not
	// duplicated — two sourceOutputDir (or two
	// outputRelativeToContentRoot) values would leave IntelliJ
	// guessing which one wins, and the profile may be ignored.
	setNamedChild := func(name, attrKey, attrVal string) {
		for _, c := range prof.children {
			if c.name == name && c.comment == "" {
				c.setAttr(attrKey, attrVal)
				return
			}
		}
		prof.children = append(prof.children, &xmlNode{name: name, attrs: []xml.Attr{
			{Name: xml.Name{Local: attrKey}, Value: attrVal},
		}})
	}
	setNamedChild("sourceOutputDir", "name", ".apt_generated")
	setNamedChild("sourceTestOutputDir", "name", ".apt_generated_tests")
	setNamedChild("outputRelativeToContentRoot", "value", "true")
	if prof.findChild("processorOptions", "", "") == nil {
		prof.children = append(prof.children, &xmlNode{name: "processorOptions"})
	}
	// Other modules listed in this profile stay listed: only this
	// module is ensured present.
	if prof.findChild("module", "name", moduleName) == nil {
		prof.children = append(prof.children, &xmlNode{name: "module", attrs: []xml.Attr{
			{Name: xml.Name{Local: "name"}, Value: moduleName},
		}})
	}
	return []byte(root.serialize()), nil
}

// stripCategoryCheckFromCompilerXml removes the category-check
// jar entry from the Aixfy profile in an existing
// .idea/compiler.xml, leaving every other setting untouched. It
// is the counterpart of refreshCompilerXml for a jar that failed
// verification: the editor must not keep executing a refused jar
// through stale wiring. It reports whether the file changed. A
// missing or malformed file is left untouched (warned, never
// rewritten from a guess).
func stripCategoryCheckFromCompilerXml(ideaDir string, warn func(string)) bool {
	path := filepath.Join(ideaDir, "compiler.xml")
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	root, err := parseXMLTree(data)
	if err != nil {
		if warn != nil {
			warn(fmt.Sprintf("Could not clean the stale category-check wiring from .idea/compiler.xml (%v) — leaving the file unchanged; remove the Aixfy profile's processor entry by hand.", err))
		}
		return false
	}
	if root.name != "project" {
		return false
	}
	comp := root.findChild("component", "name", "CompilerConfiguration")
	if comp == nil {
		return false
	}
	ap := comp.findChild("annotationProcessing", "", "")
	if ap == nil {
		return false
	}
	prof := ap.findChild("profile", "name", aptProfileName)
	if prof == nil {
		return false
	}
	pp := prof.findChild("processorPath", "", "")
	if pp == nil {
		return false
	}
	kept := pp.children[:0]
	removed := false
	for _, c := range pp.children {
		if c.name == "entry" && isCategoryCheckJarEntry(c.attr("name")) {
			removed = true
			continue
		}
		kept = append(kept, c)
	}
	if !removed {
		return false
	}
	pp.children = kept
	if err := os.WriteFile(path, []byte(root.serialize()), 0644); err != nil {
		if warn != nil {
			warn(fmt.Sprintf("Could not write .idea/compiler.xml (%v) — the stale category-check wiring is still in place; remove the Aixfy profile's processor entry by hand.", err))
		}
		return false
	}
	return true
}

// refreshCompilerXml creates .idea/compiler.xml when missing and
// merges the Aixfy annotation-processing profile into it when
// present. It never fails the caller: a malformed existing file is
// reported through warn and left untouched, because the file is
// shared with the user's own compiler settings.
func refreshCompilerXml(ideaDir, checkJar, moduleName string, warn func(string)) {
	path := filepath.Join(ideaDir, "compiler.xml")
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			warn(fmt.Sprintf("Could not read .idea/compiler.xml (%v) — the category check was not wired into IntelliJ; fix the file or delete it and run `aixfy ide` again.", err))
			return
		}
		if err := os.WriteFile(path, []byte(ijCompilerXml(checkJar, moduleName)), 0644); err != nil {
			warn(fmt.Sprintf("Could not write .idea/compiler.xml (%v) — the category check was not wired into IntelliJ.", err))
		}
		return
	}
	merged, err := ensureAixfyAnnotationProfile(data, checkJar, moduleName)
	if err != nil {
		warn(fmt.Sprintf("Could not merge the category check into .idea/compiler.xml (%v) — leaving the file unchanged; the build still enforces the category rule.", err))
		return
	}
	if err := os.WriteFile(path, merged, 0644); err != nil {
		warn(fmt.Sprintf("Could not write .idea/compiler.xml (%v) — the category check was not wired into IntelliJ.", err))
	}
}
