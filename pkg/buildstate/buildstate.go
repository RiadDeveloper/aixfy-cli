// Package buildstate records the inputs of the last successful build and
// hashes the current inputs, so the next build can tell whether anything
// changed. It lives in its own package because it needs pkg/config and
// pkg/services, which (transitively) import pkg/utils — putting it in
// pkg/utils would be an import cycle.
package buildstate

import (
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// LastBuild records the inputs of the last successful build. It lives in
// .AIXFY/build/last-build.json and powers two round-6 features:
//
//   - the incremental build: when the fingerprint of the current inputs
//     matches the stored one, the previous .aix is still valid and the
//     build can be skipped entirely (builds are reproducible, so the
//     output would be byte-identical);
//   - the version-bump analyzer rule: when the version is unchanged but
//     the fingerprint moved, code changed without a version bump.
type LastBuild struct {
	Version     string `json:"version"`
	Fingerprint string `json:"fingerprint"`
	AixFile     string `json:"aixFile"`
}

func lastBuildPath(fs *services.FileService) string {
	return filepath.Join(fs.BuildDir(), "last-build.json")
}

// ReadLastBuild returns the stored state of the last successful build, or
// nil when no build has been recorded yet (fresh project, or after clean).
func ReadLastBuild(fs *services.FileService) (*LastBuild, error) {
	data, err := os.ReadFile(lastBuildPath(fs))
	if err != nil {
		return nil, err
	}
	var st LastBuild
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// WriteLastBuild stores the state of a successful build. Best-effort: a
// failure here must never fail the build itself.
func WriteLastBuild(fs *services.FileService, st LastBuild) error {
	if err := os.MkdirAll(fs.BuildDir(), 0755); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return os.WriteFile(lastBuildPath(fs), data, 0644)
}

// FingerprintOptions are the build flags that change the output. They are
// part of the fingerprint so e.g. `aixfy build` followed by
// `aixfy build --optimize` is not wrongly skipped.
type FingerprintOptions struct {
	Debug        bool
	Proguard     bool
	R8           bool
	ZipOptimize  bool
	R8Dex        bool
	Blocks       bool
	KeepManifest bool
	Kt           bool
	VersionedAix bool
	MinSdk       int
}

// ComputeFingerprint hashes everything that determines the .aix content:
//
//   - aixfy.yml (config: version, dependencies, flags, relocate, ...)
//   - src/** (extension sources), assets/**, deps/** (local dependencies)
//   - .AIXFY/last_sync.json (which remote versions were resolved —
//     covers version ranges resolving to a new release without any
//     aixfy.yml change)
//   - the build flags (see FingerprintOptions) and the config knobs
//     that change the output
//   - the aixfy binary itself (a tool update invalidates the cache)
//
// The result is a hex SHA-256 string. Missing optional inputs (no assets
// dir, no local deps, no sync file yet) are skipped, not errors.
func ComputeFingerprint(fs *services.FileService, cfg *config.Config, opts FingerprintOptions) (string, error) {
	h := sha256.New()
	write := func(label string, data []byte) {
		fmt.Fprintf(h, "%s:%x\n", label, sha256.Sum256(data))
	}

	// Config file.
	cfgBytes, err := os.ReadFile(fs.ConfigFile())
	if err != nil {
		return "", err
	}
	write("aixfy.yml", cfgBytes)

	// Source tree, assets, local dependencies: relative path + content hash.
	for _, dir := range []string{fs.SrcDir(), filepath.Join(fs.Cwd, "assets"), fs.LocalDepsDir()} {
		if err := hashDir(h, dir); err != nil {
			return "", err
		}
	}

	// Resolved remote versions (last sync).
	if syncBytes, err := os.ReadFile(filepath.Join(fs.DotAIXFYDir(), "last_sync.json")); err == nil {
		write("last_sync.json", syncBytes)
	}

	// Build flags and config knobs that change the output.
	fmt.Fprintf(h, "flags: debug=%v proguard=%v r8=%v zipOptimize=%v r8Dex=%v blocks=%v keepManifest=%v kt=%v versionedAix=%v minSdk=%d\n",
		opts.Debug, opts.Proguard, opts.R8, opts.ZipOptimize, opts.R8Dex,
		opts.Blocks, opts.KeepManifest, opts.Kt, opts.VersionedAix, opts.MinSdk)
	if cfg != nil {
		fmt.Fprintf(h, "cfg: desugar=%v desugarSources=%v desugarDeps=%v desugarDex=%v relocate=%v javaHome=%q resolver=%q autoVersion=%v\n",
			cfg.Desugar, cfg.DesugarSources, cfg.DesugarDeps, cfg.DesugarDex,
			cfg.Relocate, cfg.JavaHome, cfg.Resolver, cfg.AutoVersion)
	}

	// The tool itself: a new aixfy binary means a new build pipeline.
	if exe, err := os.Executable(); err == nil {
		if f, err := os.Open(exe); err == nil {
			eh := sha256.New()
			if _, err := io.Copy(eh, f); err == nil {
				fmt.Fprintf(h, "aixfy:%x\n", eh.Sum(nil))
			}
			f.Close()
		}
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashDir feeds every regular file under dir (sorted, relative paths)
// into h. A missing directory is not an error.
func hashDir(h io.Writer, dir string) error {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are skipped, not fatal
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, path := range files {
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			rel = path
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		fmt.Fprintf(h, "file:%s:%x\n", filepath.ToSlash(rel), sha256.Sum256(data))
	}
	return nil
}

// NormalizeVersion returns the version a build actually stamps: aixfy.yml
// `version:` or "1.0" when unset (see assemble()).
func NormalizeVersion(version string) string {
	v := strings.TrimSpace(version)
	if v == "" {
		return "1.0"
	}
	return v
}
