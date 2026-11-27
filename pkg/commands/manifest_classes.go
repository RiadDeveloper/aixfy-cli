package commands

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"sort"
	"strings"
)

// Manifest class check — every class the merged manifest or the
// @Uses* annotations declare must exist in the jars the .aix
// ships, named exactly as it appears in the jar
// (fully-qualified). A typo used to pass the build and crash the
// app at runtime, because nothing ever compared the declared
// names against the compiled classes; the build only kept them
// from the shrinker (see gatherProguardRules). The check runs
// right after the merge (Run), against the merged
// AndroidRuntime.jar plus every jar that ships whole (shared
// plain jars and resource/shipped AARs) — before relocation and
// before R8/ProGuard rename anything, so the names compared are
// the names the manifest declares.
//
// When a declared class is missing, the build fails loudly
// naming the class, where it was declared, and the closest real
// class names from the shipped jars ("did you mean ...?").
// Suggestions come from the real jar contents, never a hardcoded
// list: a jar is a zip of classes, so listing and matching is
// straightforward.
//
// The annotation processor is NOT touched by this: it only reads
// the annotations; the check consumes its output
// (component_build_infos.json) and the merged manifest.

// classNameFromZipEntry converts one zip entry name to a
// fully-qualified class name, or reports it is not a class.
// Multi-release entries (META-INF/versions/<n>/com/foo/Bar.class)
// carry the same class as the base entry, so the version prefix
// is stripped; module-info is not a class anyone declares.
func classNameFromZipEntry(name string) (string, bool) {
	if !strings.HasSuffix(name, ".class") {
		return "", false
	}
	if strings.HasSuffix(name, "module-info.class") {
		return "", false
	}
	if strings.HasPrefix(name, "META-INF/versions/") {
		rest := name[len("META-INF/versions/"):]
		if i := strings.Index(rest, "/"); i >= 0 {
			name = rest[i+1:]
		} else {
			return "", false
		}
	}
	name = strings.TrimSuffix(name, ".class")
	return strings.ReplaceAll(name, "/", "."), true
}

// zipClassNames lists every class in an opened zip, as
// fully-qualified names.
func zipClassNames(z *zip.Reader) map[string]bool {
	classes := make(map[string]bool)
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if name, ok := classNameFromZipEntry(f.Name); ok {
			classes[name] = true
		}
	}
	return classes
}

// listJarClasses lists every class in a jar file, as
// fully-qualified names. A jar that cannot be opened is an
// error: silently skipping it would let a typo'd class pass.
func listJarClasses(jarPath string) (map[string]bool, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return zipClassNames(&zr.Reader), nil
}

// jarBytesClassNames is listJarClasses for jar bytes already in
// memory (a jar nested inside another zip).
func jarBytesClassNames(data []byte) (map[string]bool, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	return zipClassNames(z), nil
}

// aarClassNames lists the classes inside an AAR's classes.jar.
// An AAR with no classes.jar (code-less AAR) yields an empty
// set, not an error — there is simply nothing to check.
func aarClassNames(aarPath string) (map[string]bool, error) {
	zr, err := zip.OpenReader(aarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "classes.jar" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		return jarBytesClassNames(data)
	}
	return make(map[string]bool), nil
}

// aarBytesClassNames is aarClassNames for AAR bytes already in
// memory (an AAR nested inside a .aix).
func aarBytesClassNames(data []byte) (map[string]bool, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	for _, f := range z.File {
		if f.Name != "classes.jar" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		inner, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		return jarBytesClassNames(inner)
	}
	return make(map[string]bool), nil
}

// levenshtein is the edit distance between two strings, on
// runes. Class names are ASCII in practice; runes keep it
// correct for the odd non-ASCII package segment.
func levenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	if len(ar) == 0 {
		return len(br)
	}
	if len(br) == 0 {
		return len(ar)
	}
	prev := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur := make([]int, len(br)+1)
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 0
			if ar[i-1] != br[j-1] {
				cost = 1
			}
			cur[j] = min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(br)]
}

func min3(a, b, c int) int {
	if a <= b && a <= c {
		return a
	}
	if b <= c {
		return b
	}
	return c
}

// prefixMatch reports whether one simple name starts with the
// other and the shorter one is long enough to mean something.
func prefixMatch(a, b string) bool {
	ar, br := []rune(a), []rune(b)
	short, long := ar, br
	if len(br) < len(ar) {
		short, long = br, ar
	}
	if len(short) < 4 {
		return false
	}
	for i, r := range short {
		if long[i] != r {
			return false
		}
	}
	return true
}

func simpleName(fqn string) string {
	if i := strings.LastIndex(fqn, "."); i >= 0 {
		return fqn[i+1:]
	}
	return fqn
}

func packageName(fqn string) string {
	if i := strings.LastIndex(fqn, "."); i >= 0 {
		return fqn[:i]
	}
	return ""
}

