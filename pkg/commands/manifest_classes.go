package commands

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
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
// One exception, and it is narrow on purpose: a class declared
// ONLY in a dependency AAR's manifest — never in the extension's
// own src/AndroidManifest.xml and never in its @Uses*
// annotations — is a phantom declaration by a third-party AAR,
// not a typo by the extension author. Google's own
// play-services-nearby 19.5.1 declares
// com.google.android.gms.nearby.exposurenotification.WakeUpService
// in its manifest while shipping no such class in its
// classes.jar; failing on it would make the extension
// unbuildable through no fault of the author's, and the author
// cannot fix Google's AAR. Such a class warns LOUDLY, naming
// the class and the AAR that declares it, and the build
// continues with the declaration passed through exactly as the
// AAR wrote it. Anything whose provenance cannot be determined
// — the extension's own manifest unreadable, no dependency
// manifests to consult — fails closed, exactly as before. The
// extension's own declarations never get the exemption: a typo
// in the author's own manifest or annotations still fails the
// build.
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
// The listing is dex-aware (dexJarClassNames): a built jar
// holds classes.dex, not .class files, and a plain listing
// would come back empty for exactly the classes the jar
// carries — the same empty answer the .aix path used to give
// before it went dex-aware.
func listJarClasses(jarPath string) (map[string]bool, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return dexJarClassNamesFromReader(&zr.Reader)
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
// set, not an error — there is simply nothing to check. The
// classes.jar is read dex-aware: a built classes.jar holds
// classes.dex, not .class files, and a plain listing would come
// back empty for exactly the extension's own classes.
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
		return dexJarClassNames(data)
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
		return dexJarClassNames(inner)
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

// manifestClassesFromData parses one AndroidManifest.xml and
// returns every class it declares (the application subclass,
// backup agent, manage-space activity, app component factory,
// activities + aliases, services, receivers, providers,
// instrumentations), with relative names resolved against the
// manifest's own package. One parser reads the merged manifest,
// the extension's own manifest, and each dependency AAR's
// manifest, so a name resolves the same way wherever it is
// read: the merger already resolved each library's relative
// names against that library's package before merging, so the
// merged manifest and the AAR manifest agree on the
// fully-qualified name.
func manifestClassesFromData(data []byte) ([]string, error) {
	type ManifestComponent struct {
		Name               string `xml:"http://schemas.android.com/apk/res/android name,attr"`
		ParentActivityName string `xml:"http://schemas.android.com/apk/res/android parentActivityName,attr"`
		TargetActivity     string `xml:"http://schemas.android.com/apk/res/android targetActivity,attr"`
	}
	type ManifestApplication struct {
		Name                string              `xml:"http://schemas.android.com/apk/res/android name,attr"`
		BackupAgent         string              `xml:"http://schemas.android.com/apk/res/android backupAgent,attr"`
		ManageSpaceActivity string              `xml:"http://schemas.android.com/apk/res/android manageSpaceActivity,attr"`
		AppComponentFactory string              `xml:"http://schemas.android.com/apk/res/android appComponentFactory,attr"`
		Activities          []ManifestComponent `xml:"activity"`
		ActivityAliases     []ManifestComponent `xml:"activity-alias"`
		Services            []ManifestComponent `xml:"service"`
		Receivers           []ManifestComponent `xml:"receiver"`
		Providers           []ManifestComponent `xml:"provider"`
	}
	type ManifestXML struct {
		Package          string              `xml:"package,attr"`
		Application      ManifestApplication `xml:"application"`
		Instrumentations []ManifestComponent `xml:"instrumentation"`
	}

	var m ManifestXML
	if err := xml.Unmarshal(data, &m); err != nil {
		return nil, err
	}

	// Manifest class names are usually relative (".Bar", or a bare
	// "Bar"): expand them against the manifest's package, or the
	// keep rule becomes the invalid `-keep class .Bar`.
	resolve := func(name string) string {
		if name == "" {
			return ""
		}
		if strings.HasPrefix(name, ".") {
			return m.Package + name
		}
		if !strings.Contains(name, ".") {
			if m.Package == "" {
				return name
			}
			return m.Package + "." + name
		}
		return name
	}

	var classes []string
	add := func(name string) {
		if name != "" {
			classes = append(classes, resolve(name))
		}
	}
	addClasses := func(components []ManifestComponent) {
		for _, c := range components {
			add(c.Name)
		}
	}
	add(m.Application.Name)
	// Application-level class attributes (same set rewriteManifestXML
	// in resrename.go treats as class names): without these, a
	// backup agent, manage-space activity or app component factory
	// is renamed/stripped while the manifest still names it.
	add(m.Application.BackupAgent)
	add(m.Application.ManageSpaceActivity)
	add(m.Application.AppComponentFactory)
	for _, c := range m.Application.Activities {
		add(c.Name)
		add(c.ParentActivityName)
	}
	for _, c := range m.Application.ActivityAliases {
		add(c.Name)
		add(c.TargetActivity)
	}
	addClasses(m.Application.Services)
	addClasses(m.Application.Receivers)
	addClasses(m.Application.Providers)
	addClasses(m.Instrumentations)

	return classes, nil
}

// manifestClassesFromFile is manifestClassesFromData for a
// manifest file on disk.
func manifestClassesFromFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	classes, err := manifestClassesFromData(data)
	if err != nil {
		return nil, fmt.Errorf("could not parse the manifest at %s: %w", path, err)
	}
	return classes, nil
}

