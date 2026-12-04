package commands

// Review loop 2026-12-04, cycle 8, area A — targeted tests for
// A8-01 and A8-02. Each test FAILS on the unfixed code and PASSES
// after the fix (verified with the patch round-trip: apply fix,
// test passes; revert the fix only, test fails; re-apply, test
// passes).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// A8-01: when the shrinker drops ALL @Metadata while
// kotlin-reflect ships, the generic "no @Metadata at all" warning
// must NOT swallow the @Serializable backstop — total loss is
// exactly when naming the affected @Serializable classes (and
// whether they also lost the marker) matters most. The post jar
// here carries no @Metadata on any class, and the @Serializable
// class survived without it.
func TestWarnSerializableLostMetadataOnTotalMetadataLoss(t *testing.T) {
	dir := t.TempDir()
	dto := minimalAnnotatedClass(t, []string{"Lkotlinx/serialization/Serializable;", "Lkotlin/Metadata;"}, nil, nil)
	probe := minimalAnnotatedClass(t, []string{}, nil, nil)
	preJar := filepath.Join(dir, "pre.jar")
	writeDupTestJar(t, preJar, map[string][]byte{
		"com/example/Dto.class":                   dto,
		"kotlin/reflect/jvm/internal/Probe.class": probe,
	})
	bc := &BuildCommand{lgr: services.NewLogger(), keepKotlin: true}
	snap, err := bc.snapshotKotlinBeforeShrink(preJar)
	if err != nil {
		t.Fatalf("snapshotKotlinBeforeShrink: %v", err)
	}
	if snap == nil || !snap.reflectPresent || snap.metadataClasses != 1 || snap.serializableMetadata != 1 {
		t.Fatalf("snapshot must record reflect present, 1 @Metadata class and 1 @Serializable class with @Metadata, got %+v", snap)
	}
	postJar := filepath.Join(dir, "post.jar")
	writeDupTestJar(t, postJar, map[string][]byte{
		"com/example/Dto.class":                   minimalAnnotatedClass(t, []string{}, nil, nil),
		"kotlin/reflect/jvm/internal/Probe.class": probe,
	})
	out := captureStdout(t, func() {
		bc.warnIfShrinkerLostKotlinMetadata(postJar, snap, "R8")
	})
	if !strings.Contains(out, "carries no @Metadata on any class") {
		t.Errorf("must still warn generically that all @Metadata is gone; got:\n%s", out)
	}
	if !strings.Contains(out, "dropped @Metadata from @Serializable class(es) com/example/Dto") {
		t.Errorf("backstop must name the @Serializable class that lost @Metadata on total metadata loss; got:\n%s", out)
	}
	if !strings.Contains(out, "also lost the @Serializable annotation") {
		t.Errorf("backstop must say the class also lost its @Serializable marker; got:\n%s", out)
	}
}

// A8-02: the default project shape — version '1.0' with
// auto_version off — records the PACKAGE version in
// last-build.json. The first build after enabling auto_version
// must bump the component version from its annotation base
// (1 -> 2), not from the package version (1 -> "1.1").
func TestIncrementComponentVersionsIgnoresPackageVersionFloor(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	comps := `[{"type": "com.example.Foo", "version": 1}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	infos := `[{"type": "com.example.Foo", "version": 1}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"), []byte(infos), 0644); err != nil {
		t.Fatalf("write build infos: %v", err)
	}
	// A build with auto_version off: last-build.json holds the
	// aixfy.yml package version "1.0" and no component version.
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{Version: "1.0", Fingerprint: "x"}); err != nil {
		t.Fatalf("write last build: %v", err)
	}
	ver, _, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "2" {
		t.Fatalf("first auto_version build after auto_version off must bump 1 -> 2, got %q", ver)
	}
	data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "components.json"))
	if err != nil {
		t.Fatalf("read components.json: %v", err)
	}
	if !strings.Contains(string(data), `"version": 2`) {
		t.Fatalf("components.json was not bumped to 2: %s", data)
	}
}

// A8-02: once an auto_version build has recorded the component
// version separately, the next build counts up from it — even
// though the package version in the same record is still "1.0".
func TestIncrementComponentVersionsFloorFromRecordedComponentVersion(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	comps := `[{"type": "com.example.Foo", "version": 1}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	// After the first auto_version build: package version still
	// "1.0", component version recorded as "2".
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{Version: "1.0", ComponentVersion: "2", Fingerprint: "x"}); err != nil {
		t.Fatalf("write last build: %v", err)
	}
	ver, _, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "3" {
		t.Fatalf("second auto_version build must bump from the recorded component version 2 -> 3, got %q", ver)
	}
}
