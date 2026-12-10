package commands

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/resolver"
	"aixfy/pkg/utils"
)

// Repackaging whole AARs (round 6, AAR renaming).
//
// Round 5 ships resource-bearing AARs whole, with their original file
// names and package names. App Inventor de-duplicates AARs by package
// name (first wins), so two extensions shipping different versions of
// the same AAR silently resolve to one version. Repackaging fixes
// that: selected AARs are renamed under the extension's own package —
// classes, manifest package and resources — and ship as
// <ext-package>.repacked.<file>.aar, so two copies can never collide.
//
// Opt-in via `repackage_aars:` in aixfy.yml (Maven coordinates
// without the version, or file names for local AARs). With the key
// absent, behaviour is exactly round 5. See the design doc
// (aixfy-cli-go-analysis/round6-aar-rename-design.md) for the full
// algorithm this implements.
//
// Pipeline: the merge loop still decides which AARs ship whole; this
// runs in assemble(), before staging, and replaces the shippedAars
// entries of repackaged AARs with the repacked file paths. The merged
// jar is untouched — repackaged AAR classes never enter it.

// repackagePlan is one AAR selected for repackaging.
type repackagePlan struct {
	art          resolver.Artifact
	extracted    string // extracted AAR directory
	origName     string // e.g. appcompat-1.6.1.aar
	repackedName string // e.g. com.example.deptest.repacked.appcompat-1.6.1.aar
	libPkg       string // manifest package, e.g. androidx.appcompat
}

// repackageAars repackages every AAR listed in cfg.RepackageAars and
// swaps the shippedAars entries for the repacked files. No-op when
// the key is empty.
func (bc *BuildCommand) repackageAars(cfg *config.Config) error {
	if len(cfg.RepackageAars) == 0 {
		return nil
	}
	plans, err := bc.planRepackage(cfg)
	if err != nil {
		return err
	}
	if len(plans) == 0 {
		return nil
	}
	extPath, err := bc.extensionPackagePath()
	if err != nil {
		return err
	}
	extPkg := strings.ReplaceAll(extPath, "/", ".")
	// Combined class set of every repackaged AAR: one AAR's classes
	// may reference another repackaged AAR's classes (appcompat
	// calls into appcompat-resources), and those references must
	// move together, or the first AAR keeps pointing at the
	// original names the second AAR no longer has.
	allClasses := make(map[string]bool)
	for _, plan := range plans {
		classes, err := listAarClasses(plan.extracted)
		if err != nil {
			return fmt.Errorf("could not list classes of %s: %w", plan.origName, err)
		}
		for c := range classes {
			if !bc.keptByOriginalNames(cfg, c) {
				allClasses[c] = true
			}
		}
	}
	// classMaps collects every relocated class (dotted form) so the
	// build-infos fragments can be renamed defensively (§3.5).
	classMaps := make(map[string]string)
	for _, plan := range plans {
		m, err := bc.repackageOneAar(plan, cfg, extPath, extPkg, allClasses)
		if err != nil {
			return err
		}
		for k, v := range m {
			classMaps[k] = v
		}
		// Swap the shipped entry for the repacked file.
		for i, shipped := range bc.shippedAars {
			if shipped == plan.art.ArtifactFile {
				repacked := filepath.Join(bc.fs.BuildDir(), "repacked-aars", plan.repackedName)
				bc.shippedAars[i] = repacked
				if bc.repackedAarPaths == nil {
					bc.repackedAarPaths = make(map[string]bool)
				}
				bc.repackedAarPaths[repacked] = true
				// Carry the shared flag across the swap, or a
				// shared AAR that is also repackaged would lose
				// it and get its classes stripped by
				// optimize_aars in stageShippedAars.
				if bc.sharedAarPaths[shipped] {
					if bc.sharedAarPaths == nil {
						bc.sharedAarPaths = make(map[string]bool)
					}
					delete(bc.sharedAarPaths, shipped)
					bc.sharedAarPaths[repacked] = true
				}
			}
		}
	}
	if len(classMaps) > 0 {
		// A failed rename must fail the build: with the classes
		// relocated but build-infos still naming the old ones,
		// the shipped .aix is wrong and only fails at MIT
		// app-build time. A warning is not enough.
		origPkgs := make([]string, 0, len(plans))
		for _, plan := range plans {
			origPkgs = append(origPkgs, plan.libPkg)
		}
		if err := bc.renameBuildInfosClasses(classMaps, origPkgs); err != nil {
			return fmt.Errorf("could not rename classes in component_build_infos.json: %w", err)
		}
	}
	return nil
}

