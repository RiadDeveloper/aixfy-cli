package services

// Dynamic compile_sdk: which android.jar the build compiles against.
//
// The default (no `compile_sdk:` key) is the bundled android.jar,
// exactly as before — whatever platform/android-*/android.jar the
// install ships. A `compile_sdk:` level is resolved in this order:
//
//  1. A bundled jar for that exact level:
//     platform/android-<level>/android.jar (or the legacy
//     libs/android-<level>.jar / runtime/android-<level>.jar).
//  2. The per-user dependency store: a jar downloaded earlier for the
//     level is reused without any network.
//  3. Download through the existing Maven resolver
//     (resolver.NewArtifactResolver, same repositories and checksum
//     verification as every other dependency) — no parallel
//     downloader. The coordinate is com.google.android:android, whose
//     published versions are Android releases, not API levels, so the
//     level maps to a version (androidJarArtifactVersions below).
//
// Google only ever published that artifact for old Android releases
// (up to 4.1.1.4, API 16): there is no android.jar for API 17+ on
// Maven Central or the Google Maven repo. A level with no bundled jar
// and no published artifact fails the build loudly, listing the
// levels that ARE available, instead of compiling against the wrong
// API or dying later in javac. To use such a level, copy that
// platform's android.jar from an Android SDK into
// platform/android-<level>/android.jar.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/utils"
)

// androidJarArtifactVersions maps an API level to the
// com.google.android:android version published for that Android
// release on Maven Central. The version is the release number, not
// the API level: 1.5 is API 3, 1.6 is API 4, 2.1 is API 7, 2.2 is
// API 8, 2.3.1 is API 9, 2.3.3 is API 10, 4.0.1 is API 14 and
// 4.1.1 is API 16. No version exists for API 15 or for API 17+ —
// the artifact was abandoned after 4.1.1.4.
var androidJarArtifactVersions = map[int]string{
	3:  "1.5_r4",
	4:  "1.6_r1",
	7:  "2.1.2",
	8:  "2.2.1",
	9:  "2.3.1",
	10: "2.3.3",
	14: "4.0.1.2",
	16: "4.1.1.4",
}

// androidJarCoordinate is the Maven coordinate of the android.jar
// stub for an API level, or "" when no artifact was ever published
// for that level.
func androidJarCoordinate(level int) string {
	version, ok := androidJarArtifactVersions[level]
	if !ok {
		return ""
	}
	return "com.google.android:android:" + version
}

// bundledAndroidJarPath returns the bundled android.jar for an exact
// API level, or an error when the install ships no jar for it.
func (ls *LibService) bundledAndroidJarPath(level int) (string, error) {
	if path, err := ls.fs.ResolveFilePath("platform", fmt.Sprintf("android-%d", level), "android.jar"); err == nil {
		return path, nil
	}
	if path, err := ls.fs.ResolveFilePath("libs", fmt.Sprintf("android-%d.jar", level)); err == nil {
		return path, nil
	}
	if path, err := ls.fs.ResolveFilePath("runtime", fmt.Sprintf("android-%d.jar", level)); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("no bundled android.jar for API %d", level)
}

// BundledAndroidLevels lists the API levels the install ships a
// bundled android.jar for (platform/android-<level>/android.jar,
// plus the legacy libs/ and runtime/ jars), ascending.
func (ls *LibService) BundledAndroidLevels() []int {
	seen := make(map[int]bool)
	if dir, err := ls.fs.ResolveFilePath("platform"); err == nil {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "android-") {
					continue
				}
				if n, err := strconv.Atoi(strings.TrimPrefix(entry.Name(), "android-")); err == nil {
					if _, err := os.Stat(filepath.Join(dir, entry.Name(), "android.jar")); err == nil {
						seen[n] = true
					}
				}
			}
		}
	}
	for _, parent := range []string{"libs", "runtime"} {
		if dir, err := ls.fs.ResolveFilePath(parent); err == nil {
			if entries, err := os.ReadDir(dir); err == nil {
				for _, entry := range entries {
					if entry.IsDir() || !strings.HasPrefix(entry.Name(), "android-") || !strings.HasSuffix(entry.Name(), ".jar") {
						continue
					}
					if n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(entry.Name(), "android-"), ".jar")); err == nil {
						seen[n] = true
					}
				}
			}
		}
	}
	var levels []int
	for n := range seen {
		levels = append(levels, n)
	}
	sort.Ints(levels)
	return levels
}

// formatLevels renders API levels as "3, 4, 7" (or "none" when empty)
// for error messages.
func formatLevels(levels []int) string {
	if len(levels) == 0 {
		return "none"
	}
	parts := make([]string, len(levels))
	for i, n := range levels {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ", ")
}

// availableCompileSDKLevels describes, for an error message, which
// levels can actually be used right now: bundled jars and levels
// downloadable from Maven Central.
func (ls *LibService) availableCompileSDKLevels() string {
	var downloadable []int
	for level := range androidJarArtifactVersions {
		downloadable = append(downloadable, level)
	}
	sort.Ints(downloadable)
	return fmt.Sprintf("bundled: %s; downloadable from Maven Central (com.google.android:android): %s",
		formatLevels(ls.BundledAndroidLevels()), formatLevels(downloadable))
}

