package commands

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// TestAuditWatchWatchesResXmlsAppAssets (D19): res/ files and the
// xmls:/app_assets: entries listed in aixfy.yml must be in the watch
// snapshot, so editing one triggers a rebuild. Before the fix the
// snapshot held only src/, deps/, assets/ and aixfy.yml, and none of
// these three edits rebuilt.
func TestAuditWatchWatchesResXmlsAppAssets(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"src", "res/values", "xml", "data"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, content string) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/Foo.java", "class Foo {}")
	write("res/values/strings.xml", "<resources/>")
	write("xml/sample.xml", "<root/>")
	write("data/config.json", "{}")
	write("aixfy.yml", "xmls:\n  - 'xml/sample.xml'\napp_assets:\n  - 'data/config.json'\n")

	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	snap := snapshotProject(fs)
	for _, rel := range []string{
		"src/Foo.java",
		"res/values/strings.xml",
		"xml/sample.xml",
		"data/config.json",
		"aixfy.yml",
	} {
		if _, ok := snap[filepath.Join(dir, rel)]; !ok {
			t.Errorf("snapshot missing %s (D19: file not watched)", rel)
		}
	}

	// Editing a watched file must change the snapshot (each edit
	// changes the file size, so equal mtimes cannot hide it).
	write("res/values/strings.xml", "<resources><string name=\"x\">y</string></resources>")
	after := snapshotProject(fs)
	if snapshotsEqual(snap, after) {
		t.Error("editing res/values/strings.xml did not change the snapshot")
	}
	write("data/config.json", `{"a":1}`)
	after2 := snapshotProject(fs)
	if snapshotsEqual(after, after2) {
		t.Error("editing data/config.json (app_assets) did not change the snapshot")
	}
	write("xml/sample.xml", "<root><a/></root>")
	after3 := snapshotProject(fs)
	if snapshotsEqual(after2, after3) {
		t.Error("editing xml/sample.xml (xmls) did not change the snapshot")
	}
}

// TestAuditWatchWatchesCpp (R2-N9): watch mode never watched
// cpp/ — editing a native source or CMakeLists.txt never
// triggered a rebuild, even though the build fingerprint hashes
// the whole cpp/ tree.
func TestAuditWatchWatchesCpp(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"src", "cpp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, content string) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/Foo.java", "class Foo {}")
	write("cpp/native.cpp", "int f() { return 1; }")
	write("cpp/CMakeLists.txt", "cmake_minimum_required(VERSION 3.10)\n")
	write("aixfy.yml", "version: '1.0'\n")

	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	snap := snapshotProject(fs)
	for _, rel := range []string{
		"cpp/native.cpp",
		"cpp/CMakeLists.txt",
	} {
		if _, ok := snap[filepath.Join(dir, rel)]; !ok {
			t.Errorf("snapshot missing %s (R2-N9: cpp/ not watched)", rel)
		}
	}

	// Editing a native source must change the snapshot. The edit
	// must change the file SIZE as well as its content: two
	// back-to-back writes on Windows can report the same mtime
	// (coarse timestamp granularity), so a same-size edit is
	// invisible to the snapshot — the same lesson as the D19
	// test above.
	write("cpp/native.cpp", "int f() { return 22; }")
	after := snapshotProject(fs)
	if snapshotsEqual(snap, after) {
		t.Error("editing cpp/native.cpp did not change the snapshot")
	}
	// Editing CMakeLists.txt must too.
	write("cpp/CMakeLists.txt", "cmake_minimum_required(VERSION 3.10)\n# comment\n")
	after2 := snapshotProject(fs)
	if snapshotsEqual(after, after2) {
		t.Error("editing cpp/CMakeLists.txt did not change the snapshot")
	}
	// Adding a new source under cpp/ must too.
	write("cpp/extra.c", "int g();")
	after3 := snapshotProject(fs)
	if snapshotsEqual(after2, after3) {
		t.Error("adding cpp/extra.c did not change the snapshot")
	}
}

// Background build on save (M2): a save burst settles into one
// snapshot (one build), continuous saving is capped, and a
// single save settles after the quiet window.
func TestWatchSettleSnapshotCoalescesBurst(t *testing.T) {
	base := map[string]fileState{"a.java": {size: 1}}
	// Burst: snapshot keeps changing for ~300ms, then quiet.
	calls := 0
	start := time.Now()
	snap := func() map[string]fileState {
		calls++
		if time.Since(start) < 300*time.Millisecond {
			return map[string]fileState{"a.java": {size: int64(calls)}}
		}
		return map[string]fileState{"a.java": {size: 999}}
	}
	got := settleSnapshot(snap, base, 200*time.Millisecond, 5*time.Second)
	if got["a.java"].size != 999 {
		t.Fatalf("settled snapshot = %v, want final burst state", got)
	}
	if elapsed := time.Since(start); elapsed < 450*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("settle took %v, want ~burst+quiet", elapsed)
	}

	// Continuous saving: cap wins, never waits forever.
	calls = 0
	start = time.Now()
	always := func() map[string]fileState {
		calls++
		return map[string]fileState{"a.java": {size: int64(calls)}}
	}
	settleSnapshot(always, base, 200*time.Millisecond, 600*time.Millisecond)
	if elapsed := time.Since(start); elapsed < 550*time.Millisecond || elapsed > 1500*time.Millisecond {
		t.Fatalf("capped settle took %v, want ~cap", elapsed)
	}

	// Single save: quiet window only.
	start = time.Now()
	settleSnapshot(func() map[string]fileState { return base }, base,
		200*time.Millisecond, 5*time.Second)
	if elapsed := time.Since(start); elapsed < 180*time.Millisecond || elapsed > 800*time.Millisecond {
		t.Fatalf("quiet settle took %v, want ~quiet", elapsed)
	}
}