// planRepackage matches the config entries against the resource AARs
// this build ships, and validates each one. Unknown entries, AARs
// with assets/ or libs/, and JNI-named packages missing from
// original_names are hard errors.
func (bc *BuildCommand) planRepackage(cfg *config.Config) ([]repackagePlan, error) {
	// Map the shipped resource AARs by coordinate and by file name.
	// The file-name map is keyed by base name only, so two shipped
	// AARs sharing a file name (e.g. a local and a remote one) are
	// ambiguous by name — record that instead of letting the later
	// one silently win the lookup. The same applies to coordinates:
	// two shipped versions of one group:artifact (e.g. a local and
	// a remote AAR) must not let the later one silently win the
	// coordinate lookup either.
	byCoord := make(map[string]resolver.Artifact)
	byFile := make(map[string]resolver.Artifact)
	ambiguousFile := make(map[string][]string)
	ambiguousCoord := make(map[string][]string)
	for _, art := range bc.shippedArtifacts() {
		coord := art.GroupId() + ":" + art.ArtifactId()
		if _, ambiguous := ambiguousCoord[coord]; ambiguous {
			seen := false
			for _, c := range ambiguousCoord[coord] {
				if c == art.Coordinate {
					seen = true
					break
				}
			}
			if !seen {
				ambiguousCoord[coord] = append(ambiguousCoord[coord], art.Coordinate)
			}
		} else if prev, ok := byCoord[coord]; ok && prev.ArtifactFile != art.ArtifactFile {
			ambiguousCoord[coord] = []string{prev.Coordinate, art.Coordinate}
			delete(byCoord, coord)
		} else {
			byCoord[coord] = art
		}
		base := filepath.Base(art.ArtifactFile)
		if _, ambiguous := ambiguousFile[base]; ambiguous {
			coord := art.GroupId() + ":" + art.ArtifactId()
			seen := false
			for _, c := range ambiguousFile[base] {
				if c == coord {
					seen = true
					break
				}
			}
			if !seen {
				ambiguousFile[base] = append(ambiguousFile[base], coord)
			}
			continue
		}
		if prev, ok := byFile[base]; ok && prev.ArtifactFile != art.ArtifactFile {
			ambiguousFile[base] = []string{prev.GroupId() + ":" + prev.ArtifactId(), art.GroupId() + ":" + art.ArtifactId()}
			delete(byFile, base)
			continue
		}
		byFile[base] = art
	}
	var plans []repackagePlan
	for _, entry := range cfg.RepackageAars {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		var art resolver.Artifact
		var ok bool
		if strings.Contains(entry, ":") {
			if coords, ambiguous := ambiguousCoord[entry]; ambiguous {
				return nil, fmt.Errorf("repackage_aars: %q matches more than one shipped AAR (%s) — use the file name instead of the group:artifact coordinate", entry, strings.Join(coords, ", "))
			}
			art, ok = byCoord[entry]
		} else {
			if coords, ambiguous := ambiguousFile[entry]; ambiguous {
				return nil, fmt.Errorf("repackage_aars: %q matches more than one shipped AAR (%s) — use the group:artifact coordinate instead of the file name", entry, strings.Join(coords, ", "))
			}
			art, ok = byFile[entry]
		}
		if !ok {
			return nil, fmt.Errorf("repackage_aars: %q matches no resource AAR in this build — check the coordinate (group:artifact, no version) or file name", entry)
		}
		dir := bc.extractedAarDir(art)
		if dir == "" {
			return nil, fmt.Errorf("repackage_aars: could not find the extracted AAR for %q", entry)
		}
		plan := repackagePlan{
			art:       art,
			extracted: dir,
			origName:  filepath.Base(art.ArtifactFile),
		}
		plan.repackedName = bc.extensionPackageDot() + ".repacked." + plan.origName
		pkg, err := aarManifestPackage(dir)
		if err != nil {
			return nil, fmt.Errorf("repackage_aars: %q: %w", entry, err)
		}
		plan.libPkg = pkg
		// assets/ and libs/ keep their original paths/names, so an
		// AAR carrying them cannot be repackaged — it must stay shared.
		if dirHasEntries(filepath.Join(dir, "assets")) {
			return nil, fmt.Errorf("repackage_aars: %q has assets/ — its assets keep their original paths, so it cannot be repackaged; remove it from repackage_aars and ship it shared instead", entry)
		}
		if dirHasEntries(filepath.Join(dir, "libs")) {
			return nil, fmt.Errorf("repackage_aars: %q has libs/ — the JARs in its libs/ folder keep their original names, so it cannot be repackaged; remove it from repackage_aars and ship it shared instead", entry)
		}
		if dirHasEntries(filepath.Join(dir, "jni")) {
			if err := bc.checkNativeNames(dir, cfg.OriginalNames); err != nil {
				return nil, fmt.Errorf("repackage_aars: %q: %w", entry, err)
			}
		}
		plans = append(plans, plan)
	}
	// Two shipped AARs can share a file name (different groups, same
	// artifactId+version — or two local files). Their repacked names
	// must differ, or the second repack overwrites the first one's
	// output file and its classes/resources are lost (D8).
	disambiguateRepackedNames(plans, bc.extensionPackageDot())
	// Every original_names entry must match a repackaged AAR, or it
	// is probably a typo.
	if len(cfg.OriginalNames) > 0 {
		used := make(map[string]bool)
		for _, plan := range plans {
			classes, err := listAarClasses(plan.extracted)
			if err != nil {
				// A classes.jar that cannot be listed (missing or
				// corrupt) used to be skipped silently, so the
				// validation below reported the misleading
				// "matches no class — check for a typo" instead of
				// the real problem. Fail with the cause named.
				return nil, fmt.Errorf("original_names: could not list classes of %s: %w", plan.origName, err)
			}
			// listAarClasses treats a missing classes.jar as an
			// empty class set (resource-only AARs repackage
			// fine) — but here the user explicitly named classes
			// to keep, so "no classes at all" is the real problem
			// and must be reported as such, not as a typo below.
			if _, statErr := os.Stat(filepath.Join(plan.extracted, "classes.jar")); os.IsNotExist(statErr) {
				return nil, fmt.Errorf("original_names: could not list classes of %s: the AAR has no classes.jar", plan.origName)
			}
			for _, pkg := range cfg.OriginalNames {
				// The used-set key must be the trimmed name: the
				// check below looks up strings.TrimSpace(pkg), so
				// recording the raw (whitespace-padded) entry made
				// every padded entry fail validation as "matches no
				// class" even when it matched.
				trimmed := strings.TrimSpace(pkg)
				pkgPath := strings.ReplaceAll(trimmed, ".", "/") + "/"
				for class := range classes {
					if strings.HasPrefix(class, pkgPath) {
						used[trimmed] = true
					}
				}
			}
		}
		for _, pkg := range cfg.OriginalNames {
			if !used[strings.TrimSpace(pkg)] {
				return nil, fmt.Errorf("original_names: %q matches no class in any repackaged AAR — check for a typo", pkg)
			}
		}
	}
	return plans, nil
}

// disambiguateRepackedNames gives colliding repacked names (two
// shipped AARs sharing a file name) distinct outputs: the
// disambiguator is derived from the artifact's coordinate, so two
// different coordinates can never collide. Plans with a unique file
// name keep the plain <ext>.repacked.<file>.aar name.
func disambiguateRepackedNames(plans []repackagePlan, extPkgDot string) {
	counts := make(map[string]int)
	for _, plan := range plans {
		counts[plan.origName]++
	}
	for i := range plans {
		if counts[plans[i].origName] < 2 {
			continue
		}
		plans[i].repackedName = extPkgDot + ".repacked." + repackDisambiguator(plans[i].art) + "." + plans[i].origName
	}
}

// repackDisambiguator is a short, deterministic, filesystem-safe tag
// for one artifact: the coordinate with separators flattened, plus a
// hash of the full coordinate, so two coordinates that flatten the
// same way still differ.
func repackDisambiguator(art resolver.Artifact) string {
	coord := art.Coordinate
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, coord)
	sum := sha256.Sum256([]byte(coord))
	return safe + "-" + hex.EncodeToString(sum[:4])
}

// shippedArtifacts returns the resolver artifacts behind
// bc.shippedAars, in merge order (recorded by the merge loop).
func (bc *BuildCommand) shippedArtifacts() []resolver.Artifact {
	return bc.shippedAarArts
}

// extensionPackageDot returns the extension's package in dotted form
// (com.example.deptest), read from components.json.
func (bc *BuildCommand) extensionPackageDot() string {
	extPath, err := bc.extensionPackagePath()
	if err != nil {
		return "repacked"
	}
	return strings.ReplaceAll(extPath, "/", ".")
}

var manifestPackageRe = regexp.MustCompile(`package=(?:"([^"]+)"|'([^']+)')`)

