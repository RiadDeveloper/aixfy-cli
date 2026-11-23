package commands

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"aixfy/pkg/services"
)

// ResFile is one validated file under the project's `res/`
// directory: its path relative to res/ (e.g. "layout/main.xml"),
// its contents verbatim, and whether it is an XML file. Only XML
// files reach the app's res/ — see the note on ValidateResDir.
type ResFile struct {
	RelPath string
	Content []byte
	IsXML   bool
}

// resFilePathPattern is the path rule for a file under `res/`:
// the same MIT resource-directory rule as xmls (see
// xmlResPathPattern in xmls.go), but with any file extension, not
// just .xml — a drawable PNG lives at drawable/icon.png, a values
// file at values/strings.xml. The directory must be one of layout,
// values, drawable, mipmap, xml, color, menu, animator, anim (with
// an optional qualifier such as values-v21), and the file name must
// start with a lowercase letter and contain only letters, digits,
// '-', '+' and '_', followed by a dot and an extension. The
// directory is required, like in xmls: a bare file name would make
// MIT's XmlConfig.createXmls throw a NullPointerException at
// app-build time (see xmlResPathPattern).
var resFilePathPattern = regexp.MustCompile(`^(layout|values|drawable|mipmap|xml|color|menu|animator|anim)[a-zA-Z0-9-+_]*/[a-z][a-zA-Z0-9-+_]*\.[a-zA-Z0-9]+$`)

