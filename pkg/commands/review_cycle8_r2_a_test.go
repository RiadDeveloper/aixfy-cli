package commands

// Review loop 2026-12-03, cycle 8 re-review (round 2), area A —
// targeted tests for A8R2-01 and A8R2-02. Each test FAILS on the
// unfixed code and PASSES after the fix (verified with the patch
// round-trip: apply fix, test passes; revert the fix logic only,
// test fails; re-apply, test passes).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// writeR2AComps stages components.json (and
// component_build_infos.json when infos is non-empty) the way the
// processor leaves them: fresh annotation bases, before the bump.
func writeR2AComps(t *testing.T, fs *services.FileService, comps, infos string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	if infos != "" {
		if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"), []byte(infos), 0644); err != nil {
			t.Fatalf("write build infos: %v", err)
		}
	}
}

// readR2AVersions returns the type -> version map of a components
// file the bump just rewrote.
func readR2AVersions(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var comps []map[string]interface{}
	if err := dec.Decode(&comps); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	out := map[string]string{}
	for _, c := range comps {
		typ, _ := c["type"].(string)
		if v, ok := c["version"]; ok {
			out[typ] = fmt.Sprintf("%v", v)
		}
	}
	return out
}

func r2aSetup(t *testing.T) (*services.FileService, *BuildCommand) {
	t.Helper()
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return fs, &BuildCommand{fs: fs, lgr: services.NewLogger()}
}

// A8R2-01: the reviewer's live repro, with the per-component
// record the fix writes. Alpha base 5 / Beta base 1, last build
// shipped Alpha 6 / Beta 2 (recorded per component). The next
// auto build must ship Alpha 7, Beta 3 — not both at 7.
func TestIncrementComponentVersionsPerComponentFloor(t *testing.T) {
	fs, bc := r2aSetup(t)
	comps := `[{"type": "com.example.Alpha", "version": 5}, {"type": "com.example.Beta", "version": 1}]`
	writeR2AComps(t, fs, comps, comps)
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{
		Version: "1.0", ComponentVersion: "6", Fingerprint: "x",
		ComponentVersions: map[string]string{"com.example.Alpha": "6", "com.example.Beta": "2"},
	}); err != nil {
		t.Fatalf("write last build: %v", err)
	}
	ver, versions, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "7" {
		t.Fatalf("expected first-component bumped version %q, got %q", "7", ver)
	}
	if versions["com.example.Alpha"] != "7" || versions["com.example.Beta"] != "3" {
		t.Fatalf("expected per-component versions {Alpha 7, Beta 3}, got %v", versions)
	}
	got := readR2AVersions(t, filepath.Join(fs.BuildRawDir(), "components.json"))
	if got["com.example.Alpha"] != "7" || got["com.example.Beta"] != "3" {
		t.Fatalf("components.json must show Alpha 7, Beta 3, got %v", got)
	}
	gotInfos := readR2AVersions(t, filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"))
	if gotInfos["com.example.Alpha"] != "7" || gotInfos["com.example.Beta"] != "3" {
		t.Fatalf("component_build_infos.json must show Alpha 7, Beta 3, got %v", gotInfos)
	}
}

// A8R2-01 (minimum): a component with no recorded floor of its
// own must bump from its annotation base alone, never from
// another component's version. The record here knows only
// Alpha's floor ("6"); Beta must go 1 -> 2, not jump to 7.
func TestIncrementComponentVersionsNoCrossComponentFloor(t *testing.T) {
	fs, bc := r2aSetup(t)
	comps := `[{"type": "com.example.Alpha", "version": 5}, {"type": "com.example.Beta", "version": 1}]`
	writeR2AComps(t, fs, comps, comps)
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{
		Version: "1.0", ComponentVersion: "6", Fingerprint: "x",
		ComponentVersions: map[string]string{"com.example.Alpha": "6"},
	}); err != nil {
		t.Fatalf("write last build: %v", err)
	}
	ver, versions, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "7" {
		t.Fatalf("expected first-component bumped version %q, got %q", "7", ver)
	}
	if versions["com.example.Beta"] != "2" {
		t.Fatalf("Beta has no floor of its own and must bump from its base alone (1 -> 2), got %q", versions["com.example.Beta"])
	}
	got := readR2AVersions(t, filepath.Join(fs.BuildRawDir(), "components.json"))
	if got["com.example.Alpha"] != "7" || got["com.example.Beta"] != "2" {
		t.Fatalf("components.json must show Alpha 7, Beta 2, got %v", got)
	}
}