// aarManifestPackage reads an AAR's package from its (text)
// AndroidManifest.xml — a regex over the package attribute, the same
// approach Rush uses. Both quote styles: package='...' is legal XML
// and must read the same as package="...".
func aarManifestPackage(extractedDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(extractedDir, "AndroidManifest.xml"))
	if err != nil {
		return "", fmt.Errorf("could not read AndroidManifest.xml: %w", err)
	}
	m := manifestPackageRe.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("AndroidManifest.xml has no package attribute")
	}
	pkg := string(m[1])
	if pkg == "" {
		pkg = string(m[2])
	}
	return pkg, nil
}

// listAarClasses returns the .class entries of an AAR's classes.jar
// as internal names without the .class suffix. A resource-only AAR
// has no classes.jar: that is an empty class set, not an error —
// repackaging it (resources + manifest only) must work. A present
// but corrupt classes.jar still fails loudly.
func listAarClasses(extractedDir string) (map[string]bool, error) {
	classes := make(map[string]bool)
	zr, err := zip.OpenReader(filepath.Join(extractedDir, "classes.jar"))
	if err != nil {
		if os.IsNotExist(err) {
			return classes, nil
		}
		return nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, ".class") {
			classes[strings.TrimSuffix(f.Name, ".class")] = true
		}
	}
	return classes, nil
}

// ==========================================
// Repackaging one AAR
// ==========================================

// repackageOneAar renames one AAR's classes, manifest package and
// resources under the extension's package and writes the repacked AAR
// to <BuildDir>/repacked-aars/. It returns the relocated class map
// (original dotted name -> relocated dotted name) for the defensive
// build-infos rename.
func (bc *BuildCommand) keptByOriginalNames(cfg *config.Config, internal string) bool {
	for _, pkg := range cfg.OriginalNames {
		pkg = strings.TrimSpace(pkg)
		if pkg != "" && strings.HasPrefix(internal, strings.ReplaceAll(pkg, ".", "/")+"/") {
			return true
		}
	}
	return false
}

// buildResourceRenameTable maps every defined resource of an AAR to
// its repacked name (<prefix><name>), plus the R.txt field form of
// each name (dots and colons become underscores) and every styleable
// composite field (S_A, see styleableCompositeRenames).
// buildResourceRenameTable also returns the number of distinct
// resources renamed: the table holds two entries per dotted/colon
// resource (the plain name and its R.txt field form) plus the
// styleable composite fields, so len(table) overcounts — the repack
// log must report the distinct count, not the table size.
func buildResourceRenameTable(defs *resourceDefs, prefix string) (map[resDef]string, int) {
	renameTable := make(map[resDef]string)
	renamed := 0
	for d := range defs.defined {
		if d.typ == "id" {
			continue // ids are never renamed
		}
		if strings.HasPrefix(d.name, prefix) {
			continue // already repackaged once
		}
		renamed++
		renameTable[d] = prefix + d.name
		// R.txt stores the *field* name (dots and colons become
		// underscores), while XML stores the resource name — a style
		// called AlertDialog.AppCompat in XML is
		// AlertDialog_AppCompat in R.txt. Index the field form too,
		// so the R.txt rewrite finds the same rename.
		if field := resourceField(d.name); field != d.name {
			renameTable[resDef{typ: d.typ, name: field}] = prefix + field
		}
	}
	// Styleable composite fields (S_A): R.txt has one row per
	// composite, and the R.txt rewrite looks the whole composite
	// name up in this table — so the composites must be in it. The
	// classes.jar side renames the same fields from the same helper
	// (styleableCompositeRenames in relocateAarClasses), so the two
	// sides can never diverge again: a styleable whose name contains
	// "_" (e.g. ConstraintLayout_Layout) used to be missed here
	// because the lookupResRename fallback splits at the FIRST
	// underscore and looked up styleable "ConstraintLayout", which
	// is not defined — while the class side renamed the field, so
	// MIT's R class (built from R.txt) lacked it at runtime
	// (NoSuchFieldError).
	for _, pair := range styleableCompositeRenames(defs.styleables, renameTable) {
		key := resDef{typ: "styleable", name: pair[0]}
		// Never overwrite a defined entry: a styleable genuinely
		// named like another styleable's composite (S_A) owns that
		// R.txt row as its array row, and the two cannot coexist as
		// distinct R$styleable fields anyway.
		if _, ok := renameTable[key]; !ok {
			renameTable[key] = pair[1]
		}
	}
	return renameTable, renamed
}

// styleableCompositeRenames returns the (from, to) renames of every
// composite R$styleable field declared by the AAR: for each declared
// styleable S and each of its attrs A, the field S_A renames to
// renamedS_renamedA (android: attrs keep their android_ prefix).
// Pairs where neither side is renamed are skipped (from == to).
// This is the single source of truth for both the R.txt side
// (buildResourceRenameTable) and the classes.jar side
// (relocateAarClasses) — they must rename the same fields to the
// same names.
func styleableCompositeRenames(styleables map[string][]string, renameTable map[resDef]string) [][2]string {
	var out [][2]string
	for styleable, attrs := range styleables {
		renamedS, sOk := renameTable[resDef{typ: "styleable", name: styleable}]
		for _, attr := range attrs {
			isAndroid := strings.HasPrefix(attr, "android:")
			plain := strings.TrimPrefix(attr, "android:")
			renamedA, aOk := renameTable[resDef{typ: "attr", name: plain}]
			if !sOk && !aOk {
				continue
			}
			from := resourceField(styleable) + "_"
			to := resourceField(styleable) + "_"
			if sOk {
				to = resourceField(renamedS) + "_"
			}
			if isAndroid {
				from += "android_" + resourceField(plain)
				to += "android_" + resourceField(plain)
			} else if aOk {
				from += resourceField(plain)
				to += resourceField(renamedA)
			} else {
				from += resourceField(plain)
				to += resourceField(plain)
			}
			out = append(out, [2]string{from, to})
		}
	}
	return out
}

// lookupResRename is the R.txt / resource-XML rename lookup: the
// table first, then the styleable-composite fallback.
func lookupResRename(renameTable map[resDef]string, typ, name string) (string, bool) {
	if n, ok := renameTable[resDef{typ: typ, name: name}]; ok {
		return n, ok
	}
	// Styleable rows in R.txt are composites, S_A (or S_android_A):
	// the styleable and the attr are renamed separately. android:
	// attrs keep their name. This only runs for composites the table
	// does not already hold (e.g. a styleable the AAR's values XML
	// never declared) — buildResourceRenameTable covers every
	// declared one.
	if typ == "styleable" {
		if i := strings.Index(name, "_"); i > 0 {
			s, a := name[:i], name[i+1:]
			if rs, ok := renameTable[resDef{typ: "styleable", name: s}]; ok {
				if strings.HasPrefix(a, "android_") {
					return rs + "_" + a, true
				}
				if ra, ok := renameTable[resDef{typ: "attr", name: a}]; ok {
					return rs + "_" + ra, true
				}
				return rs + "_" + a, true
			}
		}
	}
	return "", false
}

