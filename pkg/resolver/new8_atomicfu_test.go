package resolver

import (
	"strings"
	"testing"
)

// NEW-8: kotlinx-coroutines-core-jvm's classes reference
// kotlinx.atomicfu.*, but its Maven POM declares no atomicfu
// dependency (only the Gradle .module metadata does), so a POM-only
// resolution dropped atomicfu from the closure and the OneSignal
// --proguard build failed with ~75 unresolved references. The
// resolver now supplements the missing edge: from the .module file
// when available, else from a small version table.

// moduleRepo is a Repository that serves one Gradle module metadata
// file (and nothing else) — the POMs still come from the local store.
type moduleRepo struct {
	modulePath    string
	moduleContent string
}

func (m *moduleRepo) ID() string       { return "module" }
func (m *moduleRepo) Location() string { return "module" }
func (m *moduleRepo) FetchPom(ArtifactCoordinate) (*FetchResult, error) {
	return nil, nil
}
func (m *moduleRepo) FetchArtifact(ArtifactCoordinate, string) (*FetchResult, error) {
	return nil, nil
}
func (m *moduleRepo) ListVersions(string, string) ([]MavenVersion, error) {
	return nil, nil
}
func (m *moduleRepo) FetchRaw(path string) (*FetchResult, error) {
	if path == m.modulePath {
		return &FetchResult{Content: []byte(m.moduleContent)}, nil
	}
	return nil, nil
}
func (m *moduleRepo) Close() error { return nil }

