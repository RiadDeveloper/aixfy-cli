package resolver

import (
	"testing"
)

// R2-R4: the atomicfu fallback table stopped at coroutines 1.9.0,
// and no published kotlinx-coroutines-core-jvm .module file
// (1.7.3–1.11.0, checked against Maven Central) declares atomicfu
// at all — since 1.10 the .module only depends on the coroutines
// BOM — so an offline sync with coroutines >= 1.10 lost the
// atomicfu edge entirely. The table now covers 1.10.x/1.11.0, and
// a .module fetched over the network is cached in the local store
// so a later offline sync can still read it.

func writeCoroutines1102Fixture(t *testing.T, local *LocalRepository) {
	t.Helper()
	// coroutines-core-jvm 1.10.2 POM: annotations only, no atomicfu
	// — the real published POM (verified against Maven Central).
	writeFixPom(t, local, "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.10.2",
		pomDoc("org.jetbrains.kotlinx", "kotlinx-coroutines-core-jvm", "1.10.2",
			`<dependencies><dependency><groupId>org.jetbrains</groupId><artifactId>annotations</artifactId><version>23.0.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains:annotations:23.0.0",
		pomDoc("org.jetbrains", "annotations", "23.0.0", ""))
	// atomicfu 0.26.1 is a pom-packaged multiplatform aggregator
	// whose only dependency is atomicfu-jvm (the jar with the
	// classes), mirroring the real published POMs.
	writeFixPom(t, local, "org.jetbrains.kotlinx:atomicfu:0.26.1",
		pomPackagedDoc("org.jetbrains.kotlinx", "atomicfu", "0.26.1",
			`<dependencies><dependency><groupId>org.jetbrains.kotlinx</groupId><artifactId>atomicfu-jvm</artifactId><version>0.26.1</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains.kotlinx:atomicfu-jvm:0.26.1",
		pomDoc("org.jetbrains.kotlinx", "atomicfu-jvm", "0.26.1", ""))
}

// TestCoroutinesJvmGainsAtomicfuFromVersionTable110: with no repos
// at all (offline, no .module anywhere), the fallback table must
// still supply atomicfu 0.26.1 for coroutines 1.10.2.
func TestCoroutinesJvmGainsAtomicfuFromVersionTable110(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeCoroutines1102Fixture(t, local)
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.10.2", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	got := coordsOf2(arts)
	if !got["org.jetbrains.kotlinx:atomicfu:0.26.1"] || !got["org.jetbrains.kotlinx:atomicfu-jvm:0.26.1"] {
		t.Fatalf("expected atomicfu 0.26.1 + atomicfu-jvm 0.26.1 in closure, got %v", got)
	}
}

func writeCoroutinesFutureFixture(t *testing.T, local *LocalRepository) {
	t.Helper()
	// A coroutines version in NO table (1.12.0 does not exist yet),
	// so the atomicfu edge can only come from the .module file —
	// first from the repo, then from the cached copy.
	writeFixPom(t, local, "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.12.0",
		pomDoc("org.jetbrains.kotlinx", "kotlinx-coroutines-core-jvm", "1.12.0",
			`<dependencies><dependency><groupId>org.jetbrains</groupId><artifactId>annotations</artifactId><version>23.0.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains:annotations:23.0.0",
		pomDoc("org.jetbrains", "annotations", "23.0.0", ""))
	writeFixPom(t, local, "org.jetbrains.kotlinx:atomicfu:0.33.0",
		pomPackagedDoc("org.jetbrains.kotlinx", "atomicfu", "0.33.0",
			`<dependencies><dependency><groupId>org.jetbrains.kotlinx</groupId><artifactId>atomicfu-jvm</artifactId><version>0.33.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains.kotlinx:atomicfu-jvm:0.33.0",
		pomDoc("org.jetbrains.kotlinx", "atomicfu-jvm", "0.33.0", ""))
}

// TestCoroutinesModuleMetadataCachedForOfflineSync: a .module
// fetched from a repo must land in the local store, so a second,
// fully offline resolution (no repos) still finds the atomicfu edge
// through the cached copy instead of losing it.
func TestCoroutinesModuleMetadataCachedForOfflineSync(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeCoroutinesFutureFixture(t, local)
	modulePath := "org/jetbrains/kotlinx/kotlinx-coroutines-core-jvm/1.12.0/kotlinx-coroutines-core-jvm-1.12.0.module"
	module := `{"formatVersion": "1.1", "variants": [
		{"name": "apiElements", "dependencies": [{"group": "org.jetbrains", "module": "annotations", "version": {"requires": "23.0.0"}}]},
		{"name": "runtimeElements", "dependencies": [
			{"group": "org.jetbrains.kotlinx", "module": "atomicfu", "version": {"requires": "0.33.0"}},
			{"group": "org.jetbrains", "module": "annotations", "version": {"requires": "23.0.0"}}]}
	]}`
	ar := &ArtifactResolver{
		repos: []Repository{&moduleRepo{
			modulePath:    modulePath,
			moduleContent: module,
		}},
		localRepo:       local,
		alreadyResolved: make(map[string]bool),
	}
	arts, err := ar.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.12.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("online resolve failed: %v", err)
	}
	if got := coordsOf2(arts); !got["org.jetbrains.kotlinx:atomicfu:0.33.0"] {
		t.Fatalf("expected atomicfu 0.33.0 in online closure, got %v", got)
	}
	// The .module must have been cached in the local store.
	if cached, err := local.FetchRaw(modulePath); err != nil || cached == nil {
		t.Fatalf(".module was not cached in the local store (FetchRaw err %v)", err)
	}
	// Now fully offline: no repos, same local store. The edge must
	// still resolve — from the cached .module, since 1.12.0 is in
	// no table.
	offline := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err = offline.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.12.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("offline resolve failed: %v", err)
	}
	if got := coordsOf2(arts); !got["org.jetbrains.kotlinx:atomicfu:0.33.0"] || !got["org.jetbrains.kotlinx:atomicfu-jvm:0.33.0"] {
		t.Fatalf("expected atomicfu 0.33.0 + atomicfu-jvm 0.33.0 in offline closure, got %v", got)
	}
}