func (bc *BuildCommand) repackageOneAar(plan repackagePlan, cfg *config.Config, extPath, extPkg string, allClasses map[string]bool) (map[string]string, error) {
	// Resource definitions, minus the ones App Inventor's own
	// runtime AARs already define (those stay shared — renaming
	// them in one library would split one shared resource into two).
	defs, err := collectResDefs(plan.extracted)
	if err != nil {
		return nil, fmt.Errorf("could not collect resource definitions for %s: %w", plan.origName, err)
	}
	// The exclusion set must be complete: if the provided
	// definitions cannot be collected, fail the build instead of
	// renaming resources the provided AARs define — that would
	// split one shared resource into two (D7).
	excluded, err := bc.providedResDefs(cfg)
	if err != nil {
		return nil, fmt.Errorf("could not collect provided resource definitions for %s: %w", plan.origName, err)
	}
	defs.subtract(excluded)

	prefix := strings.ReplaceAll(extPkg, ".", "_") + "_repacked_"
	renameTable, renamedResources := buildResourceRenameTable(defs, prefix)
	rename := func(typ, name string) (string, bool) {
		return lookupResRename(renameTable, typ, name)
	}

	// Classes of this AAR, minus original_names packages (those keep
	// their names because native code finds them by name).
	classes, err := listAarClasses(plan.extracted)
	if err != nil {
		return nil, fmt.Errorf("could not list classes of %s: %w", plan.origName, err)
	}
	kept := func(internal string) bool { return bc.keptByOriginalNames(cfg, internal) }
	relocated := make(map[string]bool) // internal names that move
	for class := range classes {
		if !kept(class) {
			relocated[class] = true
		}
	}
	// Dotted class map, for the manifest and the build infos.
	classMap := make(map[string]string) // original dotted -> relocated dotted
	for class := range relocated {
		orig := strings.ReplaceAll(class, "/", ".")
		classMap[orig] = extPkg + ".repacked." + orig
	}
	classRename := func(dotted string) (string, bool) {
		n, ok := classMap[dotted]
		return n, ok
	}

	// Intent action/category values that name a relocated class are
	// kept as strings (they are names, not classes).
	keepStrings := bc.intentNames(plan.extracted, classMap)

	// Relocate classes.jar with the per-AAR spec, plus class lines
	// for every other repackaged AAR's classes (cross-AAR refs).
	relocatedJar, err := bc.relocateAarClasses(plan, cfg, extPath, relocated, allClasses, defs, renameTable, keepStrings)
	if err != nil {
		return nil, err
	}
	defer os.Remove(relocatedJar)
	classesJarBytes, err := os.ReadFile(relocatedJar)
	if err != nil {
		return nil, err
	}

	// Rebuild the AAR: renamed resources, rewritten manifest and
	// R.txt, relocated classes.jar, everything else byte-identical.
	origAar, err := zip.OpenReader(plan.art.ArtifactFile)
	if err != nil {
		return nil, fmt.Errorf("could not open %s: %w", plan.origName, err)
	}
	defer origAar.Close()
	newPkg := extPkg + ".repacked." + plan.libPkg

	outDir := filepath.Join(bc.fs.BuildDir(), "repacked-aars")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return nil, err
	}
	outPath := filepath.Join(outDir, plan.repackedName)
	outFile, err := os.Create(outPath)
	if err != nil {
		return nil, err
	}
	// A failure after this point must not leave a partial repacked
	// AAR in repacked-aars/: the shipped entry is only swapped on
	// success, but stale partial files would accumulate.
	repacked := false
	defer func() {
		if !repacked {
			_ = os.Remove(outPath)
		}
	}()
	zw := zip.NewWriter(outFile)

	// Sorted entries + pinned timestamps: the repacked AAR must be
	// byte-identical across builds.
	entries := make([]*zip.File, 0, len(origAar.File))
	entries = append(entries, origAar.File...)
	sortZipEntries(entries)

	for _, file := range entries {
		name := file.Name
		var data []byte
		switch {
		case name == "classes.jar":
			data = classesJarBytes
		case name == "R.txt":
			raw, err := readZipEntry(file)
			if err != nil {
				zw.Close()
				outFile.Close()
				return nil, err
			}
			data = rewriteRTxt(raw, rename)
		case name == "AndroidManifest.xml":
			raw, err := readZipEntry(file)
			if err != nil {
				zw.Close()
				outFile.Close()
				return nil, err
			}
			data, err = rewriteManifestXML(raw, plan.libPkg, newPkg, rename, classRename)
			if err != nil {
				zw.Close()
				outFile.Close()
				return nil, fmt.Errorf("could not rewrite the manifest of %s: %w", plan.origName, err)
			}
		case strings.HasPrefix(name, "res/") && strings.HasSuffix(name, ".xml") && !strings.HasPrefix(name, "res/raw/"):
			raw, err := readZipEntry(file)
			if err != nil {
				zw.Close()
				outFile.Close()
				return nil, err
			}
			isValues := strings.HasPrefix(name, "res/values")
			data, err = rewriteResourceXML(raw, rename, isValues, classRename)
			if err != nil {
				zw.Close()
				outFile.Close()
				return nil, fmt.Errorf("could not rewrite %s in %s: %w", name, plan.origName, err)
			}
			name = renameResFilePath(name, rename)
		case strings.HasPrefix(name, "res/"):
			raw, err := readZipEntry(file)
			if err != nil {
				zw.Close()
				outFile.Close()
				return nil, err
			}
			data = raw
			name = renameResFilePath(name, rename)
		default:
			raw, err := readZipEntry(file)
			if err != nil {
				zw.Close()
				outFile.Close()
				return nil, err
			}
			data = raw
		}
		hdr := repackedEntryHeader(file, name)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			outFile.Close()
			return nil, err
		}
		if _, err := w.Write(data); err != nil {
			zw.Close()
			outFile.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		outFile.Close()
		return nil, err
	}
	if err := outFile.Close(); err != nil {
		return nil, err
	}
	repacked = true
	bc.lgr.Info(fmt.Sprintf("Repackaged %s as %s (%d resources renamed, %d classes relocated).", plan.origName, plan.repackedName, renamedResources, len(relocated)))
	return classMap, nil
}

