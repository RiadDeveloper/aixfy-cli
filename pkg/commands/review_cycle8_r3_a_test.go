package commands

// Review loop 2026-12-03, cycle 8 re-review (round 3), area A —
// targeted tests for A8R3-01 and A8R3-02. Each test FAILS on the
// unfixed code and PASSES after the fix (verified with the patch
// round-trip: apply fix, test passes; revert the fix logic only,
// test fails; re-apply, test passes). Reuses the r2 helpers
// (r2aSetup, writeR2AComps, readR2AVersions).

import (
	"path/filepath"
	"testing"

	"aixfy/pkg/buildstate"
)

// A8R3-01: the A8R2-02 migration must compare the record Version
// against the package version spelling-insensitively. A package
// version respelled across trailing zeros ("2" -> "2.0") is the
// same version, so a record holding the verbatim package version
// must be ignored — not misread as a bump floor. The old
// compareVersions call treated "2" < "2.0" and shipped 3.
func TestIncrementComponentVersionsMigrationSpellingInsensitive(t *testing.T) {
	cases := []struct {
		name        string
		record      buildstate.LastBuild
		pkgVersion  string
		wantVersion string
	}{
		{
			name:        "record 2 vs package 2.0 is the same version, ignored",
			record:      buildstate.LastBuild{Version: "2", Fingerprint: "x"},
			pkgVersion:  "2.0",
			wantVersion: "2",
		},
		{
			name:        "record 1.0 vs package 1.0.0 is the same version, ignored",
			record:      buildstate.LastBuild{Version: "1.0", Fingerprint: "x"},
			pkgVersion:  "1.0.0",
			wantVersion: "2",
		},
		{
			name:        "record 1.0 vs package 1 is the same version, ignored",
			record:      buildstate.LastBuild{Version: "1.0", Fingerprint: "x"},
			pkgVersion:  "1",
			wantVersion: "2",
		},
		{
			name:        "real migration still works: record 2 vs package 1.0 is a floor",
			record:      buildstate.LastBuild{Version: "2", Fingerprint: "x"},
			pkgVersion:  "1.0",
			wantVersion: "3",
		},
		{
			name:        "real migration still works: record 1.0 vs package 1.0 is ignored",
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

// A8R3-02 (the reviewer's live repro): record
// {Version: "1.0", ComponentVersion: "6"} was written when Alpha
// was first (6 is Alpha's last built version); a new component
// now sorts first, so components.json is [Beta base 1, Alpha
// base 5]. The legacy floor must NOT land on Beta: Beta bumps
// from its base alone (1 -> 2), never to 7. The floor cannot be
// attributed to Alpha either — the record stores no component
// type — so Alpha also bumps from its base alone (5 -> 6) and
// re-ships one build lower; that is the accepted one-build
// re-ship risk, and the per-component map this build writes
// closes the window. The old code returned Alpha 6 / Beta 7.
func TestIncrementComponentVersionsLegacyFloorReorderedFirst(t *testing.T) {
	fs, bc := r2aSetup(t)
	comps := `[{"type": "com.example.Beta", "version": 1}, {"type": "com.example.Alpha", "version": 5}]`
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
	if ver != "2" {
		t.Fatalf("expected first-component (Beta) bumped version %q, got %q", "2", ver)
	}
	if versions["com.example.Beta"] != "2" {
		t.Fatalf("Beta must bump from its base alone (1 -> 2) and never inherit Alpha's legacy floor, got %q", versions["com.example.Beta"])
	}
	if versions["com.example.Alpha"] != "6" {
		t.Fatalf("Alpha must bump from its base alone (5 -> 6); the legacy floor cannot be attributed to it, got %q", versions["com.example.Alpha"])
	}
	got := readR2AVersions(t, filepath.Join(fs.BuildRawDir(), "components.json"))
	if got["com.example.Alpha"] != "6" || got["com.example.Beta"] != "2" {
		t.Fatalf("components.json must show Alpha 6, Beta 2, got %v", got)
	}
	gotInfos := readR2AVersions(t, filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"))
	if gotInfos["com.example.Alpha"] != "6" || gotInfos["com.example.Beta"] != "2" {
		t.Fatalf("component_build_infos.json must show Alpha 6, Beta 2, got %v", gotInfos)
	}
}

// A8R3-02 (single component): with exactly one component the
// legacy floor is unambiguous — it must be that component's —
// so the single-component record still applies its floor.
func TestIncrementComponentVersionsLegacyFloorSingleComponent(t *testing.T) {
	fs, bc := r2aSetup(t)
	comps := `[{"type": "com.example.Alpha", "version": 5}]`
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
	if ver != "7" {
		t.Fatalf("single-component legacy floor must still apply (5 -> 7 via floor 6), got %q", ver)
	}
	if versions["com.example.Alpha"] != "7" {
		t.Fatalf("expected Alpha 7, got %v", versions)
	}
	got := readR2AVersions(t, filepath.Join(fs.BuildRawDir(), "components.json"))
	if got["com.example.Alpha"] != "7" {
		t.Fatalf("components.json must show Alpha 7, got %v", got)
	}
}
