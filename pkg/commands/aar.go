package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/resolver"
)

// AARs with resources need different handling from plain JARs.
//
// An AAR's classes can join AndroidRuntime.jar, but its resources
// (res/, assets/, jni/, libs/) cannot — they are not classes, and
// dropping them breaks the library at runtime (its R references point
// at resources that are not there). Rush ships such AARs whole, and so
// does Aixfy: an AAR that carries anything beyond classes.jar and its
// manifest ships as <package>/aars/<file>.aar inside the .aix, and
// App Inventor compiles its resources at app build time (see
// AttachAarLibs in appinventor-sources). Its classes stay out of
// AndroidRuntime.jar, or the app build would see them twice.
//
// The .aix tells App Inventor about the shipped AARs through the
// "libraries" field of component_build_infos.json (see
// ExternalComponentGenerator in appinventor-sources): every component
// entry lists the shipped AAR file names, and the build server attaches
// each one once per app (deduped by package name).
//
// AARs without resources keep the old behavior: their classes merge
// into AndroidRuntime.jar, and relocation applies to them. Shipped
// AARs keep their original package names (they are the "shared" kind);
// relocating inside a shipped AAR is a follow-up.

// aarHasResources reports whether an extracted AAR carries anything
// beyond classes.jar and AndroidManifest.xml.
func aarHasResources(extractedDir string) bool {
	for _, sub := range []string{"res", "assets", "jni", "libs"} {
		if dirHasEntries(filepath.Join(extractedDir, sub)) {
			return true
		}
	}
	if info, err := os.Stat(filepath.Join(extractedDir, "R.txt")); err == nil && info.Size() > 0 {
		return true
	}
	return false
}

func dirHasEntries(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

// extractedAarDir finds where an AAR was unpacked. Remote AARs are
// extracted next to the artifact file; local AARs (from deps/) under the
// build's extracted-aars directory. It returns "" when neither exists.
func (bc *BuildCommand) extractedAarDir(art resolver.Artifact) string {
	name := strings.TrimSuffix(filepath.Base(art.ArtifactFile), filepath.Ext(art.ArtifactFile))
	remote := filepath.Join(filepath.Dir(art.ArtifactFile), name)
	if _, err := os.Stat(filepath.Join(remote, "AndroidManifest.xml")); err == nil {
		return remote
	}
	local := filepath.Join(bc.fs.BuildAarsDir(), name)
	if _, err := os.Stat(filepath.Join(local, "AndroidManifest.xml")); err == nil {
		return local
	}
	return ""
}

// stageShippedAars copies the resource-bearing AARs into the raw build
// directory, so the .aix packager writes them as
// <package>/aars/<file>.aar — exactly where App Inventor looks for
// them. Any aars/ left over from a previous build are cleared first.
func (bc *BuildCommand) stageShippedAars() error {
	aarsDir := filepath.Join(bc.fs.BuildRawDir(), "aars")
	if err := os.RemoveAll(aarsDir); err != nil {
		return err
	}
	if len(bc.shippedAars) == 0 {
		return nil
	}
	if err := os.MkdirAll(aarsDir, 0755); err != nil {
		return err
	}
	for _, aar := range bc.shippedAars {
		dest := filepath.Join(aarsDir, filepath.Base(aar))
		if err := copyFile(aar, dest); err != nil {
			return fmt.Errorf("failed to stage AAR %s: %w", aar, err)
		}
	}
	return nil
}

// updateBuildInfosLibraries adds the shipped AAR file names to the
// "libraries" field of every component in component_build_infos.json,
// so App Inventor attaches them at app build time.
//
// The key is written ALWAYS, even when nothing ships: App Inventor's
// ExternalComponentGenerator reads it with getJSONArray("libraries"),
// which throws when the key is missing — a real App Inventor
// extension's build infos always carry "libraries": [] at minimum
// (see aiplayapp's bundled CompanionExtras in appinventor-sources).
// Leaving the key out would break the app build for every extension
// that ships no AARs.
func (bc *BuildCommand) updateBuildInfosLibraries() error {
	path := filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read component_build_infos.json: %w", err)
	}
	var infos []map[string]interface{}
	if err := json.Unmarshal(data, &infos); err != nil {
		return fmt.Errorf("failed to parse component_build_infos.json: %w", err)
	}
	names := make([]interface{}, 0, len(bc.shippedAars))
	for _, aar := range bc.shippedAars {
		names = append(names, filepath.Base(aar))
	}
	// Sorted, so the file is identical across builds even if the
	// staging order ever changes.
	sort.Slice(names, func(i, j int) bool { return names[i].(string) < names[j].(string) })
	for _, info := range infos {
		info["libraries"] = names
	}
	out, err := json.MarshalIndent(infos, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0644)
}