// readZipEntry reads one zip entry fully.
func readZipEntry(file *zip.File) ([]byte, error) {
	rc, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// repackedEntryHeader builds the output header for one repacked AAR
// entry from the original entry's header: the (possibly renamed) name
// plus the pinned reproducible timestamp, and the original entry's
// compression method, unix mode, comment and extra fields. Forcing
// Deflate and dropping the rest used to re-deflate Stored .so files
// and lose entry metadata. Extra fields are filtered (see
// preservedZipExtra): timestamp and zip64 extras must not survive,
// or the repacked AAR would stop being byte-identical across builds.
func repackedEntryHeader(file *zip.File, name string) *zip.FileHeader {
	hdr := &zip.FileHeader{
		Name:           name,
		Method:         file.Method,
		Comment:        file.Comment,
		Extra:          preservedZipExtra(file.Extra),
		CreatorVersion: file.CreatorVersion,
		ReaderVersion:  file.ReaderVersion,
		// Strip setuid/setgid/sticky (0o7000) like normalizeJar does:
		// those bits must never survive into a shipped artifact.
		ExternalAttrs: file.ExternalAttrs &^ (0o7000 << 16),
	}
	hdr.SetModTime(utils.ReproducibleTime())
	return hdr
}

// preservedZipExtra keeps an entry's extra fields except the ones
// that would break reproducible builds or corrupt the entry: the
// extended-timestamp extra (0x5455) and the NTFS extra (0x000a)
// carry wall-clock times, and a zip64 extra (0x0001) holds the old
// sizes — Go's writer recomputes sizes itself, so a stale zip64
// extra would be wrong. Malformed trailing bytes are dropped.
// sortZipEntries orders AAR/jar entries by name for reproducible
// output. It must be a STABLE sort: two entries with the same name
// (legal in a zip) keep their input order, or the repacked artifact
// is not reproducible — sort.Slice reordered equal names.
func sortZipEntries(entries []*zip.File) {
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
}

func preservedZipExtra(extra []byte) []byte {
	var out []byte
	for len(extra) >= 4 {
		tag := uint16(extra[0]) | uint16(extra[1])<<8
		size := int(uint16(extra[2]) | uint16(extra[3])<<8)
		if len(extra) < 4+size {
			break
		}
		if tag != 0x5455 && tag != 0x000a && tag != 0x0001 {
			out = append(out, extra[:4+size]...)
		}
		extra = extra[4+size:]
	}
	return out
}

// providedAarDirName returns the extraction dir name for a provided
// AAR: the file stem plus a short hash of its coordinate. The plain
// stem used to be the whole name (B-P2-26), so two provided AARs
// that share a file basename — a runtime file and a cached or
// extension-provided artifact with the same name — extracted into
// the same directory: the second one found the first one's manifest
// already there, skipped its own extraction, and its resource
// definitions were never collected at all. The coordinate is the
// artifact's identity (runtime files carry their file name as the
// coordinate), so the hash keeps different artifacts apart while
// the same artifact still reuses its own extraction.
func providedAarDirName(art resolver.Artifact) string {
	stem := strings.TrimSuffix(filepath.Base(art.ArtifactFile), filepath.Ext(art.ArtifactFile))
	sum := sha256.Sum256([]byte(art.Coordinate))
	return stem + "-" + hex.EncodeToString(sum[:4])
}

// unionStyleableAttrs merges two attr lists for one styleable name,
// keeping first-seen order and dropping duplicates. Two provided
// AARs can declare the same styleable with different attrs
// (B-P2-26): overwriting the first list dropped its attrs from the
// exclusion set.
func unionStyleableAttrs(dst, src []string) []string {
	seen := make(map[string]bool, len(dst)+len(src))
	for _, a := range dst {
		seen[a] = true
	}
	for _, a := range src {
		if !seen[a] {
			seen[a] = true
			dst = append(dst, a)
		}
	}
	return dst
}

// providedResDefs collects the resource definitions of the project's
// provided AARs (App Inventor's own runtime libraries) — the
// exclusion set: resources they define are not renamed.
func (bc *BuildCommand) providedResDefs(cfg *config.Config) (*resourceDefs, error) {
	provided, err := bc.lib.ProvidedDependencies(cfg)
	if err != nil {
		return nil, err
	}
	out := &resourceDefs{defined: make(map[resDef]bool), styleables: make(map[string][]string)}
	for _, art := range provided {
		if art.Packaging != "aar" {
			continue
		}
		dir := bc.extractedAarDir(art)
		if dir == "" {
			// Provided AARs are not extracted at sync; extract this
			// one under the build dir (never into the repo tree).
			// The dir name is keyed by coordinate (see
			// providedAarDirName), not just the file stem.
			dir = filepath.Join(bc.fs.BuildDir(), "provided-aars", providedAarDirName(art))
			if _, err := os.Stat(filepath.Join(dir, "AndroidManifest.xml")); err != nil {
				// An unextractable provided AAR must fail the
				// build: silently skipping it would leave its
				// resources out of the exclusion set (D7).
				if err := utils.Unzip(art.ArtifactFile, dir); err != nil {
					return nil, fmt.Errorf("could not extract provided AAR %s: %w", art.ArtifactFile, err)
				}
			}
		}
		defs, err := collectResDefs(dir)
		if err != nil {
			// Same: an uncollectable provided AAR must fail the
			// build, not silently drop out of the exclusion set.
			return nil, fmt.Errorf("could not collect resource definitions of provided AAR %s: %w", art.ArtifactFile, err)
		}
		for d := range defs.defined {
			out.defined[d] = true
		}
		for s, attrs := range defs.styleables {
			out.styleables[s] = unionStyleableAttrs(out.styleables[s], attrs)
		}
	}
	return out, nil
}

// intentNames collects the android:name values of <action> and
// <category> elements in an AAR's manifest that name a relocated
// class — those are intent names and must be kept as strings.
func (bc *BuildCommand) intentNames(extractedDir string, classMap map[string]string) map[string]bool {
	keep := make(map[string]bool)
	data, err := os.ReadFile(filepath.Join(extractedDir, "AndroidManifest.xml"))
	if err != nil {
		return keep
	}
	// Small regex pass: <action android:name="..."/> and <category .../>.
	// Both quote styles: a manifest may use android:name='...' (the
	// old regex only matched double quotes, so a single-quoted name
	// was relocated instead of kept as an intent string).
	re := regexp.MustCompile(`<(?:action|category)\s+[^>]*android:name=(?:"([^"]+)"|'([^']+)')`)
	for _, m := range re.FindAllSubmatch(data, -1) {
		name := string(m[1])
		if name == "" {
			name = string(m[2])
		}
		if _, ok := classMap[name]; ok {
			keep[name] = true
		}
	}
	return keep
}

// relocateAarClasses builds the per-AAR relocator spec (classes +
// renamed R fields + kept intent strings), runs the bundled
// relocator jar on the AAR's classes.jar, desugars the result when
// the build has desugar on, and returns the path of the final jar
// (re-zipped with pinned timestamps and sorted entries, so the
// repacked AAR is reproducible).
func (bc *BuildCommand) relocateAarClasses(plan repackagePlan, cfg *config.Config, extPath string, relocated, allClasses map[string]bool, defs *resourceDefs, renameTable map[resDef]string, keepStrings map[string]bool) (string, error) {
	relocatorJar, err := bc.lib.RelocatorJar()
	if err != nil {
		return "", err
	}
	prefix := extPath + "/repacked/"
	libPkgPath := strings.ReplaceAll(plan.libPkg, ".", "/")

	var sb strings.Builder
	sb.WriteString("# Aixfy relocation spec — generated by `aixfy build` for " + plan.origName + ".\n")
	sb.WriteString("prefix " + prefix + "\n")
	sorted := make([]string, 0, len(relocated))
	for c := range relocated {
		sorted = append(sorted, c)
	}
	sort.Strings(sorted)
	for _, c := range sorted {
		sb.WriteString("class " + c + "\n")
	}
	// Classes of the other repackaged AARs: references to them
	// from this AAR must move to their repacked names too.
	extra := make([]string, 0, len(allClasses))
	for c := range allClasses {
		if !relocated[c] {
			extra = append(extra, c)
		}
	}
	sort.Strings(extra)
	for _, c := range extra {
		sb.WriteString("class " + c + "\n")
	}
	// The R class itself is never shipped in classes.jar (aapt
	// generates it from R.txt at app build time), so it is not in
	// `relocated` — but dozens of classes still reference
	// androidx/appcompat/R and R$<type>. Relocate those references
	// explicitly, one class line per R.txt type, or the repacked
	// classes keep stale references to the original package.
	rTypes := make(map[string]bool)
	for d := range defs.defined {
		rTypes[d.typ] = true
	}
	sb.WriteString("class " + libPkgPath + "/R\n")
	rTypeList := make([]string, 0, len(rTypes))
	for t := range rTypes {
		rTypeList = append(rTypeList, t)
	}
	sort.Strings(rTypeList)
	for _, t := range rTypeList {
		sb.WriteString("class " + libPkgPath + "/R$" + t + "\n")
	}
	// R-field renames: (type, field) -> renamed field. The R class
	// owner is <lib-pkg>/R$<type>.
	type fieldRename struct {
		owner, from, to string
	}
	var fields []fieldRename
	// One field rename per defined resource. (Iterate defs.defined,
	// not renameTable: the table also holds the R.txt field forms
	// and the styleable composites, which would emit the same
	// (owner, from, to) lines a second time.)
	for d := range defs.defined {
		newName, ok := renameTable[d]
		if !ok {
			continue // ids and already-prefixed names are never renamed
		}
		fields = append(fields, fieldRename{
			owner: libPkgPath + "/R$" + d.typ,
			from:  resourceField(d.name),
			to:    resourceField(newName),
		})
	}
	// Styleable composite fields: S_A -> renamedS_renamedA, added
	// when either side is defined. android: attrs keep their
	// android_ prefix: S_android_A -> renamedS_android_A.
	// Same helper as the R.txt side (buildResourceRenameTable), so
	// both sides rename the same fields to the same names.
	for _, pair := range styleableCompositeRenames(defs.styleables, renameTable) {
		fields = append(fields, fieldRename{
			owner: libPkgPath + "/R$styleable",
			from:  pair[0],
			to:    pair[1],
		})
	}
	sort.Slice(fields, func(i, j int) bool {
		if fields[i].owner != fields[j].owner {
			return fields[i].owner < fields[j].owner
		}
		return fields[i].from < fields[j].from
	})
	for _, f := range fields {
		sb.WriteString("field " + f.owner + " " + f.from + " " + f.to + "\n")
	}
	keptStrings := make([]string, 0, len(keepStrings))
	for s := range keepStrings {
		keptStrings = append(keptStrings, s)
	}
	sort.Strings(keptStrings)
	for _, s := range keptStrings {
		sb.WriteString("keep-string " + s + "\n")
	}
	// The repacked name's stem, not the original file name: two
	// AARs sharing a basename must not share intermediate files
	// either (D8). The stem is unique per plan once the repacked
	// names are disambiguated.
	stem := strings.TrimSuffix(plan.repackedName, ".aar")
	specPath := filepath.Join(bc.fs.BuildDir(), "relocation-"+stem+".txt")
	if err := os.WriteFile(specPath, []byte(sb.String()), 0644); err != nil {
		return "", fmt.Errorf("failed to write relocation spec: %w", err)
	}

	workDir := filepath.Join(bc.fs.BuildDir(), "repackaged-classes")
	if err := os.MkdirAll(workDir, 0755); err != nil {
		return "", err
	}
	inJar := filepath.Join(plan.extracted, "classes.jar")
	relocatedJar := filepath.Join(workDir, stem+".relocated.jar")
	args := append(fastJVMArgs(), "-jar", relocatorJar, inJar, relocatedJar, specPath)
	pr := &utils.ProcessRunner{LogCallback: bc.logLine}
	// Token "relocator": the relocator jar's main validates it.
	if err := pr.RunExecutableWithToken(bc.javaExe(), args, nil, jarsecurity.JarIDRelocator); err != nil {
		os.Remove(relocatedJar)
		return "", fmt.Errorf("relocation of %s failed: %w", plan.origName, err)
	}
	// A4-L4: same as relocateArtJar — the AAR's classes.jar can
	// carry .kotlin_module entries naming classes the spec just
	// moved. Only this AAR's own moved classes count (A5-L4):
	// the spec also lists the other repackaged AARs' classes
	// (extra) so references to them get rewritten, but a
	// .kotlin_module file names only this AAR's own declarations
	// — passing extra would drop this AAR's module whenever its
	// package appears in a sibling AAR, even when nothing in
	// this jar moved.
	if _, err := dropStaleKotlinModules(relocatedJar, relocated, func(msg string) { bc.lgr.Warn(msg) }); err != nil {
		os.Remove(relocatedJar)
		return "", fmt.Errorf("dropping stale Kotlin modules from %s failed: %w", plan.origName, err)
	}
	finalJar := relocatedJar
	// Desugar the repacked classes only when the sources are desugared
	// too (min_sdk < 24): at API 24+ lambdas and default methods are
	// native, and D8 desugars whatever it needs at dex time, so
	// desugaring here would only rewrite classes the build otherwise
	// leaves alone (S-4: the old code desugared repacked AARs whenever
	// desugar was on, while sources skipped the desugarer at min 24+).
	// Same content gate as the sources jar (see jarNeedsDesugar):
	// a relocated jar with no lambdas and no interface
	// default/static methods skips the JVM spawn.
	if cfg.Desugar && cfg.MinSDK < 24 && jarNeedsDesugar(relocatedJar) {
		desugaredJar := filepath.Join(workDir, stem+".desugared.jar")
		if err := bc.runDesugarer(relocatedJar, desugaredJar, cfg); err != nil {
			return "", fmt.Errorf("desugaring %s failed: %w", plan.origName, err)
		}
		os.Remove(relocatedJar)
		finalJar = desugaredJar
	}
	// Re-zip with pinned timestamps + sorted entries: neither the
	// relocator nor the desugarer guarantees deterministic zip
	// metadata, and the repacked AAR must be byte-identical across
	// builds.
	normalizedJar := filepath.Join(workDir, stem+".jar")
	if err := normalizeJar(finalJar, normalizedJar); err != nil {
		return "", err
	}
	if finalJar != relocatedJar {
		os.Remove(finalJar)
	} else {
		os.Remove(relocatedJar)
	}
	return normalizedJar, nil
}

// normalizeJar copies a jar with sorted entries and pinned
// timestamps, so its bytes are deterministic across builds.
func normalizeJar(inPath, outPath string) error {
	zr, err := zip.OpenReader(inPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	entries := make([]*zip.File, 0, len(zr.File))
	entries = append(entries, zr.File...)
	sortZipEntries(entries)
	outFile, err := os.Create(outPath)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(outFile)
	for _, file := range entries {
		// Directory entries carry no data and are implied by the
		// file entries; dropping them also removes stale entries
		// left at a relocated package's original path.
		if strings.HasSuffix(file.Name, "/") {
			continue
		}
		// Copy the entry's compressed stream verbatim (CreateRaw +
		// OpenRaw) instead of decompressing and recompressing it:
		// the upstream Java tools (relocator, R8, ProGuard, the
		// desugarer) compress with zlib, which beats Go's flate by
		// ~1% on class files — recompressing a relocated AdMob jar
		// cost 16 KB. The stream is copied byte-for-byte, so the
		// output stays reproducible as long as the input is, and
		// the sort above + the pinned timestamp below are what
		// actually normalize the jar. Extra fields and comments are
		// deliberately NOT copied: they can carry wall-clock times.
		rc, err := file.OpenRaw()
		if err != nil {
			zw.Close()
			outFile.Close()
			return err
		}
		hdr := &zip.FileHeader{
			Name:               file.Name,
			Method:             file.Method,
			CRC32:              file.CRC32,
			CompressedSize64:   file.CompressedSize64,
			UncompressedSize64: file.UncompressedSize64,
			// Strip setuid/setgid/sticky (0o7000) like copyAarEntries
			// does: those bits must never survive into a shipped
			// artifact (this jar feeds ProGuard/R8/desugar and
			// repacked AAR classes.jar).
			ExternalAttrs:  file.ExternalAttrs &^ (0o7000 << 16),
			CreatorVersion: file.CreatorVersion,
			ReaderVersion:  file.ReaderVersion,
		}
		hdr.SetModTime(utils.ReproducibleTime())
		w, err := zw.CreateRaw(hdr)
		if err != nil {
			zw.Close()
			outFile.Close()
			return err
		}
		// OpenRaw returns an io.Reader (no Close): the bytes come
		// straight from the input zip.
		if _, err := io.Copy(w, rc); err != nil {
			zw.Close()
			outFile.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		outFile.Close()
		return err
	}
	// FIMP-22: flush the content to disk before the caller renames
	// the file into place (same rule as copyFile): without it a
	// crash can leave a truncated jar behind after the rename, even
	// though the write "succeeded".
	if err := outFile.Sync(); err != nil {
		outFile.Close()
		return err
	}
	return outFile.Close()
}

// renameBuildInfosClasses renames relocated class names in the
// build-infos fragments (the extension's own manifest elements).
// origPkgs are the repackaged AARs' original manifest packages:
// a manifest element may name its class relatively (".Foo" or
// "Foo"), and only the package resolves it to the classMap key.
func (bc *BuildCommand) renameBuildInfosClasses(classMap map[string]string, origPkgs []string) error {
	path := filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var infos []map[string]interface{}
	if err := json.Unmarshal(data, &infos); err != nil {
		return err
	}
	var walk func(v interface{}, key string) interface{}
	walk = func(v interface{}, key string) interface{} {
		switch t := v.(type) {
		case string:
			// Bare class name (defensive: the processor never
			// emits these, but an old fixture does).
			if renamed, ok := classMap[t]; ok {
				return renamed
			}
			switch key {
			case "activities", "services", "broadcastReceivers", "contentProviders":
				return renameAndroidNames(t, classMap, origPkgs)
			case "broadcastReceiver":
				return renameLegacyReceiver(t, classMap, origPkgs)
			}
			return t
		case []interface{}:
			for i, e := range t {
				t[i] = walk(e, key)
			}
			return t
		case map[string]interface{}:
			for k, e := range t {
				t[k] = walk(e, k)
			}
			return t
		}
		return v
	}
	for _, info := range infos {
		walk(info, "")
	}
	// No HTML escaping (marshalMetadataJSON): the processor writes
	// these files with literal "<" in xmls strings, and MarshalIndent
	// would turn them into \u003c on every repack.
	out, err := marshalMetadataJSON(infos)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0644)
}

// androidNameRe matches an android:name attribute value in a
// build-info XML element string. The manifest path writes
// `android:name = "..."` (spaces around `=`); the annotation path
// writes MIT's exact `android:name="..."`. Group 1 is the attribute
// up to the opening quote, group 2 the value, group 3 the quote.
var androidNameRe = regexp.MustCompile(`(android:name\s*=\s*")([^"]*)(")`)

// renameAndroidNames replaces every android:name value in an XML
// element string that names a relocated class with its repacked
// name. Values that name nothing in the map — intent actions,
// meta-data keys, library names — are left untouched. The match
// keeps its original spacing; only the name itself is swapped.
func renameAndroidNames(s string, classMap map[string]string, origPkgs []string) string {
	return androidNameRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := androidNameRe.FindStringSubmatch(m)
		if parts == nil {
			return m
		}
		if renamed, ok := resolveClassName(parts[2], classMap, origPkgs); ok {
			return parts[1] + renamed + parts[3]
		}
		return m
	})
}

