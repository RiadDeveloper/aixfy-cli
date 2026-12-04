package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/utils"
)

// @Uses* support on the Go side of the build (the annotation
// processor does the reading; see
// aixfy-annotation-processor/.../UsesAnnotations.kt and
// MetadataGenerator.kt for the merge rules).
//
// Three jobs live here:
//  1. copyAnnotationAssets — stage the files @UsesAssets names
//     (they live under the project's assets/ directory, like the
//     `assets:` list, and land in the .aix at assets/<name>,
//     where MIT's AttachCompAssets reads them from).
//  2. validateBuildInfoLibraries — every "libraries" entry must
//     name a file the .aix actually ships, or MIT's app build
//     fails later looking for it.
//  3. getBuildInfoClasses — the class names the @Uses*
//     annotations declare (activities, services, receivers,
//     providers), so the shrinker keeps them like it keeps the
//     manifest's components.

func (bc *BuildCommand) buildInfosPath() string {
	return filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json")
}

// readBuildInfos parses component_build_infos.json into the Go
// struct. A missing file returns nil, nil: callers that run
// before the processor (or in tests without a compile step) must
// not fail the build for that.
func (bc *BuildCommand) readBuildInfos() ([]utils.ComponentBuildInfo, error) {
	data, err := os.ReadFile(bc.buildInfosPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("unable to read %s: %v", bc.buildInfosPath(), err)
	}
	var infos []utils.ComponentBuildInfo
	if err := json.Unmarshal(data, &infos); err != nil {
		return nil, fmt.Errorf("unable to parse %s: %v", bc.buildInfosPath(), err)
	}
	return infos, nil
}

