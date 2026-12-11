package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Batch A4 (audit 2026-11-22): F1, F3, F6, P1-02, F5, F8, P2-02,
// P2-04 (resolver half), NDK P2-6, P2-16 (deps.go site).

// F1 — `aixfy sync --force` used to Retain() the dev boxes to only
// what this sync fetched, deleting every other project's cached
// tools (reproduced 50 -> 1 entries; the Xtend toolchain never came
// back from a plain re-sync). The --force prune now removes only
// superseded versions of artifacts this sync fetched.

func TestForcePruneKeepsOtherToolchains(t *testing.T) {
	dir := t.TempDir()
	box, err := resolver.OpenCacheBox(dir, "build-libs")
	if err != nil {
		t.Fatal(err)
	}
	seed := map[string]resolver.Artifact{
		"org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.21": {Coordinate: "org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.21", Packaging: "jar"},
		"org.eclipse.xtend:org.eclipse.xtend.core:2.38.0":                     {Coordinate: "org.eclipse.xtend:org.eclipse.xtend.core:2.38.0", Packaging: "jar"},
		"org.eclipse.xtext:org.eclipse.xtext:2.38.0":                          {Coordinate: "org.eclipse.xtext:org.eclipse.xtext:2.38.0", Packaging: "jar"},
		"com.google.guava:guava:32.1.2-jre":                                   {Coordinate: "com.google.guava:guava:32.1.2-jre", Packaging: "jar"},
	}
	if err := box.PutAll(seed); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	dc := &DepsCommand{lgr: services.NewLogger()}
	// This sync fetched exactly one entry (kapt, as in the F1 repro
	// where one missing entry wiped the other 49).
	synced := map[string]resolver.Artifact{
		"org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.21": {Coordinate: "org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.21", Packaging: "jar"},
	}
	if err := dc.pruneSupersededDevVersions(box, synced); err != nil {
		t.Fatalf("pruneSupersededDevVersions: %v", err)
	}
	for k := range seed {
		art, err := box.Get(k)
		if err != nil {
			t.Fatalf("Get(%s): %v", k, err)
		}
		if art == nil {
			t.Fatalf("entry %s was deleted by the --force prune, want it kept", k)
		}
	}
}

func TestForcePruneRemovesSupersededVersionOnly(t *testing.T) {
	dir := t.TempDir()
	box, err := resolver.OpenCacheBox(dir, "build-libs")
	if err != nil {
		t.Fatal(err)
	}
	seed := map[string]resolver.Artifact{
		"org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.20": {Coordinate: "org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.20", Packaging: "jar"},
		"org.eclipse.xtend:org.eclipse.xtend.core:2.38.0":                     {Coordinate: "org.eclipse.xtend:org.eclipse.xtend.core:2.38.0", Packaging: "jar"},
	}
	if err := box.PutAll(seed); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	dc := &DepsCommand{lgr: services.NewLogger()}
	synced := map[string]resolver.Artifact{
		"org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.21": {Coordinate: "org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.21", Packaging: "jar"},
	}
	if err := dc.pruneSupersededDevVersions(box, synced); err != nil {
		t.Fatalf("pruneSupersededDevVersions: %v", err)
	}
	if art, _ := box.Get("org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.20"); art != nil {
		t.Fatalf("superseded kapt 2.4.20 is still in the box after fetching 2.4.21")
	}
	if art, _ := box.Get("org.eclipse.xtend:org.eclipse.xtend.core:2.38.0"); art == nil {
		t.Fatalf("unrelated Xtend entry was deleted by the --force prune, want it kept")
	}
}

// F3 — Gradle sync used to store AARs under the mangled key g:a:v:aar,
// which parses as version "aar" with conflict key g:a:1.7.0, so the
// same artifact had three different conflict keys and Gradle+AAR
// projects re-synced on every build. The box key is now the canonical
// coordinate g:a:packaging:v.

func TestGradleBoxKeyParsesCanonically(t *testing.T) {
	key := gradleBoxKey("androidx.appcompat", "appcompat", "1.7.0", "aar", "")
	if key != "androidx.appcompat:appcompat:aar:1.7.0" {
		t.Fatalf("AAR box key = %q, want androidx.appcompat:appcompat:aar:1.7.0", key)
	}
	parsed, err := resolver.ParseArtifactCoordinate(key)
	if err != nil {
		t.Fatalf("box key does not parse: %v", err)
	}
	if parsed.Packaging != "aar" || parsed.Version != "1.7.0" {
		t.Fatalf("parsed key = packaging %q version %q, want aar / 1.7.0", parsed.Packaging, parsed.Version)
	}
	if got := parsed.ConflictKey(); got != "androidx.appcompat:appcompat:aar" {
		t.Fatalf("conflict key = %q, want androidx.appcompat:appcompat:aar", got)
	}
	// A plain jar keeps the old three-part key; a classified
	// artifact (F6) keeps its classifier in the key.
	if got := gradleBoxKey("com.example", "demo", "2.0", "jar", ""); got != "com.example:demo:2.0" {
		t.Fatalf("jar box key = %q, want com.example:demo:2.0", got)
	}
	if got := gradleBoxKey("com.example", "demo", "1.0", "aar", "tests"); got != "com.example:demo:aar:tests:1.0" {
		t.Fatalf("classified box key = %q, want com.example:demo:aar:tests:1.0", got)
	}
}