// resolveClassName maps a name as written in a build-info string to
// its repacked name: direct hit for fully-qualified names; a leading
// "." or a dotless name resolves against each repackaged AAR's
// manifest package (the processor keeps the spelling the manifest
// author wrote).
func resolveClassName(name string, classMap map[string]string, origPkgs []string) (string, bool) {
	if renamed, ok := classMap[name]; ok {
		return renamed, true
	}
	if strings.HasPrefix(name, ".") {
		for _, pkg := range origPkgs {
			if renamed, ok := classMap[pkg+name]; ok {
				return renamed, true
			}
		}
	} else if !strings.Contains(name, ".") {
		for _, pkg := range origPkgs {
			if renamed, ok := classMap[pkg+"."+name]; ok {
				return renamed, true
			}
		}
	}
	return "", false
}

// renameLegacyReceiver renames the class in a legacy
// "broadcastReceiver" value ("ClassName,action1,action2"): only the
// first comma-separated token is the class; the actions stay
// untouched. A value whose first token names no relocated class is
// returned unchanged.
func renameLegacyReceiver(s string, classMap map[string]string, origPkgs []string) string {
	head, tail := s, ""
	if i := strings.Index(s, ","); i >= 0 {
		head, tail = s[:i], s[i:]
	}
	if renamed, ok := resolveClassName(strings.TrimSpace(head), classMap, origPkgs); ok {
		return renamed + tail
	}
	return s
}