// suggestClasses ranks the real classes from the shipped jars
// against a missing declared class, best first, at most three:
// same simple name in another package first, then the same
// simple name ignoring case, then a shared prefix (a typo'd
// name usually starts with the real one, or the other way
// round — "PropTestActivty" vs "PropTest"), then the closest
// spelling. A prefix match only counts when the shorter name is
// at least 4 runes, or every 2-letter class would "match"
// everything. A short name needs a small edit distance.
func suggestClasses(missing string, classes []string) []string {
	missingSimple := simpleName(missing)
	missingPkg := packageName(missing)
	maxDist := len([]rune(missingSimple)) / 3
	if maxDist < 1 {
		maxDist = 1
	}
	if maxDist > 3 {
		maxDist = 3
	}
	type candidate struct {
		name string
		tier int
		dist int
	}
	var cands []candidate
	for _, class := range classes {
		if class == missing {
			continue
		}
		cs := simpleName(class)
		switch {
		case cs == missingSimple:
			cands = append(cands, candidate{class, 0, 0})
		case strings.EqualFold(cs, missingSimple):
			cands = append(cands, candidate{class, 1, 0})
		case prefixMatch(cs, missingSimple):
			tier := 3
			if packageName(class) == missingPkg {
				tier = 2
			}
			cands = append(cands, candidate{class, tier, 0})
		default:
			if d := levenshtein(cs, missingSimple); d <= maxDist {
				tier := 5
				if packageName(class) == missingPkg {
					tier = 4
				}
				cands = append(cands, candidate{class, tier, d})
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].tier != cands[j].tier {
			return cands[i].tier < cands[j].tier
		}
		if cands[i].dist != cands[j].dist {
			return cands[i].dist < cands[j].dist
		}
		return cands[i].name < cands[j].name
	})
	if len(cands) > 3 {
		cands = cands[:3]
	}
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.name)
	}
	return out
}

// declaredManifestClasses collects every class the build
// declares in a manifest — the merged AndroidManifest.xml and
// the @Uses* annotations — with where each one was declared, so
// a failure can name the source. The two getters already
// resolve relative names against the package; <uses-library>
// and <profileable> strings ride in the build-info "activities"
// key but name libraries, not classes, and are skipped there.
func (bc *BuildCommand) declaredManifestClasses() (map[string][]string, error) {
	declared := make(map[string][]string)
	add := func(class, source string) {
		for _, s := range declared[class] {
			if s == source {
				return
			}
		}
		declared[class] = append(declared[class], source)
	}
	classes, err := bc.getManifestClasses()
	if err != nil {
		return nil, err
	}
	for _, class := range classes {
		add(class, "the merged AndroidManifest.xml")
	}
	for _, class := range bc.getBuildInfoClasses() {
		add(class, "the @Uses* annotations (component_build_infos.json)")
	}
	return declared, nil
}

// validateManifestClasses fails the build loudly when a class
// the manifest or the @Uses* annotations declare does not exist
// in the jars the .aix ships. The class set is the merged
// AndroidRuntime.jar plus every jar that ships whole: shared
// plain jars and resource/shipped AARs (their classes.jar).
// AARs whose classes were merged are covered by the merged jar;
// AARs shipped whole are covered by their own classes.jar.
// Callers run this right after the merge, before relocation and
// before R8/ProGuard, so the jar still holds the original names.
func (bc *BuildCommand) validateManifestClasses(artJarPath string) error {
	declared, err := bc.declaredManifestClasses()
	if err != nil {
		return err
	}
	if len(declared) == 0 {
		return nil
	}
	classes := make(map[string]bool)
	addJar := func(path, what string) error {
		names, err := listJarClasses(path)
		if err != nil {
			return fmt.Errorf("cannot read %s %q while checking manifest classes: %v", what, path, err)
		}
		for name := range names {
			classes[name] = true
		}
		return nil
	}
	if err := addJar(artJarPath, "the merged AndroidRuntime.jar"); err != nil {
		return err
	}
	for _, art := range bc.sharedJarArts {
		if err := addJar(art.ArtifactFile, "shared dependency "+art.Coordinate); err != nil {
			return err
		}
	}
	for _, art := range bc.shippedAarArts {
		names, err := aarClassNames(art.ArtifactFile)
		if err != nil {
			return fmt.Errorf("cannot read shipped AAR %q while checking manifest classes: %v", art.ArtifactFile, err)
		}
		for name := range names {
			classes[name] = true
		}
	}
	sorted := make([]string, 0, len(classes))
	for name := range classes {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)

	missing := make([]string, 0)
	for class := range declared {
		if !classes[class] {
			missing = append(missing, class)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	var lines []string
	for _, class := range missing {
		line := fmt.Sprintf("manifest declares class %q (%s) but no such class exists in the jars the .aix ships — the manifest must name the class exactly as it appears in the jar (fully-qualified name)", class, strings.Join(declared[class], " and "))
		if sug := suggestClasses(class, sorted); len(sug) > 0 {
			quoted := make([]string, len(sug))
			for i, s := range sug {
				quoted[i] = fmt.Sprintf("%q", s)
			}
			line += fmt.Sprintf("; did you mean %s?", strings.Join(quoted, " or "))
		} else {
			line += "; no class with a similar name exists in the shipped jars — check the spelling and the package"
		}
		lines = append(lines, line)
	}
	return fmt.Errorf("manifest class check failed:\n%s", strings.Join(lines, "\n"))
}

// aixClassNames lists every class a built .aix ships: the merged
// AndroidRuntime.jar, every shared plain jar under files/, and
// every shipped AAR's classes.jar. Used by `aixfy classes`.
func aixClassNames(aixPath string) (map[string]bool, error) {
	zr, err := zip.OpenReader(aixPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	classes := make(map[string]bool)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		switch {
		case strings.HasSuffix(f.Name, ".jar"):
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, err
			}
			names, err := jarBytesClassNames(data)
			if err != nil {
				return nil, err
			}
			for name := range names {
				classes[name] = true
			}
		case strings.HasSuffix(f.Name, ".aar"):
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, err
			}
			names, err := aarBytesClassNames(data)
			if err != nil {
				return nil, err
			}
			for name := range names {
				classes[name] = true
			}
		}
	}
	return classes, nil
}
