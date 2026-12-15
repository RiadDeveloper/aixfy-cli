package commands

// Realistic daemon warmup (2026-12-13, item F): the main warmup
// compile is deliberately trivial — it loads the compiler and
// lands the warm marker fast. But the first REAL compile after it
// still paid for everything the trivial source never touched:
// indexing the ~82 runtime jars + android.jar on the compile
// classpath and loading the component hierarchy
// (AndroidNonvisibleComponent, the MIT annotations, YailList).
// Measured sandbox, first compile after warmup vs steady:
// Kotlin 2.6-3.5s vs ~1.1s, Xtend 0.44-0.51s vs ~0.22s, javac
// pre-pass 0.50-0.63s vs ~0.27s + processor pass 0.68-0.79s vs
// ~0.40s. So after the marker lands, start() sends one extra
// best-effort compile of a component-shaped source against the
// full runtime classpath (WarmupExtraArgs in each tool plug):
// Kotlin first compile drops to 1.2-1.5s (steady level), Xtend
// to 0.27-0.30s, javac pre+processor to ~0.32+0.67s. The extra
// costs background start time (Kotlin +~2.0s, Xtend +~0.15s,
// javac +~1.05s sandbox) — free in the app-prewarm and detached
// post-build-warmer scenarios, and a build arriving mid-extra
// queues behind at most that one compile instead of going cold
// (see the marker comment in compiler_daemon.go warmup).
//
// The D8 and R8 daemons deliberately have no realistic extra:
// D8 dexing against the full --lib set cost +1.23s of start for
// a ~0.07s first-dex saving, and a second R8 warmup shrink
// showed no proven first-shrink win (3.56s vs 3.77s once, cache
// hits after) — both rejected with numbers in the round's
// PROGRESS.md. A second TRIVIAL warmup was also rejected:
// Kotlin first compile only 3.03s -> 2.50s for +0.4s of start,
// Xtend no win at all. It is the classpath + hierarchy, not
// repetition, that warms.
//
// The realistic compile writes only under the daemon's warmup
// dir, counts as one compile against the daemon's 50-compile cap
// (like the main warmup), and its failure never un-warms the
// daemon: the marker already landed, extras are best-effort.

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// warmupRuntimeClasspath returns given plus the bundled
// android.jar (highest platform/android-<level>) and every
// runtime/*.jar, sorted and deduped — the shape of a real
// build's compile classpath, minus project dependencies (the
// warmup source needs none). Best-effort: whatever does not
// resolve is simply absent, and the caller falls back to no
// extra warmup when AndroidRuntime.jar is not there (a bare
// checkout, a partial install) instead of failing the start.
func warmupRuntimeClasspath(c *compilerDaemonClient, given []string) []string {
	var out []string
	seen := make(map[string]bool, len(given))
	for _, p := range given {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		if _, err := os.Stat(p); err != nil {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if c == nil || c.fs == nil {
		return out
	}
	if plat, err := c.fs.ResolveFilePath("platform"); err == nil {
		entries, _ := os.ReadDir(plat)
		best, bestLevel := "", -1
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), "android-") {
				continue
			}
			level, err := strconv.Atoi(strings.TrimPrefix(e.Name(), "android-"))
			if err != nil || level <= bestLevel {
				continue
			}
			cand := filepath.Join(plat, e.Name(), "android.jar")
			if _, err := os.Stat(cand); err == nil {
				best, bestLevel = cand, level
			}
		}
		add(best)
	}
	// runtime/ in the new layout, libs/ in the old — the same
	// fallback ai2ProvidedParts uses for the real classpath.
	runtimeDir, err := c.fs.ResolveFilePath("runtime")
	if err != nil {
		runtimeDir, err = c.fs.ResolveFilePath("libs")
	}
	if err == nil {
		entries, _ := os.ReadDir(runtimeDir)
		var jars []string
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".jar") {
				continue
			}
			// android-<level>.jar in runtime/ is a legacy
			// android.jar copy, not a runtime library — the
			// real classpath excludes it too.
			if strings.HasPrefix(name, "android-") {
				continue
			}
			jars = append(jars, filepath.Join(runtimeDir, name))
		}
		sort.Strings(jars)
		for _, jar := range jars {
			add(jar)
		}
	}
	return out
}

// warmupHasRuntime reports whether cp carries AndroidRuntime.jar
// — the jar the realistic warmup source's component hierarchy
// lives in. Without it the realistic compile cannot succeed, so
// the extra warmup is skipped rather than sent to fail.
func warmupHasRuntime(cp []string) bool {
	for _, p := range cp {
		if filepath.Base(p) == "AndroidRuntime.jar" {
			return true
		}
	}
	return false
}