// ==========================================
// JNI .so string scan (original_names)
// ==========================================

var (
	jniFuncRe     = regexp.MustCompile(`^Java_([A-Za-z0-9_]+)$`)
	descriptorRe  = regexp.MustCompile(`L([A-Za-z0-9_/$]+);`)
	dottedClassRe = regexp.MustCompile(`\b([a-z][a-z0-9_]*\.)+[A-Z][A-Za-z0-9_]*\b`)
	// FP2-14: slash-separated class names, as FindClass and
	// RegisterNatives take them ("com/foo/Bar"): no L prefix or
	// ; suffix, so neither the descriptor nor the dotted scan
	// sees them. Package segments are lowercase, the class name
	// starts uppercase (inner classes keep their $). Like the
	// other scans, a match only counts when it names a class the
	// AAR actually ships — a bare path such as usr/lib/foo never
	// matches, and neither does a framework class.
	slashClassRe = regexp.MustCompile(`\b(?:[a-z][a-z0-9_]*/)+[A-Z][A-Za-z0-9_$]*`)
)

// checkNativeNames scans an AAR's .so files for class names the
// native code looks up (JNI function names, class descriptors,
// dotted class names). Any named class whose package is not in
// original_names is a hard error that prints the exact lines to add.
func (bc *BuildCommand) checkNativeNames(aarDir string, originalNames []string) error {
	classes, err := listAarClasses(aarDir)
	if err != nil {
		return fmt.Errorf("could not list classes for the JNI check: %w", err)
	}
	keptPkgs := make([]string, 0, len(originalNames))
	for _, pkg := range originalNames {
		pkg = strings.TrimSpace(pkg)
		if pkg != "" {
			keptPkgs = append(keptPkgs, strings.ReplaceAll(pkg, ".", "/")+"/")
		}
	}
	isKept := func(internal string) bool {
		for _, p := range keptPkgs {
			if strings.HasPrefix(internal, p) {
				return true
			}
		}
		return false
	}
	offenders := make(map[string]bool)
	jniDir := filepath.Join(aarDir, "jni")
	// Walk and read errors fail the check: silently skipping an
	// unreadable .so (or an unreadable jni/ subdirectory) would let
	// native code that finds classes by name ship unchecked — the
	// exact breakage this check exists to catch.
	walkErr := filepath.WalkDir(jniDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".so") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("could not read %s for the JNI check: %w", path, err)
		}
		for _, s := range printableStrings(data) {
			// JNI function names: Java_<pkg>_<Class>_<method>.
			if m := jniFuncRe.FindStringSubmatch(s); m != nil {
				if class := longestClassPrefix(demangleJniName(m[1]), classes); class != "" && !isKept(class) {
					offenders[classPackage(class)] = true
				}
				continue
			}
			// Class descriptors: Lcom/foo/Bar;
			for _, m := range descriptorRe.FindAllStringSubmatch(s, -1) {
				if classes[m[1]] && !isKept(m[1]) {
					offenders[classPackage(m[1])] = true
				}
			}
			// Dotted class names: com.foo.Bar
			for _, m := range dottedClassRe.FindAllString(s, -1) {
				internal := strings.ReplaceAll(m, ".", "/")
				if classes[internal] && !isKept(internal) {
					offenders[classPackage(internal)] = true
				}
			}
			// Slash-separated class names: FindClass("com/foo/Bar")
			// and RegisterNatives entries use the internal form
			// with no L prefix or ; suffix (FP2-14).
			for _, m := range slashClassRe.FindAllString(s, -1) {
				if classes[m] && !isKept(m) {
					offenders[classPackage(m)] = true
				}
			}
		}
		return nil
	})
	if walkErr != nil {
		return fmt.Errorf("could not scan native libraries in %s: %w", jniDir, walkErr)
	}
	if len(offenders) == 0 {
		return nil
	}
	var pkgs []string
	for p := range offenders {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	var lines []string
	for _, p := range pkgs {
		lines = append(lines, "  - '"+strings.ReplaceAll(p, "/", ".")+"'")
	}
	return fmt.Errorf("native code finds classes in %s by name, and those packages are not in original_names — renaming them would break the native calls; add to aixfy.yml:\noriginal_names:\n%s", strings.Join(pkgs, ", "), strings.Join(lines, "\n"))
}