func writeCoroutines173Fixture(t *testing.T, local *LocalRepository) {
	t.Helper()
	// coroutines-core-jvm 1.7.3 POM: annotations only, no atomicfu —
	// the real published POM (verified against Maven Central).
	writeFixPom(t, local, "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3",
		pomDoc("org.jetbrains.kotlinx", "kotlinx-coroutines-core-jvm", "1.7.3",
			`<dependencies><dependency><groupId>org.jetbrains</groupId><artifactId>annotations</artifactId><version>23.0.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains:annotations:23.0.0",
		pomDoc("org.jetbrains", "annotations", "23.0.0", ""))
	// atomicfu 0.21.0 is a pom-packaged multiplatform aggregator
	// whose only dependency is atomicfu-jvm (the jar with the
	// classes), mirroring the real published POMs.
	writeFixPom(t, local, "org.jetbrains.kotlinx:atomicfu:0.21.0",
		pomPackagedDoc("org.jetbrains.kotlinx", "atomicfu", "0.21.0",
			`<dependencies><dependency><groupId>org.jetbrains.kotlinx</groupId><artifactId>atomicfu-jvm</artifactId><version>0.21.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains.kotlinx:atomicfu-jvm:0.21.0",
		pomDoc("org.jetbrains.kotlinx", "atomicfu-jvm", "0.21.0", ""))
}

func coordsOf2(arts []Artifact) map[string]bool {
	out := make(map[string]bool)
	for _, a := range arts {
		out[a.Coordinate] = true
	}
	return out
}

func TestCoroutinesJvmGainsAtomicfuFromModuleMetadata(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeCoroutines173Fixture(t, local)
	// Realistic .module excerpt: the jvm runtime variant depends on
	// atomicfu 0.21.0 (the version 1.7.3 was built against).
	module := `{"formatVersion": "1.1", "variants": [
		{"name": "apiElements", "dependencies": [{"group": "org.jetbrains", "module": "annotations", "version": {"requires": "23.0.0"}}]},
		{"name": "runtimeElements", "dependencies": [
			{"group": "org.jetbrains.kotlinx", "module": "atomicfu", "version": {"requires": "0.21.0"}},
			{"group": "org.jetbrains", "module": "annotations", "version": {"requires": "23.0.0"}}]}
	]}`
	ar := &ArtifactResolver{
		repos: []Repository{&moduleRepo{
			modulePath:    "org/jetbrains/kotlinx/kotlinx-coroutines-core-jvm/1.7.3/kotlinx-coroutines-core-jvm-1.7.3.module",
			moduleContent: module,
		}},
		localRepo:       local,
		alreadyResolved: make(map[string]bool),
	}
	arts, err := ar.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	got := coordsOf2(arts)
	for _, want := range []string{
		"org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3",
		"org.jetbrains:annotations:23.0.0",
		"org.jetbrains.kotlinx:atomicfu:0.21.0",
		"org.jetbrains.kotlinx:atomicfu-jvm:0.21.0",
	} {
		if !got[want] {
			t.Fatalf("expected %s in closure, got %v", want, got)
		}
	}
}

func TestCoroutinesJvmGainsAtomicfuFromVersionTable(t *testing.T) {
	// No repos at all, so no .module file can be fetched: the
	// fallback table must still supply atomicfu 0.21.0 for 1.7.3.
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeCoroutines173Fixture(t, local)
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	got := coordsOf2(arts)
	if !got["org.jetbrains.kotlinx:atomicfu:0.21.0"] || !got["org.jetbrains.kotlinx:atomicfu-jvm:0.21.0"] {
		t.Fatalf("expected atomicfu 0.21.0 + atomicfu-jvm 0.21.0 in closure, got %v", got)
	}
}

func TestCoroutinesJvmDoesNotDuplicateDeclaredAtomicfu(t *testing.T) {
	// A POM that already declares atomicfu gets no synthetic second
	// edge: the closure must contain atomicfu exactly once.
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3",
		pomDoc("org.jetbrains.kotlinx", "kotlinx-coroutines-core-jvm", "1.7.3",
			`<dependencies><dependency><groupId>org.jetbrains.kotlinx</groupId><artifactId>atomicfu</artifactId><version>0.21.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains.kotlinx:atomicfu:0.21.0",
		pomPackagedDoc("org.jetbrains.kotlinx", "atomicfu", "0.21.0",
			`<dependencies><dependency><groupId>org.jetbrains.kotlinx</groupId><artifactId>atomicfu-jvm</artifactId><version>0.21.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains.kotlinx:atomicfu-jvm:0.21.0",
		pomDoc("org.jetbrains.kotlinx", "atomicfu-jvm", "0.21.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	count := 0
	for _, a := range arts {
		if a.Coordinate == "org.jetbrains.kotlinx:atomicfu:0.21.0" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected atomicfu exactly once, got %d in %v", count, arts)
	}
}

func TestParseGradleModuleAtomicfu(t *testing.T) {
	// prefers (not requires) still yields the version.
	artifact, version := parseGradleModuleAtomicfu([]byte(
		`{"variants": [{"dependencies": [{"group": "org.jetbrains.kotlinx", "module": "atomicfu", "version": {"prefers": "0.21.0"}}]}]}`))
	if artifact != "atomicfu" || version != "0.21.0" {
		t.Fatalf("prefers: got %q %q", artifact, version)
	}
	// A direct atomicfu-jvm entry is used when the multiplatform
	// coordinate is absent.
	artifact, version = parseGradleModuleAtomicfu([]byte(
		`{"variants": [{"dependencies": [{"group": "org.jetbrains.kotlinx", "module": "atomicfu-jvm", "version": {"requires": "0.22.0"}}]}]}`))
	if artifact != "atomicfu-jvm" || version != "0.22.0" {
		t.Fatalf("atomicfu-jvm: got %q %q", artifact, version)
	}
	// No atomicfu at all: empty, and other artifacts must not leak.
	if a, v := parseGradleModuleAtomicfu([]byte(
		`{"variants": [{"dependencies": [{"group": "org.jetbrains", "module": "annotations", "version": {"requires": "23.0.0"}}]}]}`)); a != "" || v != "" {
		t.Fatalf("no atomicfu: got %q %q", a, v)
	}
	if a, v := parseGradleModuleAtomicfu([]byte(`not json`)); a != "" || v != "" {
		t.Fatalf("invalid json: got %q %q", a, v)
	}
	// The multiplatform coordinate wins over a direct -jvm entry.
	artifact, version = parseGradleModuleAtomicfu([]byte(
		`{"variants": [{"dependencies": [
			{"group": "org.jetbrains.kotlinx", "module": "atomicfu-jvm", "version": {"requires": "0.22.0"}},
			{"group": "org.jetbrains.kotlinx", "module": "atomicfu", "version": {"requires": "0.21.0"}}]}]}`))
	if artifact != "atomicfu" || version != "0.21.0" {
		t.Fatalf("multiplatform must win: got %q %q", artifact, version)
	}
}

func TestNonCoroutinesArtifactGetsNoSupplement(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.0", pomDoc("com.example", "lib", "1.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	for _, a := range arts {
		if strings.Contains(a.Coordinate, "atomicfu") {
			t.Fatalf("unrelated artifact must not gain atomicfu, got %v", arts)
		}
	}
}
