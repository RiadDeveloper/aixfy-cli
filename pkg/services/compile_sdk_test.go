package services

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"aixfy/pkg/config"
)

// compileSDKFixture builds a LibService whose project dir ships a
// fake lib/ with a bundled android.jar for each listed level.
func compileSDKFixture(t *testing.T, levels ...int) *LibService {
	t.Helper()
	tmpDir := t.TempDir()
	// Hermetic: NewFileService falls back to ambient AIXFY_HOME when
	// neither the exe dir nor the cwd holds a tool tree, so a set
	// AIXFY_HOME would make this fixture resolve the REAL bundled
	// android.jar and the no-bundled-jar tests would pass/fail on
	// the machine's environment instead of the fixture. Point it
	// at the (tool-tree-less) fixture dir.
	t.Setenv("AIXFY_HOME", tmpDir)
	for _, level := range levels {
		dir := filepath.Join(tmpDir, "lib", "android", fmt.Sprintf("android-%d", level))
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "android.jar"), []byte("fake-android-jar"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	lgr := NewLogger()
	fs, err := NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	return &LibService{fs: fs, lgr: lgr}
}

// The bundled default is the HIGHEST bundled level, not the stale
// platform constant: an install shipping android-33 (legacy) and
// android-36 must compile against 36.
func TestAndroidJarPathPrefersHighestBundledLevel(t *testing.T) {
	ls := compileSDKFixture(t, 33, 36)
	path, err := ls.AndroidJarPath()
	if err != nil {
		t.Fatalf("AndroidJarPath() failed: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join("android-36", "android.jar")) {
		t.Errorf("AndroidJarPath() = %s, want the android-36 jar", path)
	}

	// With only 33 bundled, 33 is still the default.
	ls33 := compileSDKFixture(t, 33)
	path, err = ls33.AndroidJarPath()
	if err != nil {
		t.Fatalf("AndroidJarPath() failed: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join("android-33", "android.jar")) {
		t.Errorf("AndroidJarPath() = %s, want the android-33 jar", path)
	}
}

// With no bundled android.jar at all, the error must name the
// levels that ARE bundled (none) instead of the stale "tried SDK 33".
func TestAndroidJarPathNoBundledJarError(t *testing.T) {
	ls := compileSDKFixture(t)
	_, err := ls.AndroidJarPath()
	if err == nil {
		t.Fatal("AndroidJarPath() should have failed with no bundled jar")
	}
	msg := err.Error()
	if strings.Contains(msg, "tried SDK 33") {
		t.Errorf("error still names the stale SDK 33: %q", msg)
	}
	if !strings.Contains(msg, "bundled levels: none") {
		t.Errorf("error should list the bundled levels: %q", msg)
	}
}

// bundledDefaultLevel: highest bundled level, else the platform
// constant as a last resort.
func TestBundledDefaultLevel(t *testing.T) {
	if got := compileSDKFixture(t, 33, 36).bundledDefaultLevel(); got != 36 {
		t.Errorf("bundledDefaultLevel() = %d, want 36", got)
	}
	if got := compileSDKFixture(t, 33).bundledDefaultLevel(); got != 33 {
		t.Errorf("bundledDefaultLevel() = %d, want 33", got)
	}
	if got := compileSDKFixture(t).bundledDefaultLevel(); got != 36 {
		t.Errorf("bundledDefaultLevel() = %d, want 36 (constant fallback)", got)
	}
}

// Bundled levels win: an exact platform/android-<level>/android.jar
// is used, and 0 (unset) keeps the old bundled-default behaviour.
func TestAndroidJarPathForBundled(t *testing.T) {
	ls := compileSDKFixture(t, 34, 36)

	for _, level := range []int{34, 36} {
		path, err := ls.AndroidJarPathFor(level, nil)
		if err != nil {
			t.Fatalf("AndroidJarPathFor(%d) failed: %v", level, err)
		}
		want := filepath.Join("android", fmt.Sprintf("android-%d", level), "android.jar")
		if !strings.HasSuffix(path, want) {
			t.Errorf("AndroidJarPathFor(%d) = %s, want suffix %s", level, path, want)
		}
	}

	def, err := ls.AndroidJarPathFor(0, nil)
	if err != nil {
		t.Fatalf("AndroidJarPathFor(0) failed: %v", err)
	}
	bundled, err := ls.AndroidJarPath()
	if err != nil {
		t.Fatalf("AndroidJarPath() failed: %v", err)
	}
	if def != bundled {
		t.Errorf("AndroidJarPathFor(0) = %s, want the bundled default %s", def, bundled)
	}
}

// BundledAndroidLevels only lists levels that actually ship a jar.
func TestBundledAndroidLevels(t *testing.T) {
	ls := compileSDKFixture(t, 34, 36)
	// A folder with no android.jar inside, and a non-numeric name,
	// must not be listed.
	tmpDir := ls.fs.Cwd
	if err := os.MkdirAll(filepath.Join(tmpDir, "lib", "android", "android-37"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, "lib", "android", "android-x"), 0755); err != nil {
		t.Fatal(err)
	}
	levels := ls.BundledAndroidLevels()
	if len(levels) != 2 || levels[0] != 34 || levels[1] != 36 {
		t.Fatalf("BundledAndroidLevels() = %v, want [34 36]", levels)
	}
}

// A level with no bundled jar and no published artifact fails loudly,
// naming the level and the levels that ARE available — and it fails
// before any network is involved (no artifact version exists for it).
func TestAndroidJarPathForUnavailable(t *testing.T) {
	ls := compileSDKFixture(t, 36)
	for _, level := range []int{34, 99} {
		_, err := ls.AndroidJarPathFor(level, nil)
		if err == nil {
			t.Fatalf("AndroidJarPathFor(%d) should have failed", level)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, fmt.Sprintf("compile_sdk %d is not available", level)) {
			t.Errorf("AndroidJarPathFor(%d) error %q should name the level", level, msg)
		}
		if !strings.Contains(msg, "36") {
			t.Errorf("AndroidJarPathFor(%d) error %q should list the bundled level 36", level, msg)
		}
		if !strings.Contains(msg, "16") {
			t.Errorf("AndroidJarPathFor(%d) error %q should list the downloadable levels", level, msg)
		}
	}
}

// A downloadable level resolves through the existing resolver: the
// jar is fetched (with checksum verification) from the configured
// repositories and cached in the per-user dependency store, so a
// second build reuses it without any network. The fake repo is an
// httptest server — no real network is involved.
func TestAndroidJarPathForDownload(t *testing.T) {
	jarBytes := []byte("fake-android-16-jar")
	sum := sha256.Sum256(jarBytes)
	shaHex := hex.EncodeToString(sum[:])

	var jarHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/com/google/android/android/4.1.1.4/android-4.1.1.4.jar":
			jarHits.Add(1)
			w.Write(jarBytes)
		case "/com/google/android/android/4.1.1.4/android-4.1.1.4.jar.sha256":
			fmt.Fprint(w, shaHex)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	ls := compileSDKFixture(t, 35)

	path, err := ls.AndroidJarPathFor(16, []string{srv.URL})
	if err != nil {
		t.Fatalf("AndroidJarPathFor(16) failed: %v", err)
	}
	wantSuffix := filepath.Join("dependencies", "com", "google", "android", "android", "4.1.1.4", "android-4.1.1.4.jar")
	if !strings.HasSuffix(path, wantSuffix) {
		t.Fatalf("downloaded jar = %s, want suffix %s", path, wantSuffix)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(jarBytes) {
		t.Fatalf("downloaded jar holds %q, want %q", got, jarBytes)
	}
	if jarHits.Load() != 1 {
		t.Fatalf("expected exactly 1 jar download, got %d", jarHits.Load())
	}

	// Second call: the cached jar is reused with no further request,
	// even with the server gone.
	srv.Close()
	path2, err := ls.AndroidJarPathFor(16, []string{srv.URL})
	if err != nil {
		t.Fatalf("cached AndroidJarPathFor(16) failed: %v", err)
	}
	if path2 != path {
		t.Fatalf("cached jar = %s, want %s", path2, path)
	}
	if jarHits.Load() != 1 {
		t.Fatalf("cached call must not re-download, jar hits = %d", jarHits.Load())
	}
}

// ResolveCompileSDK: the configured level wins; unset means the level
// of the bundled jar actually used; an unobtainable level errors.
func TestResolveCompileSDK(t *testing.T) {
	ls := compileSDKFixture(t, 36)

	level, jar, err := ls.ResolveCompileSDK(nil)
	if err != nil {
		t.Fatalf("ResolveCompileSDK(nil) failed: %v", err)
	}
	if level != 36 {
		t.Errorf("ResolveCompileSDK(nil) level = %d, want 36", level)
	}
	if !strings.HasSuffix(jar, filepath.Join("android-36", "android.jar")) {
		t.Errorf("ResolveCompileSDK(nil) jar = %s", jar)
	}

	cfg := config.NewDefaultConfig()
	cfg.CompileSDK = 36
	level, jar, err = ls.ResolveCompileSDK(cfg)
	if err != nil {
		t.Fatalf("ResolveCompileSDK(36) failed: %v", err)
	}
	if level != 36 || !strings.HasSuffix(jar, filepath.Join("android-36", "android.jar")) {
		t.Errorf("ResolveCompileSDK(36) = (%d, %s)", level, jar)
	}

	cfg.CompileSDK = 34
	if _, _, err := ls.ResolveCompileSDK(cfg); err == nil {
		t.Errorf("ResolveCompileSDK(34) should have failed (no bundled jar, no artifact)")
	}
}

// D-P2-6: the level-35 refusal must not fire before the bundled
// check — a bundled android-35 jar (copied in by the user) is
// used, and the refusal fires only when no bundled jar can
// satisfy the request. The old order refused 35 outright, even
// with the jar present.
func TestAndroidJarPathFor35Bundled(t *testing.T) {
	ls := compileSDKFixture(t, 35, 36)
	path, err := ls.AndroidJarPathFor(35, nil)
	if err != nil {
		t.Fatalf("AndroidJarPathFor(35) with a bundled android-35 jar failed: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join("android-35", "android.jar")) {
		t.Errorf("AndroidJarPathFor(35) = %s, want the bundled android-35 jar", path)
	}

	// Without the bundled 35 jar the refusal still fires loudly
	// (the TestAndroidJarPathFor35Removed case).
	ls36 := compileSDKFixture(t, 36)
	if _, err := ls36.AndroidJarPathFor(35, nil); err == nil {
		t.Fatal("AndroidJarPathFor(35) with no bundled android-35 jar should have failed")
	}
}

// D-P2-7: highestPlatformJar picks the HIGHEST level numerically
// — levels 9, 16 and 21 must yield 21, not the lexicographically
// first "android-16" the old first-match loop returned. A folder
// with no android.jar inside, a non-numeric name and a stray file
// must not be picked.
func TestHighestPlatformJar(t *testing.T) {
	dir := t.TempDir()
	for _, level := range []int{9, 16, 21} {
		d := filepath.Join(dir, fmt.Sprintf("android-%d", level))
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "android.jar"), []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// android-36 dir with no jar inside, android-x non-numeric,
	// and a stray file named like a level dir.
	if err := os.MkdirAll(filepath.Join(dir, "android-36"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "android-x"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "android-99"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	path, ok := highestPlatformJar(dir)
	if !ok {
		t.Fatal("highestPlatformJar found nothing")
	}
	if !strings.HasSuffix(path, filepath.Join("android-21", "android.jar")) {
		t.Errorf("highestPlatformJar() = %s, want the android-21 jar", path)
	}
	if _, ok := highestPlatformJar(filepath.Join(dir, "android-36")); ok {
		t.Error("highestPlatformJar must not pick a folder with no android.jar")
	}
	if _, ok := highestPlatformJar(filepath.Join(dir, "no-such-dir")); ok {
		t.Error("highestPlatformJar must not pick from a missing dir")
	}
}

// D-P2-7 end to end: step 2 of AndroidJarPath runs when step 1's
// exact path misses — here the default level (33) comes from a
// legacy libs/android-33.jar while platform/ holds 16 and 21.
// Step 2 must return the HIGHEST platform level (21), matching
// step 1's preference; the old loop returned the smallest (16).
func TestAndroidJarPathStep2PicksHighestLevel(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("AIXFY_HOME", tmpDir)
	// Legacy libs jar: sets the default level to 33, so step 1
	// looks for platform/android-33/android.jar and misses.
	if err := os.MkdirAll(filepath.Join(tmpDir, "lib", "libs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "lib", "libs", "android-33.jar"), []byte("fake-android-jar"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, level := range []int{16, 21} {
		d := filepath.Join(tmpDir, "lib", "android", fmt.Sprintf("android-%d", level))
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "android.jar"), []byte("fake-android-jar"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	lgr := NewLogger()
	fs, err := NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: lgr}
	if got := ls.bundledDefaultLevel(); got != 33 {
		t.Fatalf("bundledDefaultLevel() = %d, want 33 (from the legacy libs jar)", got)
	}
	path, err := ls.AndroidJarPath()
	if err != nil {
		t.Fatalf("AndroidJarPath() failed: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join("android-21", "android.jar")) {
		t.Errorf("AndroidJarPath() = %s, want the android-21 jar (highest platform level)", path)
	}
}

// Android 35 was removed from the install: an explicit compile_sdk:
// 35 must fail loudly naming the fix (set 36), even when a 36 jar
// is bundled — it must never fall through to the generic
// "not available" error.
func TestAndroidJarPathFor35Removed(t *testing.T) {
	ls := compileSDKFixture(t, 36)
	_, err := ls.AndroidJarPathFor(35, nil)
	if err == nil {
		t.Fatal("AndroidJarPathFor(35) should have failed — Android 35 was removed")
	}
	msg := err.Error()
	for _, want := range []string{"compile_sdk 35", "no longer supported", "36"} {
		if !strings.Contains(msg, want) {
			t.Errorf("compile_sdk 35 error should name the fix (%q): %q", want, msg)
		}
	}
}