// ValidateResDir walks the project's `res/` directory and validates
// every file in it. A missing or empty `res/` returns (nil, nil)
// and changes nothing.
//
// What MIT does with extension resources (verified against
// appinventor-sources, not assumed):
//
//   - MIT has NO res/ consumption path for extensions. There is no
//     "resources" target in ComponentDescriptorConstants, nothing
//     ever reads <extCompDir>/res/, and MergeResources merges only
//     exploded AAR resources. A raw res/ file shipped in the .aix
//     never reaches the app's res/ or its APK.
//   - The ONLY way an extension contributes a file to the app's
//     res/ is the "xmls" array in component_build_infos.json:
//     XmlConfig.createXmls splits each "dir/name:content" string
//     on the first ':' and writes the content to res/<dir>/<name>.
//     That is the same mechanism as MIT's @UsesXmls annotation,
//     and the one `xmls:` in aixfy.yml already uses.
//
// So this maps `res/` onto what the build server actually reads:
//   - Every *.xml file under res/ is validated (well-formed XML,
//     MIT res-path rule) and embedded in
//     component_build_infos.json as a "dir/name:content" string,
//     exactly like an `xmls:` entry — so res/layout/main.xml
//     really becomes the app's res/layout/main.xml.
//   - Every other file (a drawable PNG, say) is staged raw into
//     the .aix at <package>/res/<path> for reference — it lands in
//     the imported project under
//     assets/external_comps/<package>/res/... — but the build
//     warns that MIT's build server never merges it into the app.
//     There is no honest way to make a non-XML extension resource
//     an app resource; the only MIT-blessed route for those is a
//     resource-bearing AAR (see aar.go).
//
// A file whose res-relative path is also listed in `xmls:` fails
// loudly: it would embed the same "dir/name:content" string twice.
// Every failure names the file and the problem. Files are returned
// in sorted path order, so the build is deterministic.
func ValidateResDir(projectDir string, xmls []string) ([]ResFile, error) {
	resDir := filepath.Join(projectDir, "res")
	info, err := os.Stat(resDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("res: cannot read the res/ directory: %v", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("res: %q is a file, not a directory", "res")
	}

	// The res-relative paths `xmls:` already covers, normalized
	// the same way ValidateXmls normalizes them. Keys are
	// case-folded: a res/ file and an xmls: entry differing only
	// by case embed the same resource on a case-insensitive
	// filesystem (see the collision check below).
	xmlsPaths := make(map[string]bool, len(xmls))
	for _, x := range xmls {
		rel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(x, "\\", "/")))
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
			continue // ValidateXmls owns that error
		}
		xmlsPaths[strings.ToLower(rel)] = true
	}

	// Staged res-relative paths, case-folded: on Windows/macOS
	// (case-insensitive filesystems) layout/mainA.xml and
	// layout/maina.xml stage to the same file, so the second copy
	// silently overwrites the first while the "xmls" array lists
	// both — the same failure mode as the assets: validators.
	// The walk is lexical, so the first-seen name in the error is
	// deterministic.
	seenRes := make(map[string]string)

	// The walk itself cannot escape res/ — but a symlink inside
	// res/ could point outside the project, so a linked file must
	// resolve to a real file inside the project directory. The
	// comparison is case-insensitive on Windows/macOS, whose
	// filesystems are case-insensitive — a resolved path differing
	// from the project dir only by case is still inside it (see
	// resolveInsideProject).
	var out []ResFile
	walkErr := filepath.WalkDir(resDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(resDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			resolved, err := resolveInsideProject(projectDir, path)
			if err != nil {
				if errors.Is(err, errEscapesProject) {
					return fmt.Errorf("res file %q escapes the project directory", rel)
				}
				return fmt.Errorf("res file %q cannot be resolved: %v", rel, err)
			}
			fi, err := os.Stat(resolved)
			if err != nil || fi.IsDir() {
				return fmt.Errorf("res file %q is not a file", rel)
			}
		}
		if !resFilePathPattern.MatchString(rel) {
			return fmt.Errorf("res file %q is not a valid Android resource path: the path must start with a resource directory — one of layout, values, drawable, mipmap, xml, color, menu, animator, anim (with an optional qualifier such as values-v21) — and the file name must start with a lowercase letter and contain only letters, digits, '-', '+' and '_'", rel)
		}
		if xmlsPaths[strings.ToLower(rel)] {
			return fmt.Errorf("res file %q is also listed in xmls: — it would be staged twice; keep it in one place", rel)
		}
		if prev, ok := seenRes[strings.ToLower(rel)]; ok {
			return fmt.Errorf("res files %q and %q differ only by case — on Windows/macOS (case-insensitive filesystems) they stage to the same file, so the second copy silently overwrites the first while the \"xmls\" array lists both; give them different file names", prev, rel)
		}
		seenRes[strings.ToLower(rel)] = rel
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("res file %q cannot be read: %v", rel, err)
		}
		// The extension check is case-insensitive on purpose:
		// a file ending in .XML is an XML file, and silently
		// treating it as a non-XML file would drop it from the
		// "xmls" array while the build warns — wrongly — that
		// it is not XML. MIT's build server only accepts
		// lowercase .xml (its XmlConfig regex requires it), so
		// an uppercase variant cannot reach the app as-is: fail
		// loudly and tell the author to rename it, instead of
		// shipping a .aix that quietly loses the file.
		isXML := services.HasExtFold(rel, ".xml")
		if isXML && !strings.HasSuffix(rel, ".xml") {
			return fmt.Errorf("res file %q has an uppercase .XML extension — MIT's build server only accepts lowercase .xml; rename it to %q", rel, rel[:len(rel)-len(".XML")]+".xml")
		}
		if isXML {
			if err := checkWellFormedXML(data); err != nil {
				return fmt.Errorf("res file %q is not well-formed XML: %v", rel, err)
			}
		}
		out = append(out, ResFile{RelPath: rel, Content: data, IsXML: isXML})
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out, nil
}

// ResXmlsBuildInfoStrings renders the XML entries from a validated
// `res/` directory the way MIT's ComponentProcessor renders
// @UsesXmls: one "dir/name:content" string per file, in sorted
// order. Non-XML files have no such rendering — the build server
// cannot consume them — so they are left out here.
func ResXmlsBuildInfoStrings(entries []ResFile) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsXML {
			out = append(out, e.RelPath+":"+string(e.Content))
		}
	}
	return out
}

// stageResFiles copies validated `res/` files into the raw build
// directory at res/<path> (e.g. res/layout/main.xml), so the .aix
// carries them at <package>/res/<path> — a mirror of the project
// layout, the same convention copyXmls uses for `xmls:` (raw copy
// at <package>/<path>). An empty list stages nothing.
func stageResFiles(projectDir, rawDir string, entries []ResFile) error {
	for _, e := range entries {
		src := filepath.Join(projectDir, "res", filepath.FromSlash(e.RelPath))
		dest := filepath.Join(rawDir, "res", filepath.FromSlash(e.RelPath))
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := copyFile(src, dest); err != nil {
			return err
		}
	}
	return nil
}