// A8R2-01 (legacy record), as revised by A8R3-02: a record
// written before the map existed holds only one component's
// version in componentVersion — but it stores no component
// type, so with several components the single value cannot
// say whose it was. It now applies to nobody: Alpha bumps
// from its base alone (5 -> 6, not 7) and Beta from its base
// (1 -> 2). The old expectation (Alpha 7) attributed the
// floor to whoever happened to be first today, which moved
// the floor onto a different component when a new component
// sorted first. The true owner re-ships one build lower;
// the per-component map this build writes closes the window.
func TestIncrementComponentVersionsLegacyFloorFirstComponentOnly(t *testing.T) {
	fs, bc := r2aSetup(t)
	comps := `[{"type": "com.example.Alpha", "version": 5}, {"type": "com.example.Beta", "version": 1}]`
	writeR2AComps(t, fs, comps, comps)
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{
		Version: "1.0", ComponentVersion: "6", Fingerprint: "x",
	}); err != nil {
		t.Fatalf("write last build: %v", err)
	}
	ver, versions, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "6" {
		t.Fatalf("expected first-component bumped version %q, got %q", "6", ver)
	}
	if versions["com.example.Alpha"] != "6" {
		t.Fatalf("Alpha must bump from its base alone (5 -> 6) when the legacy floor cannot be attributed, got %q", versions["com.example.Alpha"])
	}
	if versions["com.example.Beta"] != "2" {
		t.Fatalf("Beta must not inherit Alpha's legacy floor (1 -> 2, not 7), got %q", versions["com.example.Beta"])
	}
	got := readR2AVersions(t, filepath.Join(fs.BuildRawDir(), "components.json"))
	if got["com.example.Alpha"] != "6" || got["com.example.Beta"] != "2" {
		t.Fatalf("components.json must show Alpha 6, Beta 2, got %v", got)
	}
}

// A8R2-02: an old-format record — written by the pre-fix tool
// after an auto_version build — holds the bumped component
// version in Version and nothing else. With package version
// "1.0" and a record Version of "2", the floor is 2, so the
// next bump ships 3, not 2 again. But a record Version equal
// to the package version is the verbatim package version from
// an auto_version-off build (the A8-02 bug case) and must
// still be ignored: base 1 -> 2.
func TestIncrementComponentVersionsOldFormatMigration(t *testing.T) {
	cases := []struct {
		name        string
		record      buildstate.LastBuild
		pkgVersion  string
		wantVersion string
	}{
		{
			name:        "old-format bumped version migrates as floor",
			record:      buildstate.LastBuild{Version: "2", Fingerprint: "x"},
			pkgVersion:  "1.0",
			wantVersion: "3",
		},
		{
			name:        "record version equal to package version is ignored",
			record:      buildstate.LastBuild{Version: "1.0", Fingerprint: "x"},
			pkgVersion:  "1.0",
			wantVersion: "2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, bc := r2aSetup(t)
			comps := `[{"type": "com.example.Foo", "version": 1}]`
			writeR2AComps(t, fs, comps, comps)
			if err := buildstate.WriteLastBuild(fs, tc.record); err != nil {
				t.Fatalf("write last build: %v", err)
			}
			ver, _, err := bc.incrementComponentVersions(tc.pkgVersion)
			if err != nil {
				t.Fatalf("incrementComponentVersions: %v", err)
			}
			if ver != tc.wantVersion {
				t.Fatalf("expected bumped version %q, got %q", tc.wantVersion, ver)
			}
			got := readR2AVersions(t, filepath.Join(fs.BuildRawDir(), "components.json"))
			if got["com.example.Foo"] != tc.wantVersion {
				t.Fatalf("components.json must show version %q, got %v", tc.wantVersion, got)
			}
		})
	}
}

// A8R2-01 (record shape): the per-component map round-trips
// through last-build.json alongside the legacy single value,
// so the next build can read the floors back.
func TestLastBuildRoundTripsComponentVersions(t *testing.T) {
	fs, _ := r2aSetup(t)
	want := buildstate.LastBuild{
		Version: "1.0", ComponentVersion: "6", Fingerprint: "x",
		ComponentVersions: map[string]string{"com.example.Alpha": "6", "com.example.Beta": "2"},
	}
	if err := buildstate.WriteLastBuild(fs, want); err != nil {
		t.Fatalf("write last build: %v", err)
	}
	st, err := buildstate.ReadLastBuild(fs)
	if err != nil {
		t.Fatalf("read last build: %v", err)
	}
	if st.ComponentVersion != "6" {
		t.Fatalf("legacy componentVersion must round-trip as %q, got %q", "6", st.ComponentVersion)
	}
	if len(st.ComponentVersions) != 2 || st.ComponentVersions["com.example.Alpha"] != "6" || st.ComponentVersions["com.example.Beta"] != "2" {
		t.Fatalf("componentVersions must round-trip, got %v", st.ComponentVersions)
	}
}