// copyAnnotationAssets stages every asset the build infos name
// that the `assets:` / `app_assets:` config did not already
// stage. The annotation path and the config path name the same
// files (both live under the project's assets/ directory), so a
// name in both is staged once, by copyAssets/copyAppAssets, and
// skipped here. A listed file that is missing, nested (MIT's
// AttachCompAssets copies flat with Guava Files.copy, which
// creates no parent directories) or escaping the project fails
// the build loudly here — MIT would only fail later, at app
// build time, without naming the file.
func (bc *BuildCommand) copyAnnotationAssets(cfg *config.Config) error {
	infos, err := bc.readBuildInfos()
	if err != nil {
		return err
	}
	if len(infos) == 0 {
		return nil
	}
	// staged maps the case-folded staged name to the name as listed.
	// An annotation name that differs only by case from a name
	// already staged by copyAssets/copyAppAssets is a loud failure,
	// not a skip: the staged file's spelling is what lands in the
	// .aix, so skipping would leave component_build_infos.json
	// listing a spelling MIT's build server cannot find — the same
	// failure mode as two annotation names differing only by case
	// (see `seen` below).
	staged := make(map[string]string, len(cfg.Assets)+len(cfg.AppAssets))
	for _, a := range cfg.Assets {
		staged[strings.ToLower(a)] = a
	}
	for _, a := range cfg.AppAssets {
		staged[strings.ToLower(filepath.Base(a))] = filepath.Base(a)
	}
	assetsDir := filepath.Join(bc.fs.Cwd, "assets")
	assetsDestDir := filepath.Join(bc.fs.BuildRawDir(), "assets")
	// seen maps the case-folded annotation name to the name as
	// listed: on Windows/macOS (case-insensitive filesystems) two
	// names differing only by case stage to the same destination,
	// so the second copy silently overwrites the first while the
	// zip sees one entry and the metadata lists both — the same bug
	// class already fixed with case-fold dedup for `assets:`,
	// `app_assets:` and `res/`.
	seen := make(map[string]string)
	for _, info := range infos {
		for _, name := range info.Assets {
			if name == "" {
				continue
			}
			folded := strings.ToLower(name)
			if prev, ok := staged[folded]; ok {
				if prev == name {
					continue
				}
				return fmt.Errorf("@UsesAssets names %q, but %q is already staged as an asset — they differ only by case, so on Windows/macOS (case-insensitive filesystems) they stage to the same file while component_build_infos.json lists both names, and MIT's build server then fails the app build for the missing spelling; give them different file names", name, prev)
			}
			if prev, ok := seen[folded]; ok {
				if prev == name {
					continue
				}
				return fmt.Errorf("@UsesAssets names both %q and %q — they differ only by case, so on Windows/macOS (case-insensitive filesystems) the second copy silently overwrites the first while component_build_infos.json lists both names, and MIT's build server then fails the app build for the missing spelling; give them different file names", prev, name)
			}
			seen[folded] = name
			rel := filepath.FromSlash(name)
			if filepath.IsAbs(rel) || rel != filepath.Clean(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
				return fmt.Errorf("@UsesAssets names %q, which must be a plain file name relative to the project's assets/ directory, not an absolute or escaping path", name)
			}
			if strings.Contains(rel, string(filepath.Separator)) {
				return fmt.Errorf("@UsesAssets names %q, which is a nested path under assets/ — MIT's build server cannot create parent directories for extension assets, so only top-level files under assets/ are allowed", name)
			}
			src := filepath.Join(assetsDir, rel)
			fi, err := os.Stat(src)
			if err != nil || fi.IsDir() {
				return fmt.Errorf("@UsesAssets names %q, but there is no such file under the project's assets/ directory — add the file or drop the name", name)
			}
			// FP2-15: a symlink inside assets/ pointing outside
			// the project used to be followed silently by
			// copyFile, embedding the outside file in the .aix.
			// Every sibling validator resolves the target and
			// verifies it stays inside the project (see
			// ValidateAssets) — do the same here.
			if _, err := resolveInsideProject(bc.fs.Cwd, src); err != nil {
				if errors.Is(err, errEscapesProject) {
					return fmt.Errorf("@UsesAssets names %q, but it is a symlink escaping the project directory — only files inside the project may ship in the .aix", name)
				}
				return fmt.Errorf("@UsesAssets names %q, but it cannot be resolved: %v", name, err)
			}
			if err := os.MkdirAll(assetsDestDir, 0755); err != nil {
				return err
			}
			if err := copyFile(src, filepath.Join(assetsDestDir, rel)); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateBuildInfoLibraries checks every "libraries" entry in
// component_build_infos.json against what the .aix actually
// ships, after updateBuildInfosLibraries has merged the shipped
// names in. MIT's build server reads `.aar` entries from the
// extension's aars/ directory (AttachAarLibs) and `.jar` entries
// from its files/ directory (GenerateClasses); a name with no
// file behind it fails the app build there, so a name that is
// not staged fails the aixfy build here, naming the entry and
// the fix (a dependency for an AAR, `shared_deps:` for a plain
// jar shipped whole). An entry that is not a .aar/.jar file name
// at all fails the same way: MIT's libraries are file names.
// validateBuildInfoFeatures fails the build on a <uses-feature>
// that can never link (D-R6): android:name together with
// android:glEsVersion, which aapt2 rejects at link time
// ("cannot define both android:name and android:glEsVersion").
// The processor emits the fragment verbatim from
// @UsesFeatures/@FeatureElement — MIT's processor does the
// same, so MIT's build server would fail the same way — but
// without this check the .aix sails through build and check
// and dies only at `aixfy apk` link time, naming a manifest
// line instead of the annotation. Failing here names the
// component and the fix. A glEsVersion-only fragment (no name)
// is the valid OpenGL ES requirement form and passes.
func (bc *BuildCommand) validateBuildInfoFeatures() error {
	infos, err := bc.readBuildInfos()
	if err != nil {
		return err
	}
	for _, info := range infos {
		for _, f := range info.Features {
			if apkFeatureInvalid(f) {
				return fmt.Errorf("component %s declares %s — a <uses-feature> cannot carry both android:name and android:glEsVersion (aapt2 rejects it at link time), so no APK can ever be built from this extension: drop glEsVersion (or drop name) in the @FeatureElement annotation", info.Type, strings.TrimSpace(f))
			}
		}
	}
	return nil
}

func (bc *BuildCommand) validateBuildInfoLibraries() error {
	infos, err := bc.readBuildInfos()
	if err != nil {
		return err
	}
	for _, info := range infos {
		for _, lib := range info.Libraries {
			// FIMP-4: a library name is a plain file name in the
			// extension's aars/ or files/ directory — a separator
			// lets a crafted @UsesLibraries entry (e.g. "../x.jar")
			// stat a file OUTSIDE those dirs and pass the gate
			// while the .aix ships no such library, deferring the
			// failure to MIT's app build. Reject it here, naming
			// the entry. (A bare ".." has no .aar/.jar suffix and
			// is already rejected by the switch below.)
			if strings.ContainsAny(lib, `/\`) {
				return fmt.Errorf("component %s lists library %q in @UsesLibraries, but it is not a plain file name — library names must not contain path separators (MIT's build server reads them from the extension's aars/ or files/ directory)", info.Type, lib)
			}
			var dir string
			// E8R4-02: the suffix check is case-insensitive —
			// HasExtFold accepts Foo.JAR/Foo.AAR as a jar/AAR at
			// listing, sync and merge time, and local deps get
			// their Packaging lowercased, so a local Foo.AAR
			// flows through the merge loop as an AAR and stages
			// with its original case preserved. Rejecting it
			// here for the case blamed the file name instead of
			// the real problem (a missing staged file, reported
			// below). The staged name keeps its original
			// spelling in messages and in the stat, so the
			// check still finds the file on disk.
			lower := strings.ToLower(lib)
			switch {
			case strings.HasSuffix(lower, ".aar"):
				dir = filepath.Join(bc.fs.BuildRawDir(), "aars")
			case strings.HasSuffix(lower, ".jar"):
				dir = filepath.Join(bc.fs.BuildRawDir(), "files")
			default:
				return fmt.Errorf("component %s lists library %q in @UsesLibraries, but it is not a .aar or .jar file name — MIT's build server only reads library files from the extension", info.Type, lib)
			}
			if _, err := os.Stat(filepath.Join(dir, lib)); err != nil {
				kind := "a dependency"
				if strings.HasSuffix(lower, ".jar") {
					kind = "`shared_deps:` (to ship the jar whole)"
				}
				return fmt.Errorf("component %s lists library %q in @UsesLibraries, but no such file is staged in the .aix — add it as %s, or drop the name", info.Type, lib, kind)
			}
		}
	}
	return nil
}

var buildInfoAndroidName = regexp.MustCompile(`android:name\s*=\s*"([^"]*)"`)

// getBuildInfoClasses returns the class names declared by the
// @Uses* annotations in component_build_infos.json (activities,
// services, broadcast receivers, content providers), resolved
// against the component's own package for relative names — the
// same resolution getManifestClasses applies to the manifest's
// names. The shrinker keeps these classes (see
// gatherProguardRules): the app manifest names them, and R8 /
// ProGuard cannot rewrite those references. A missing or
// unparsable build-info file yields nothing: the manifest path
// still covers the manifest-declared components, and callers
// before the compile step have no build infos at all.
// `<uses-library>` and `<profileable>` strings ride in the
// "activities" key but name libraries, not classes, so they are
// skipped.
func (bc *BuildCommand) getBuildInfoClasses() []string {
	infos, err := bc.readBuildInfos()
	if err != nil || len(infos) == 0 {
		return nil
	}
	var classes []string
	seen := make(map[string]bool)
	add := func(pkg, name string) {
		if name == "" {
			return
		}
		if strings.HasPrefix(name, ".") {
			name = pkg + name
		} else if !strings.Contains(name, ".") {
			if pkg == "" {
				return
			}
			name = pkg + "." + name
		}
		if !seen[name] {
			seen[name] = true
			classes = append(classes, name)
		}
	}
	for _, info := range infos {
		pkg := info.Type
		if i := strings.LastIndex(pkg, "."); i >= 0 {
			pkg = pkg[:i]
		} else {
			pkg = ""
		}
		lists := [][]string{info.Activities, info.Services, info.BroadcastReceivers, info.ContentProviders}
		for _, list := range lists {
			for _, s := range list {
				extractBuildInfoClass(s, pkg, add)
			}
		}
		// The legacy singular "broadcastReceiver" key is one
		// "ClassName,action1,action2" string per entry: the class
		// name is the part before the first comma.
		for _, s := range info.BroadcastReceiver {
			name := s
			if i := strings.Index(s, ","); i >= 0 {
				name = s[:i]
			}
			add(pkg, strings.TrimSpace(name))
		}
		// The conditional entries name classes too — a service
		// or receiver that only a block needs must still exist
		// in the jar when that block is used, so the shrinker
		// keeps them the same way it keeps the unconditional
		// ones. (Permissions and permissionConstraints name
		// permissions, not classes, and are skipped.)
		for key, blockMap := range info.Conditionals {
			// Queries name packages and intents, never classes.
			switch key {
			case "broadcastReceivers", "services", "contentProviders":
			default:
				continue
			}
			for _, raw := range blockMap {
				var strs []string
				if err := json.Unmarshal(raw, &strs); err != nil {
					continue
				}
				for _, s := range strs {
					extractBuildInfoClass(s, pkg, add)
				}
			}
		}
	}
	return classes
}

// extractBuildInfoClass pulls the android:name class out of one
// manifest-element string (an activity, service, receiver,
// provider, or a <package>/<intent>/<provider> query string) and
// hands it to add. `<uses-library>` and `<profileable>` strings
// ride in the "activities" key but name libraries, not classes,
// so they are skipped; a `<package>` query string names a
// package, not a class, and has no android:name of a class.
func extractBuildInfoClass(s, pkg string, add func(pkg, name string)) {
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "<uses-library") || strings.HasPrefix(trimmed, "<profileable") || strings.HasPrefix(trimmed, "<package") {
		return
	}
	m := buildInfoAndroidName.FindStringSubmatch(s)
	if m != nil {
		add(pkg, m[1])
	}
}