// F3 — boxHasCoord must find a Gradle-stored AAR from the plain
// g:a:v spelling in aixfy.yml, or doProjectDepsNeedSync re-syncs on
// every build. A legacy mangled key must NOT match: the next sync
// re-resolves and migrates it.

func TestBoxHasCoordFindsGradleAarKey(t *testing.T) {
	dir := t.TempDir()
	box, err := resolver.OpenCacheBox(dir, "deps")
	if err != nil {
		t.Fatal(err)
	}
	if err := box.PutAll(map[string]resolver.Artifact{
		"androidx.appcompat:appcompat:aar:1.7.0": {Coordinate: "androidx.appcompat:appcompat:aar:1.7.0", Packaging: "aar"},
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	dc := &DepsCommand{lgr: services.NewLogger()}
	if !dc.boxHasCoord(box, "androidx.appcompat:appcompat:1.7.0") {
		t.Fatalf("boxHasCoord missed the Gradle-stored AAR for a plain g:a:v spelling")
	}
	if !dc.boxHasCoord(box, "androidx.appcompat:appcompat:aar:1.7.0") {
		t.Fatalf("boxHasCoord missed the exact Gradle-stored AAR key")
	}
}

func TestBoxHasCoordIgnoresLegacyMangledKey(t *testing.T) {
	dir := t.TempDir()
	box, err := resolver.OpenCacheBox(dir, "deps")
	if err != nil {
		t.Fatal(err)
	}
	if err := box.PutAll(map[string]resolver.Artifact{
		"androidx.appcompat:appcompat:1.7.0:aar": {Coordinate: "androidx.appcompat:appcompat:1.7.0:aar", Packaging: "1.7.0"},
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	dc := &DepsCommand{lgr: services.NewLogger()}
	if dc.boxHasCoord(box, "androidx.appcompat:appcompat:1.7.0") {
		t.Fatalf("boxHasCoord matched a legacy mangled g:a:v:aar key — it must force a re-sync so the key migrates")
	}
}

// P1-02 — `aixfy sync --dev-deps --project-deps` together used to
// sync nothing, print "Sync complete." and exit 0. The combination
// is now rejected loudly at the top of RunSyncWithOptions.

func TestSyncDevDepsAndProjectDepsRejected(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: ComboTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunSyncWithOptions(true, true, false, false, false, SyncOptions{}); code == 0 {
		t.Fatalf("sync --dev-deps --project-deps succeeded, want a loud rejection")
	}
}

// P2-04 (resolver half) — --gradle --maven together used to let
// Gradle win silently. Both the sync and jetify entry points now
// reject the combination loudly.

func TestSyncGradleAndMavenRejected(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: ComboTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunSyncWithOptions(false, false, false, true, true, SyncOptions{}); code == 0 {
		t.Fatalf("sync --gradle --maven succeeded, want a loud rejection")
	}
}

func TestJetifyGradleAndMavenRejected(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: ComboTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	j := NewJetifyCommand(fs, services.NewLogger(), lib)
	if code := j.Run(true, true); code == 0 {
		t.Fatalf("jetify --gradle --maven succeeded, want a loud rejection")
	}
}

// P2-02 — `sync --del-remote` / `--del-local` used to silently
// swallow every other sync flag: the delete returned before the
// other flags were consulted. Combining a terminal flag with any
// other sync-affecting flag is now a loud failure.

func TestSyncDelRemoteWithOtherFlagsRejected(t *testing.T) {
	jdk17 := os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if _, err := os.Stat(jdk17); err != nil {
		t.Skip("no JDK 17 at ~/workspace/tools/jdk-17")
	}
	// The run reaches the --del-remote branch only past the
	// java_home validation, which needs a JDK.
	t.Setenv("JAVA_HOME", jdk17)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: ComboTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{DelRemote: true, Manifest: true}); code == 0 {
		t.Fatalf("sync --del-remote --manifest succeeded, want a loud rejection naming the swallowed flag")
	}
	if code := dc.RunSyncWithOptions(false, false, true, false, false, SyncOptions{DelLocal: true}); code == 0 {
		t.Fatalf("sync --del-local --force succeeded, want a loud rejection naming the swallowed flag")
	}
}

// F8 — --del-remote used to delete a resolver-dependent set: the
// whole box under Gradle, only the reachable closure under Maven.
// The deletion set is now computed from the config roots + box keys
// directly (same rule for both resolvers): roots by
// group:artifact:version, plus whatever the box records as reachable
// from them via Dependencies edges.

func TestDeleteRemoteDepsGradleKeepsUnrelated(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: DelTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	if lib.ExtensionDepsBox == nil {
		t.Fatal("ExtensionDepsBox is nil in a project dir")
	}
	// A Gradle-stored AAR (g:a:aar:v key) plus an unrelated entry:
	// the old Gradle branch deleted both.
	projectArt := resolver.Artifact{Coordinate: "androidx.appcompat:appcompat:aar:1.7.0", Scope: resolver.ScopeCompile, Packaging: "aar"}
	otherArt := resolver.Artifact{Coordinate: "com.other:other:2.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		projectArt.Coordinate: projectArt,
		otherArt.Coordinate:   otherArt,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"androidx.appcompat:appcompat:1.7.0"}
	cfg.Resolver = "gradle"
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.deleteRemoteDeps(cfg); code != 0 {
		t.Fatalf("deleteRemoteDeps returned %d", code)
	}
	if art, _ := lib.ExtensionDepsBox.Get(projectArt.Coordinate); art != nil {
		t.Fatalf("project dependency %s still in the box after --del-remote", projectArt.Coordinate)
	}
	if art, _ := lib.ExtensionDepsBox.Get(otherArt.Coordinate); art == nil {
		t.Fatalf("unrelated dependency %s was removed by --del-remote under Gradle", otherArt.Coordinate)
	}
}

func TestDeleteRemoteDepsRemovesTransitiveClosure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: DelTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	if lib.ExtensionDepsBox == nil {
		t.Fatal("ExtensionDepsBox is nil in a project dir")
	}
	projectArt := resolver.Artifact{Coordinate: "com.example:demo:1.0", Scope: resolver.ScopeCompile, Packaging: "jar", Dependencies: []string{"com.example:trans:1.0"}}
	transArt := resolver.Artifact{Coordinate: "com.example:trans:1.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	otherArt := resolver.Artifact{Coordinate: "com.other:other:2.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		projectArt.Coordinate: projectArt,
		transArt.Coordinate:   transArt,
		otherArt.Coordinate:   otherArt,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{projectArt.Coordinate}
	cfg.Resolver = "maven"
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.deleteRemoteDeps(cfg); code != 0 {
		t.Fatalf("deleteRemoteDeps returned %d", code)
	}
	if art, _ := lib.ExtensionDepsBox.Get(transArt.Coordinate); art != nil {
		t.Fatalf("transitive dependency %s still in the box after --del-remote", transArt.Coordinate)
	}
	if art, _ := lib.ExtensionDepsBox.Get(otherArt.Coordinate); art == nil {
		t.Fatalf("unrelated dependency %s was removed by --del-remote", otherArt.Coordinate)
	}
}

// TestEnsureKotlinDevDepsWithoutLocalTools (A-P2-10): on an install
// without the own tool jars (fresh install — no processor/desugar
// jar, so hasLocalTools is false), a Kotlin project must still have
// its stdlib and reflect queued for fetching. The old call site
// gated the whole block on hasLocalTools, so the sync reported
// complete and the build failed later on the missing stdlib.
func TestEnsureKotlinDevDepsWithoutLocalTools(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if lib.HasLocalKotlin(utils.DefaultKtVersion) {
		t.Fatalf("fresh temp install unexpectedly has local Kotlin %s — the test needs hasLocalTools false", utils.DefaultKtVersion)
	}
	dc := &DepsCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	cfg := &config.Config{}
	cfg.Kotlin.Enabled = true
	ai2ProvidedToFetch := make(map[resolver.Scope][]string)
	toolsToFetch := make(map[resolver.Scope][]string)
	dc.ensureKotlinDevDeps(cfg, utils.DefaultKtVersion, nil, nil, ai2ProvidedToFetch, toolsToFetch)
	contains := func(list []string, want string) bool {
		for _, c := range list {
			if c == want {
				return true
			}
		}
		return false
	}
	ktVer := utils.DefaultKtVersion
	if !contains(ai2ProvidedToFetch[resolver.ScopeCompile], "org.jetbrains.kotlin:kotlin-stdlib:"+ktVer) {
		t.Fatalf("stdlib not queued for the provided box: %v", ai2ProvidedToFetch)
	}
	for _, want := range []string{
		"org.jetbrains.kotlin:kotlin-reflect:" + ktVer,
		"org.jetbrains.kotlin:kotlin-compiler-embeddable:" + ktVer,
		"org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:" + ktVer,
	} {
		if !contains(toolsToFetch[resolver.ScopeCompile], want) {
			t.Fatalf("%s not queued for the build box: %v", want, toolsToFetch)
		}
	}
	// Control: Kotlin disabled queues nothing.
	cfg.Kotlin.Enabled = false
	emptyProvided := make(map[resolver.Scope][]string)
	emptyTools := make(map[resolver.Scope][]string)
	dc.ensureKotlinDevDeps(cfg, ktVer, nil, nil, emptyProvided, emptyTools)
	if len(emptyProvided) != 0 || len(emptyTools) != 0 {
		t.Fatalf("Kotlin disabled but coords were queued: %v %v", emptyProvided, emptyTools)
	}
	// Control: a stdlib already cached on disk is not re-queued.
	cfg.Kotlin.Enabled = true
	stdlibJar := filepath.Join(dir, "kotlin-stdlib.jar")
	if err := os.WriteFile(stdlibJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	provided := []resolver.Artifact{{Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:" + ktVer, ArtifactFile: stdlibJar}}
	cachedProvided := make(map[resolver.Scope][]string)
	cachedTools := make(map[resolver.Scope][]string)
	dc.ensureKotlinDevDeps(cfg, ktVer, nil, provided, cachedProvided, cachedTools)
	if contains(cachedProvided[resolver.ScopeCompile], "org.jetbrains.kotlin:kotlin-stdlib:"+ktVer) {
		t.Fatalf("already-cached stdlib was queued again: %v", cachedProvided)
	}
}

// TestEnsureXtendDevDepsWithoutLocalTools (NEW-10): on an install
// without the own tool jars (fresh install — no processor/desugar
// jar, so hasLocalTools is false) and without the bundled AixfyXtend
// driver jar, an Xtend project must still have the Xtend batch
// compiler queued for fetching. The old call site gated the whole
// block on hasLocalTools, mirroring the Kotlin gate A-P2-10
// removed; toolsCoord already queues the same coordinate on a
// fresh install, and this helper keeps the decision ungated so the
// two sites cannot drift apart again.
func TestEnsureXtendDevDepsWithoutLocalTools(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AixfyXtendJar(); err == nil {
		t.Fatalf("fresh temp install unexpectedly has a bundled AixfyXtend jar — the test needs it absent")
	}
	dc := &DepsCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	cfg := &config.Config{}
	cfg.Xtend = true
	contains := func(list []string, want string) bool {
		for _, c := range list {
			if c == want {
				return true
			}
		}
		return false
	}
	toolsToFetch := make(map[resolver.Scope][]string)
	dc.ensureXtendDevDeps(cfg, nil, toolsToFetch)
	if !contains(toolsToFetch[resolver.ScopeCompile], services.XtendCoreCoord) {
		t.Fatalf("Xtend compiler not queued for the build box: %v", toolsToFetch)
	}
	// Control: Xtend disabled queues nothing.
	cfg.Xtend = false
	emptyTools := make(map[resolver.Scope][]string)
	dc.ensureXtendDevDeps(cfg, nil, emptyTools)
	if len(emptyTools) != 0 {
		t.Fatalf("Xtend disabled but coords were queued: %v", emptyTools)
	}
	// Control: a compiler already cached on disk is not re-queued.
	cfg.Xtend = true
	xtendJar := filepath.Join(dir, "org.eclipse.xtend.core-2.38.0.jar")
	if err := os.WriteFile(xtendJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	buildList := []resolver.Artifact{{Coordinate: services.XtendCoreCoord, ArtifactFile: xtendJar}}
	cachedTools := make(map[resolver.Scope][]string)
	dc.ensureXtendDevDeps(cfg, buildList, cachedTools)
	if contains(cachedTools[resolver.ScopeCompile], services.XtendCoreCoord) {
		t.Fatalf("already-cached Xtend compiler was queued again: %v", cachedTools)
	}
	// A box entry whose file is gone is re-queued.
	missingTools := make(map[resolver.Scope][]string)
	dc.ensureXtendDevDeps(cfg, []resolver.Artifact{{Coordinate: services.XtendCoreCoord, ArtifactFile: filepath.Join(dir, "gone.jar")}}, missingTools)
	if !contains(missingTools[resolver.ScopeCompile], services.XtendCoreCoord) {
		t.Fatalf("Xtend compiler with a missing file was not re-queued: %v", missingTools)
	}
}

// TestCollectEditorJarsWarnsOnClassesJarError (A-P2-11): a
// dependency whose classes jar cannot be resolved must be warned
// about, not silently dropped from the editor files. A "pom"
// artifact carries no classes and is still skipped silently.
func TestCollectEditorJarsWarnsOnClassesJarError(t *testing.T) {
	// B8R3-01: the healthy jar must really exist on disk now —
	// a missing binary jar is a stale box entry and is skipped
	// (warned) instead of landing in the editor files.
	jarPath := filepath.Join(t.TempDir(), "foo-1.0.jar")
	if err := os.WriteFile(jarPath, []byte("fake jar"), 0644); err != nil {
		t.Fatal(err)
	}
	// B8R4-02: the sources jar must exist on disk too — the
	// refresh writers stat it the way create does, so a fixture
	// sources jar that was never written is skipped, not mapped.
	srcPath := filepath.Join(t.TempDir(), "foo-1.0-sources.jar")
	if err := os.WriteFile(srcPath, []byte("fake sources jar"), 0644); err != nil {
		t.Fatal(err)
	}
	jar := resolver.Artifact{Coordinate: "com.example:foo:1.0", ArtifactFile: jarPath, Packaging: "jar", SourcesJar: srcPath}
	pom := resolver.Artifact{Coordinate: "com.example:bom:1.0", ArtifactFile: "/tmp/bom-1.0.pom", Packaging: "pom"}
	weird := resolver.Artifact{Coordinate: "com.example:weird:1.0", ArtifactFile: "/tmp/weird-1.0.bundle", Packaging: "bundle"}
	var warned []string
	classes, sources := collectEditorJars([]resolver.Artifact{pom, weird}, []resolver.Artifact{jar}, func(msg string) { warned = append(warned, msg) })
	if len(classes) != 1 || classes[0] != filepath.ToSlash(jarPath) {
		t.Fatalf("classes = %v, want [%s]", classes, jarPath)
	}
	if sources[filepath.ToSlash(jarPath)] != filepath.ToSlash(srcPath) {
		t.Fatalf("sources = %v, want the foo sources jar mapped", sources)
	}
	if len(warned) != 1 {
		t.Fatalf("warnings = %v, want exactly one (for the bundle artifact, not the pom)", warned)
	}
	if !strings.Contains(warned[0], "com.example:weird:1.0") {
		t.Fatalf("warning %q does not name the skipped artifact", warned[0])
	}
	// A nil warn callback must not panic.
	if _, _ = collectEditorJars([]resolver.Artifact{weird}, nil, nil); true {
		// no assertion beyond surviving the call
	}
}

// S15 — boxHasCoordWithTriples must agree with boxHasCoord on
// every shape: exact key, Gradle-stored AAR key, and the legacy
// mangled key that must NOT match.
func TestBoxHasCoordWithTriplesMatchesBoxHasCoord(t *testing.T) {
	dir := t.TempDir()
	box, err := resolver.OpenCacheBox(dir, "deps")
	if err != nil {
		t.Fatal(err)
	}
	if err := box.PutAll(map[string]resolver.Artifact{
		"androidx.appcompat:appcompat:aar:1.7.0": {Coordinate: "androidx.appcompat:appcompat:aar:1.7.0", Packaging: "aar"},
		"com.example:demo:1.0":                   {Coordinate: "com.example:demo:1.0", Packaging: "jar"},
		"androidx.appcompat:appcompat:1.7.0:aar": {Coordinate: "androidx.appcompat:appcompat:1.7.0:aar", Packaging: "1.7.0"},
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	dc := &DepsCommand{lgr: services.NewLogger()}
	triples := dc.boxCoordTriples(box)
	cases := []struct {
		coord string
		want  bool
	}{
		{"androidx.appcompat:appcompat:1.7.0", true},
		{"androidx.appcompat:appcompat:aar:1.7.0", true},
		{"com.example:demo:1.0", true},
		{"com.example:missing:1.0", false},
	}
	for _, tc := range cases {
		if got := dc.boxHasCoord(box, tc.coord); got != tc.want {
			t.Fatalf("boxHasCoord(%q) = %v, want %v", tc.coord, got, tc.want)
		}
		if got := dc.boxHasCoordWithTriples(box, tc.coord, triples); got != tc.want {
			t.Fatalf("boxHasCoordWithTriples(%q) = %v, want %v", tc.coord, got, tc.want)
		}
	}
}