// unavailableCompileSDKError is the loud failure for a level that has
// no bundled jar and no published artifact: it names the level and
// lists every level that IS available, plus the escape hatch.
func (ls *LibService) unavailableCompileSDKError(level int) error {
	return fmt.Errorf("compile_sdk %d is not available: no android.jar for API %d is bundled with this install, and com.google.android:android publishes no artifact for API %d on Maven Central or the Google Maven repo (only old API levels were ever published). Available compile_sdk levels — %s. To use API %d, copy that platform's android.jar from an Android SDK into platform/android-%d/android.jar",
		level, level, level, ls.availableCompileSDKLevels(), level, level)
}

// AndroidJarPathFor returns the android.jar for an API level: the
// bundled jar for that level when the install ships one, otherwise a
// jar downloaded through the existing Maven resolver (same
// repositories, same checksum verification, cached in the per-user
// dependency store) when com.google.android:android publishes one
// for the level. Level 0 means "not set" and returns the bundled
// default, exactly as AndroidJarPath does. A level that cannot be
// obtained fails loudly with the available levels listed.
func (ls *LibService) AndroidJarPathFor(level int, userRepos []string) (string, error) {
	if level <= 0 {
		return ls.AndroidJarPath()
	}
	// D-P2-6: the bundled jar is checked FIRST. The level-35
	// refusal below is about the install no longer SHIPPING a 35
	// jar — but a user who copied a platform/android-35/android.jar
	// in (the documented escape hatch) has a bundled jar for the
	// request, and it must be used. The refusal fires only when no
	// bundled jar can satisfy the request.
	if path, err := ls.bundledAndroidJarPath(level); err == nil {
		return path, nil
	}
	// Android 35 was removed from the install (2026-11-23): API 36
	// is the cumulative superset of 35's APIs and the only bundled
	// level, so an explicit compile_sdk: 35 must fail with the fix
	// named — not with the generic "not available" error, which
	// would send the author hunting for a jar that no longer ships.
	if level == 35 {
		return "", fmt.Errorf("compile_sdk 35 is no longer supported: Android 35 was removed from this install — API 36 is the cumulative superset of API 35 and the only bundled level. Set compile_sdk: 36 in aixfy.yml (or remove the compile_sdk line to use the bundled default, 36)")
	}
	coord := androidJarCoordinate(level)
	if coord == "" {
		return "", ls.unavailableCompileSDKError(level)
	}
	r := resolver.NewArtifactResolver(userRepos)
	r.OnWarn = func(msg string) { ls.lgr.Warn(msg) }
	defer r.CloseHttpConn()
	path, err := r.DownloadArtifact(resolver.Artifact{Coordinate: coord, Packaging: "jar"})
	if err != nil {
		return "", fmt.Errorf("compile_sdk %d: could not download android.jar (%s) from the configured Maven repositories: %v\nAvailable compile_sdk levels — %s",
			level, coord, err, ls.availableCompileSDKLevels())
	}
	return path, nil
}

// AndroidJarForConfig returns the android.jar for a project's config:
// the bundled default when compile_sdk is unset, otherwise the jar
// for the configured level. A nil config means the bundled default.
func (ls *LibService) AndroidJarForConfig(cfg *config.Config) (string, error) {
	if cfg == nil || cfg.CompileSDK == 0 {
		return ls.AndroidJarPath()
	}
	return ls.AndroidJarPathFor(int(cfg.CompileSDK), cfg.Repositories)
}

// androidJarLevel reads the API level back out of an android.jar path
// (".../android-36/android.jar" or ".../android-36.jar"), for the
// build log when the level was not set explicitly.
func androidJarLevel(jarPath string) (int, bool) {
	if dir := filepath.Base(filepath.Dir(jarPath)); strings.HasPrefix(dir, "android-") {
		if n, err := strconv.Atoi(strings.TrimPrefix(dir, "android-")); err == nil {
			return n, true
		}
	}
	if base := filepath.Base(jarPath); strings.HasPrefix(base, "android-") && strings.HasSuffix(base, ".jar") {
		if n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(base, "android-"), ".jar")); err == nil {
			return n, true
		}
	}
	return 0, false
}

// ResolveCompileSDK resolves a project's compile_sdk to the effective
// API level and the android.jar to compile against, downloading the
// jar when needed. The returned level is the configured level, or —
// when compile_sdk is unset — the level of the bundled jar actually
// used (the android-<N> folder it came from), falling back to the
// platform constant when the jar path carries no level.
func (ls *LibService) ResolveCompileSDK(cfg *config.Config) (int, string, error) {
	jar, err := ls.AndroidJarForConfig(cfg)
	if err != nil {
		return 0, "", err
	}
	if cfg != nil && cfg.CompileSDK != 0 {
		return int(cfg.CompileSDK), jar, nil
	}
	if level, ok := androidJarLevel(jar); ok {
		return level, jar, nil
	}
	// The jar path carries no level (e.g. a user-supplied jar): fall
	// back to the highest bundled level, then the platform constant.
	if levels := ls.BundledAndroidLevels(); len(levels) > 0 {
		return levels[len(levels)-1], jar, nil
	}
	if n, err := strconv.Atoi(utils.AndroidPlatformSdkVersion); err == nil {
		return n, jar, nil
	}
	return 0, jar, nil
}
