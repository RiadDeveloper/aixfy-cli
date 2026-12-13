package commands

import (
	"fmt"
	"os"
	"path/filepath"

	"aixfy/pkg/config"
	"aixfy/pkg/manifest"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// mergeProjectManifests merges the extension's own src/AndroidManifest.xml
// with the manifests of its AAR dependencies and writes the result to
// the build files directory (<project>/.AIXFY/build/files/
// AndroidManifest.xml) — the file the build's getManifestClasses reads
// for ProGuard/R8 keep rules.
//
// It is shared by `aixfy build` (which merges on every build) and
// `aixfy sync --manifest` (which merges early, at sync time, so the
// merged manifest is already there for inspection or for a build that
// skips straight to compiling). The output is identical either way:
// the build re-merges unconditionally, so a sync-time merge is never
// stale — it is just early.
//
// log carries informational lines, warn carries the missing-manifest
// warning; either may be nil.
func mergeProjectManifests(fs *services.FileService, lib *services.LibService, cfg *config.Config, log func(string), warn func(string)) error {
	return mergeProjectManifestsResolved(fs, cfg, func() ([]resolver.Artifact, error) {
		return lib.ExtensionDependencies(cfg, false, false, true)
	}, log, warn)
}

// mergeProjectManifestsResolved is mergeProjectManifests with
// the dependency resolution supplied by the caller: the build
// passes its extDepsMemo resolver so the closure resolves once
// per build. The resolver runs only after the main-manifest
// check, preserving the original error order.
func mergeProjectManifestsResolved(fs *services.FileService, cfg *config.Config, resolveDeps func() ([]resolver.Artifact, error), log func(string), warn func(string)) error {
	mainManifest := filepath.Join(fs.SrcDir(), "AndroidManifest.xml")
	outputManifest := filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml")

	// The extension's own manifest is required for every build, with
	// or without dependency manifests to merge — check it first, so
	// a missing one fails here with its own error instead of far
	// from the cause (or, with no dependencies, only as a bare
	// "file missing" hint with no error line). Name the file and
	// say what to do: `aixfy create` generates one, or copy one
	// into src/.
	if _, err := os.Stat(mainManifest); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("src/AndroidManifest.xml is missing at %s: every extension project needs one — run `aixfy create` to scaffold a new project, or copy an AndroidManifest.xml into src/: %w", mainManifest, err)
		}
		return fmt.Errorf("cannot check src/AndroidManifest.xml at %s: %w", mainManifest, err)
	}

	deps, err := resolveDeps()
	if err != nil {
		return err
	}

	var manifests []string
	for _, art := range deps {
		if art.Scope == resolver.ScopeRuntime || art.Scope == resolver.ScopeCompile {
			if art.Packaging == "aar" {
				// The extraction layout depends on where the AAR
				// came from: remote AARs extract next to the
				// artifact file, local AARs (deps/) under
				// .AIXFY/build/extracted-aars/. The old code
				// used the sibling-directory layout for both,
				// so a local AAR's manifest was silently
				// skipped and its components lost their
				// shrinker keep rules (C2). extractedAarDirFor
				// is the one layout lookup; use it here.
				if dir := extractedAarDirFor(fs, art); dir != "" {
					manifests = append(manifests, filepath.Join(dir, "AndroidManifest.xml"))
				} else if warn != nil {
					warn(fmt.Sprintf("No manifest found for AAR dependency %s (%s) — its activities, services, receivers and providers will get no ProGuard/R8 keep rules; run `aixfy sync` to re-extract it", art.Coordinate, art.ArtifactFile))
				}
			}
		}
	}

	if len(manifests) == 0 {
		if log != nil {
			log("No manifests found in dependencies; copying the extension's own manifest so its components still get keep rules")
		}
		// The merged manifest is the only thing getManifestClasses
		// reads: deleting it here used to leave the extension's own
		// activities/services/receivers/providers with no ProGuard/R8
		// keep rule, while the processor still listed them in the
		// build infos (it falls back to src/AndroidManifest.xml).
		// Copy the main manifest through unchanged instead.
		mainData, err := os.ReadFile(mainManifest)
		if err != nil {
			return fmt.Errorf("cannot read src/AndroidManifest.xml at %s: %w", mainManifest, err)
		}
		if err := os.MkdirAll(fs.BuildFilesDir(), 0755); err != nil {
			return fmt.Errorf("failed to create build files dir: %w", err)
		}
		if err := os.WriteFile(outputManifest, mainData, 0644); err != nil {
			return fmt.Errorf("failed to copy src/AndroidManifest.xml to %s: %w", outputManifest, err)
		}
		return nil
	}

	// Always merge for now (clean compiles update check)
	if log != nil {
		log("Merging Android manifests...")
	}

	return manifest.Merge(mainManifest, manifests, outputManifest)
}