// aarDeclaredClasses parses every dependency AAR's extracted
// manifest once and returns, for each class it declares, the
// coordinates of the AARs declaring it. It uses the same
// dependency enumeration as the manifest merger, so the set of
// manifests consulted here is exactly the set whose
// declarations landed in the merged manifest. A nil lib (unit
// tests) yields an empty map: with no dependency manifests to
// consult, no exemption can be attributed and the check fails
// closed, as before. An AAR manifest that cannot be read or
// parsed is skipped: the merger reads the same files, so a
// declaration the merged manifest carries cannot have come
// from a manifest the merger could not read.
func (bc *BuildCommand) aarDeclaredClasses(cfg *config.Config) (map[string][]string, error) {
	declared := make(map[string][]string)
	if bc.lib == nil {
		return declared, nil
	}
	deps, err := bc.extensionDependencies(cfg, false, false, true)
	if err != nil {
		return nil, err
	}
	for _, art := range deps {
		if art.Packaging != "aar" {
			continue
		}
		if art.Scope != resolver.ScopeRuntime && art.Scope != resolver.ScopeCompile {
			continue
		}
		dir := extractedAarDirFor(bc.fs, art)
		if dir == "" {
			continue
		}
		classes, err := manifestClassesFromFile(filepath.Join(dir, "AndroidManifest.xml"))
		if err != nil {
			continue
		}
		for _, class := range classes {
			declared[class] = append(declared[class], art.Coordinate)
		}
	}
	for class := range declared {
		sort.Strings(declared[class])
	}
	return declared, nil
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
//
// The one exception is the AAR phantom exemption (see the file
// comment): a missing class declared ONLY by a dependency AAR's
// manifest warns loudly and the build continues; a missing class
// the extension's own code declares — its own manifest or its
// @Uses* annotations — or one whose provenance cannot be
// determined, fails the build as before.
// shippedAarClassNames lists a shipped AAR's classes, preferring
// the extracted classes.jar through the cached jar scan (speed
// round 2026-12-16): aarClassNames decompresses the whole
// classes.jar out of the AAR on every build, and on AdMob-scale
// builds the manifest check walks shipped AAR after shipped AAR
// until every declared class is found. The extracted copy is
// the same bytes the resolver unpacked, and jarScan revalidates
// it by size+mtime before serving the cached listing. Any
// doubt — no extraction, an unreadable extracted jar, or an
// empty listing (a dex-carrying classes.jar the entry listing
// cannot see) — falls back to reading the AAR itself, with its
// original error semantics.
func (bc *BuildCommand) shippedAarClassNames(art resolver.Artifact) (map[string]bool, error) {
	if dir := bc.extractedAarDir(art); dir != "" {
		if entries, err := bc.jarClasses(filepath.Join(dir, "classes.jar")); err == nil && len(entries) > 0 {
			names := make(map[string]bool, len(entries))
			for _, entry := range entries {
				if name, ok := classNameFromZipEntry(entry); ok {
					names[name] = true
				}
			}
			if len(names) > 0 {
				return names, nil
			}
		}
	}
	return aarClassNames(art.ArtifactFile)
}

func (bc *BuildCommand) validateManifestClasses(cfg *config.Config, artJarPath string) error {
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
	// The whole-shipped jars are consulted only while some
	// declared class is still unfound: listing a shipped AAR
	// decompresses its whole classes.jar, and on the happy path
	// the merged jar already holds every declared class, so
	// that decompression (the bulk of this check on AdMob-scale
	// builds) bought nothing. An unreadable shipped jar still
	// fails the build whenever the check actually needs it; a
	// jar the check never needed is validated by the merge and
	// packaging steps that ship it, exactly as before.
	stillMissing := func() bool {
		for class := range declared {
			if !classes[class] {
				return true
			}
		}
		return false
	}
	for _, art := range bc.sharedJarArts {
		if !stillMissing() {
			break
		}
		if err := addJar(art.ArtifactFile, "shared dependency "+art.Coordinate); err != nil {
			return err
		}
	}
	for _, art := range bc.shippedAarArts {
		if !stillMissing() {
			break
		}
		names, err := bc.shippedAarClassNames(art)
		if err != nil {
			return fmt.Errorf("cannot read shipped AAR %q while checking manifest classes: %v", art.ArtifactFile, err)
		}
		for name := range names {
			classes[name] = true
		}
	}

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
	// The sorted class list feeds only the "did you mean"
	// suggestions below, so it is built only once something is
	// actually missing — sorting tens of thousands of names on
	// every happy-path build was pure waste.
	sorted := make([]string, 0, len(classes))
	for name := range classes {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)

	// Split the missing classes by provenance. "Own" is every
	// class the extension's own code declares: its own
	// src/AndroidManifest.xml, and its @Uses* annotations. The
	// build infos cannot be taken at face value for the second
	// half: the processor copies the merged manifest's
	// components into component_build_infos.json too (so MIT's
	// CreateManifest writes them into the app manifest), which
	// means an AAR-declared component also shows up there
	// wearing an "@Uses*" label. A build-info class counts as
	// the author's own annotation only when the merged manifest
	// does NOT declare it — @Uses* classes never reach the
	// merged manifest, which is built from the src manifest
	// plus the AAR manifests alone. When the extension's own
	// manifest cannot be read, provenance cannot be proven for
	// any class, so nothing is exempted and the check fails
	// closed, exactly as before.
	own := make(map[string]bool)
	mergedClasses, err := bc.getManifestClasses()
	if err != nil {
		return err
	}
	merged := make(map[string]bool, len(mergedClasses))
	for _, class := range mergedClasses {
		merged[class] = true
	}
	for _, class := range bc.getBuildInfoClasses() {
		if !merged[class] {
			own[class] = true
		}
	}
	ownKnown := true
	if srcClasses, err := manifestClassesFromFile(filepath.Join(bc.fs.SrcDir(), "AndroidManifest.xml")); err == nil {
		for _, class := range srcClasses {
			own[class] = true
		}
	} else {
		ownKnown = false
	}
	var fail, exempt []string
	exemptDeclarants := make(map[string][]string)
	if ownKnown {
		aarDeclared, err := bc.aarDeclaredClasses(cfg)
		if err != nil {
			return fmt.Errorf("cannot list dependency AAR manifests while checking manifest classes: %v", err)
		}
		for _, class := range missing {
			if own[class] {
				fail = append(fail, class)
			} else if declarants := aarDeclared[class]; len(declarants) > 0 {
				exempt = append(exempt, class)
				exemptDeclarants[class] = declarants
			} else {
				// Declared nowhere the check can attribute:
				// fail closed rather than guess.
				fail = append(fail, class)
			}
		}
	} else {
		fail = missing
	}
	if len(exempt) > 0 {
		var lines []string
		for _, class := range exempt {
			lines = append(lines, fmt.Sprintf("  - %q is declared in the manifest of %s, but that AAR ships no such class — a phantom declaration by the AAR, not a typo in this extension. The build continues: the author cannot fix a third-party AAR's manifest, and the declaration is passed through exactly as the AAR wrote it.", class, strings.Join(exemptDeclarants[class], ", ")))
		}
		bc.lgr.Warn("manifest declares classes that no shipped jar contains, declared only by a dependency AAR's manifest (not by this extension's code):\n" + strings.Join(lines, "\n"))
	}
	if len(fail) == 0 {
		return nil
	}
	var lines []string
	for _, class := range fail {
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
// Jars are read dex-aware (dexJarClassNames): a built .aix ships
// its code as a dex jar — classes.jar holds classes.dex, not
// .class files — and a plain listing would omit every one of the
// extension's own component classes.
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
		// E8R4-02: the suffix check is case-insensitive — a
		// staged Foo.JAR / Foo.AAR is a jar/AAR everywhere else
		// in the tool (HasExtFold at listing, sync and merge
		// time), so skipping it here listed 0 classes with no
		// warning while aixHasCodeEntries (which lowercases)
		// still saw a code jar. The entry's original spelling
		// is kept for the warning messages below.
		name := strings.ToLower(f.Name)
		switch {
		case strings.HasSuffix(name, ".jar"):
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, err
			}
			// A .jar-suffixed entry that is not a readable jar
			// (a .jar shipped as an asset, say) is skipped
			// with a warning naming the entry — failing the
			// whole listing over one data file would hide the
			// real jars, the same posture `aixfy diff` takes
			// for an unreadable code jar.
			names, err := dexJarClassNames(data)
			if err != nil {
				fmt.Fprintf(os.Stderr, "WARNING: skipping %q in %s: not a readable jar (%v)\n", f.Name, aixPath, err)
				continue
			}
			for name := range names {
				classes[name] = true
			}
		case strings.HasSuffix(name, ".aar"):
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, err
			}
			// An .aar-suffixed entry that is not a readable
			// AAR (an .aar shipped as an asset, say) is
			// skipped with a warning naming the entry — the
			// same posture as the .jar case above (D4-L4):
			// failing the whole listing over one data file
			// used to hide the real jars.
			names, err := aarBytesClassNames(data)
			if err != nil {
				fmt.Fprintf(os.Stderr, "WARNING: skipping %q in %s: not a readable AAR (%v)\n", f.Name, aixPath, err)
				continue
			}
			for name := range names {
				classes[name] = true
			}
		}
	}
	return classes, nil
}