// classPackage returns the dotted package of an internal class name.
func classPackage(internal string) string {
	if i := strings.LastIndex(internal, "/"); i >= 0 {
		return internal[:i]
	}
	return ""
}

// longestClassPrefix finds the longest prefix of a demangled JNI path
// that is a class in the AAR (the method name is the last segment).
func longestClassPrefix(demangled string, classes map[string]bool) string {
	parts := strings.Split(demangled, "/")
	for len(parts) > 1 {
		candidate := strings.Join(parts[:len(parts)-1], "/")
		if classes[candidate] {
			return candidate
		}
		parts = parts[:len(parts)-1]
	}
	return ""
}

// demangleJniName undoes JNI name mangling: _ -> /, _1 -> _, _2 -> ;,
// _3 -> [, _0XXXX -> the unicode character.
func demangleJniName(mangled string) string {
	var b strings.Builder
	for i := 0; i < len(mangled); {
		c := mangled[i]
		if c != '_' {
			b.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(mangled) {
			b.WriteByte('_')
			i++
			continue
		}
		switch mangled[i+1] {
		case '1':
			b.WriteByte('_')
			i += 2
		case '2':
			b.WriteByte(';')
			i += 2
		case '3':
			b.WriteByte('[')
			i += 2
		case '0':
			if i+6 <= len(mangled) {
				var r int
				fmt.Sscanf(mangled[i+2:i+6], "%04x", &r)
				b.WriteRune(rune(r))
				i += 6
			} else {
				b.WriteByte('_')
				i++
			}
		default:
			b.WriteByte('/')
			i++
		}
	}
	return b.String()
}

// printableStrings returns the runs of printable ASCII (>= 4 chars)
// in a binary blob, for .so string scanning.
func printableStrings(data []byte) []string {
	var out []string
	start := -1
	flush := func(end int) {
		if start >= 0 && end-start >= 4 {
			out = append(out, string(data[start:end]))
		}
		start = -1
	}
	for i, b := range data {
		if b >= 0x20 && b <= 0x7e {
			if start < 0 {
				start = i
			}
		} else {
			flush(i)
		}
	}
	flush(len(data))
	return out
}
