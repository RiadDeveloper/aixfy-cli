package resolver

import (
	"testing"
)

// DeduplicateVersions is tested on plain artifact graphs: no POMs,
// no repositories. Each test builds the graph the old resolver used
// to return (every version of every artifact) and asserts on the
// conflict-free set.

func testArt(coord string, deps ...string) Artifact {
	return Artifact{Coordinate: coord, Scope: ScopeCompile, Dependencies: deps}
}

func testArtScope(coord string, scope Scope, deps ...string) Artifact {
	return Artifact{Coordinate: coord, Scope: scope, Dependencies: deps}
}

func coordsOf(t *testing.T, arts []Artifact) map[string]bool {
	t.Helper()
	out := make(map[string]bool, len(arts))
	for _, a := range arts {
		if out[a.Coordinate] {
			t.Errorf("duplicate coordinate in result: %s", a.Coordinate)
		}
		out[a.Coordinate] = true
	}
	return out
}

func findArt(arts []Artifact, coord string) *Artifact {
	for i := range arts {
		if arts[i].Coordinate == coord {
			return &arts[i]
		}
	}
	return nil
}

func TestDeduplicateVersionsKeepsHighest(t *testing.T) {
	// app -> lib:1.0 (+ util:1.0, shared:1.0) and other:2.0 ->
	// lib:1.10.1 (+ util:2.0, shared:1.0). The old resolver shipped
	// both lib versions; the fix keeps 1.10.1, drops 1.0.0 and its
	// exclusive util:1.0, keeps the shared dep once, and rewrites
	// app's edge to the winner.
	in := []Artifact{
		testArt("com.example:app:1.0", "com.example:lib:1.0", "com.example:other:2.0"),
		testArt("com.example:lib:1.0", "com.example:util:1.0", "com.example:shared:1.0"),
		testArt("com.example:other:2.0", "com.example:lib:1.10.1", "com.example:shared:1.0"),
		testArt("com.example:lib:1.10.1", "com.example:util:2.0", "com.example:shared:1.0"),
		testArt("com.example:util:1.0"),
		testArt("com.example:util:2.0"),
		testArt("com.example:shared:1.0"),
	}
	out := DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	kept := coordsOf(t, out)
	for _, want := range []string{
		"com.example:app:1.0", "com.example:other:2.0",
		"com.example:lib:1.10.1", "com.example:util:2.0", "com.example:shared:1.0",
	} {
		if !kept[want] {
			t.Errorf("expected %s to be kept", want)
		}
	}
	for _, dropped := range []string{"com.example:lib:1.0", "com.example:util:1.0"} {
		if kept[dropped] {
			t.Errorf("expected %s to be dropped", dropped)
		}
	}
	app := findArt(out, "com.example:app:1.0")
	if app == nil {
		t.Fatal("app missing from result")
	}
	if len(app.Dependencies) != 2 || app.Dependencies[0] != "com.example:lib:1.10.1" || app.Dependencies[1] != "com.example:other:2.0" {
		t.Errorf("app edges not rewritten to winner: %v", app.Dependencies)
	}
}

func TestDeduplicateVersionsCoroutines(t *testing.T) {
	// The OneSignal case: firebase-common's BOM pins 1.6.4, OneSignal's
	// own POMs declare 1.7.3. Highest wins, so the build gets 1.7.3.
	in := []Artifact{
		testArt("com.example:app:1.0", "com.google.firebase:firebase-common:21.0.0", "com.onesignal:OneSignal:5.11.0"),
		testArt("com.google.firebase:firebase-common:21.0.0", "org.jetbrains.kotlinx:kotlinx-coroutines-core:1.6.4"),
		testArt("com.onesignal:OneSignal:5.11.0", "org.jetbrains.kotlinx:kotlinx-coroutines-core:1.7.3"),
		testArt("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.6.4"),
		testArt("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.7.3"),
	}
	out := DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	kept := coordsOf(t, out)
	if !kept["org.jetbrains.kotlinx:kotlinx-coroutines-core:1.7.3"] {
		t.Error("expected coroutines 1.7.3 to be kept")
	}
	if kept["org.jetbrains.kotlinx:kotlinx-coroutines-core:1.6.4"] {
		t.Error("expected coroutines 1.6.4 to be dropped")
	}
	fb := findArt(out, "com.google.firebase:firebase-common:21.0.0")
	if fb == nil || len(fb.Dependencies) != 1 || fb.Dependencies[0] != "org.jetbrains.kotlinx:kotlinx-coroutines-core:1.7.3" {
		t.Errorf("firebase-common edge not rewritten to 1.7.3: %v", fb)
	}
}

func TestDeduplicateVersionsAdMobCore(t *testing.T) {
	// The AdMob case: six androidx.core versions and two
	// play-services-basement versions collapse to one each.
	in := []Artifact{
		testArt("com.example:app:1.0",
			"androidx.core:core:1.0.0", "androidx.core:core:1.0.1",
			"androidx.core:core:1.1.0", "androidx.core:core:1.2.0",
			"androidx.core:core:1.6.0", "androidx.core:core:1.10.1",
			"com.google.android.gms:play-services-basement:18.0.0",
			"com.google.android.gms:play-services-basement:18.9.0"),
		testArt("androidx.core:core:1.0.0"),
		testArt("androidx.core:core:1.0.1"),
		testArt("androidx.core:core:1.1.0"),
		testArt("androidx.core:core:1.2.0"),
		testArt("androidx.core:core:1.6.0"),
		testArt("androidx.core:core:1.10.1"),
		testArt("com.google.android.gms:play-services-basement:18.0.0"),
		testArt("com.google.android.gms:play-services-basement:18.9.0"),
	}
	out := DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	kept := coordsOf(t, out)
	if len(out) != 3 {
		t.Fatalf("expected 3 artifacts (app + core 1.10.1 + basement 18.9.0), got %d: %v", len(out), kept)
	}
	if !kept["androidx.core:core:1.10.1"] || !kept["com.google.android.gms:play-services-basement:18.9.0"] {
		t.Errorf("expected newest versions kept, got %v", kept)
	}
}

func TestDeduplicateVersionsNoConflict(t *testing.T) {
	in := []Artifact{
		testArt("com.example:app:1.0", "com.example:lib:1.0"),
		testArt("com.example:lib:1.0"),
	}
	out := DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	if len(out) != 2 {
		t.Fatalf("expected unchanged set of 2, got %d", len(out))
	}
}

func TestDeduplicateVersionsClassifierSeparation(t *testing.T) {
	// Same group:artifact with different classifiers are different
	// conflicts and both survive.
	in := []Artifact{
		testArt("com.example:app:1.0", "com.example:lib:jar:1.0", "com.example:lib:jar:tests:1.0"),
		testArt("com.example:lib:jar:1.0"),
		testArt("com.example:lib:jar:tests:1.0"),
	}
	out := DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	if len(out) != 3 {
		t.Fatalf("expected both classifiers kept, got %d", len(out))
	}
}

func TestDeduplicateVersionsScopeTieBreak(t *testing.T) {
	// Same version in two scopes: the compile one wins so the
	// artifact stays on the compile classpath.
	in := []Artifact{
		testArtScope("com.example:lib:1.0", ScopeProvided),
		testArtScope("com.example:lib:1.0", ScopeCompile),
		testArt("com.example:app:1.0", "com.example:lib:1.0"),
	}
	out := DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	if len(out) != 2 {
		t.Fatalf("expected 2 artifacts, got %d", len(out))
	}
	lib := findArt(out, "com.example:lib:1.0")
	if lib == nil || lib.Scope != ScopeCompile {
		t.Errorf("expected compile-scope winner, got %+v", lib)
	}
}

func TestDeduplicateVersionsDropsOrphanWinner(t *testing.T) {
	// L:1.0 (via A) brings M:1.0; L:2.0 (via B) does not depend on M.
	// L:2.0 wins, so M:1.0 is orphaned: it is a winner of its own key
	// but nothing in the kept graph references it, so it is dropped.
	in := []Artifact{
		testArt("com.example:a:1.0", "com.example:l:1.0"),
		testArt("com.example:b:1.0", "com.example:l:2.0"),
		testArt("com.example:l:1.0", "com.example:m:1.0"),
		testArt("com.example:l:2.0"),
		testArt("com.example:m:1.0"),
	}
	out := DeduplicateVersions(in, []string{"com.example:a:1.0", "com.example:b:1.0"}, []string{"com.example:a:1.0", "com.example:b:1.0"})
	kept := coordsOf(t, out)
	if kept["com.example:m:1.0"] {
		t.Error("expected orphaned m:1.0 to be dropped")
	}
	if !kept["com.example:l:2.0"] {
		t.Error("expected l:2.0 to be kept")
	}
}

func TestDeduplicateVersionsEmptyRootsKeepsOrphans(t *testing.T) {
	// With no roots the closure seeds from every winner, so the
	// orphan winner from the previous test survives (weaker, but
	// never drops a root).
	in := []Artifact{
		testArt("com.example:a:1.0", "com.example:l:1.0"),
		testArt("com.example:b:1.0", "com.example:l:2.0"),
		testArt("com.example:l:1.0", "com.example:m:1.0"),
		testArt("com.example:l:2.0"),
		testArt("com.example:m:1.0"),
	}
	out := DeduplicateVersions(in, nil, nil)
	if findArt(out, "com.example:m:1.0") == nil {
		t.Error("expected m:1.0 to be kept when roots are unknown")
	}
}

func TestDeduplicateVersionsMissingEdgePreserved(t *testing.T) {
	// An edge to an artifact that is not in the input list is left
	// untouched (downstream skips it, as before).
	in := []Artifact{
		testArt("com.example:app:1.0", "com.example:ghost:1.0"),
	}
	out := DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	app := findArt(out, "com.example:app:1.0")
	if app == nil || len(app.Dependencies) != 1 || app.Dependencies[0] != "com.example:ghost:1.0" {
		t.Errorf("expected ghost edge preserved, got %+v", app)
	}
}

func TestDeduplicateVersionsUnparseableKept(t *testing.T) {
	in := []Artifact{
		testArt("not-a-coordinate"),
		testArt("com.example:app:1.0", "not-a-coordinate"),
	}
	out := DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	if findArt(out, "not-a-coordinate") == nil {
		t.Error("expected unparseable coordinate to be kept")
	}
}

// A root spelled without packaging (bare g:a:v, the aixfy.yml form)
// seeds the closure even when the resolved artifact is an AAR:
// the bare root parses with packaging "jar", so its conflict key
// (g:a:jar) matches no winner under g:a:aar, the seed lookup used
// to miss, and the whole closure came back empty — every
// dependency silently dropped (J12 AarRes, Phase 4: a Maven build
// with two AAR roots shipped a 4 KB .aix with "libraries": []).
func TestDeduplicateVersionsBareAarRoot(t *testing.T) {
	in := []Artifact{
		testArt("androidx.appcompat:appcompat:aar:1.6.1", "androidx.appcompat:appcompat-resources:aar:1.6.1", "androidx.core:core:aar:1.9.0"),
		testArt("androidx.appcompat:appcompat-resources:aar:1.6.1"),
		testArt("androidx.core:core:aar:1.9.0"),
		testArt("com.google.android.material:material:aar:1.9.0", "androidx.appcompat:appcompat:aar:1.6.1"),
	}
	out := DeduplicateVersions(in, []string{
		"androidx.appcompat:appcompat:1.6.1",
		"com.google.android.material:material:1.9.0",
	}, []string{
		"androidx.appcompat:appcompat:1.6.1",
		"com.google.android.material:material:1.9.0",
	})
	kept := coordsOf(t, out)
	for _, want := range []string{
		"androidx.appcompat:appcompat:aar:1.6.1",
		"androidx.appcompat:appcompat-resources:aar:1.6.1",
		"androidx.core:core:aar:1.9.0",
		"com.google.android.material:material:aar:1.9.0",
	} {
		if !kept[want] {
			t.Errorf("expected %s to be kept, got %v", want, kept)
		}
	}
}

// The triple fallback applies only to bare coordinates: an
// explicitly-packaged root must never be substituted with another
// packaging of the same g:a:v — jar and aar variants are distinct
// artifacts.
func TestDeduplicateVersionsExplicitPackagingNoSubstitution(t *testing.T) {
	in := []Artifact{
		testArt("com.example:lib:1.0"),
	}
	out := DeduplicateVersions(in, []string{"com.example:lib:aar:1.0"}, []string{"com.example:lib:aar:1.0"})
	if len(out) != 0 {
		t.Errorf("explicit aar root must not seed from a jar winner, got %v", coordsOf(t, out))
	}
}

func TestDeduplicateVersionsInputNotMutated(t *testing.T) {
	in := []Artifact{
		testArt("com.example:app:1.0", "com.example:lib:1.0"),
		testArt("com.example:lib:1.0"),
		testArt("com.example:lib:1.10.1"),
	}
	orig := in[0].Dependencies[0]
	_ = DeduplicateVersions(in, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	if in[0].Dependencies[0] != orig {
		t.Error("DeduplicateVersions mutated its input")
	}
}

func TestDeduplicateVersionsPomRootSeedsJvm(t *testing.T) {
	// C1 (audit 2026-11-23): the resolver's pom-root marker
	// (Packaging "pom", Dependencies = its transitives) is the
	// seed for a root that has no jar of its own, so the -jvm
	// artifact survives the closure. Without the marker the
	// flat list held -jvm with no incoming edge and it was
	// dropped here — while its transitive annotations:23.0.0
	// (reachable from the stdlib seed via a rewritten edge)
	// leaked in orphaned. The shape below is the KtCoroutines
	// sync: coroutines-core:1.8.0 (pom) -> -jvm -> annotations
	// 23.0.0, plus kotlin-stdlib:2.4.21 -> annotations 13.0.0.
	in := []Artifact{
		testArt("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0", "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0"),
		testArt("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0", "org.jetbrains:annotations:23.0.0"),
		testArt("org.jetbrains.kotlin:kotlin-stdlib:2.4.21", "org.jetbrains:annotations:13.0.0"),
		testArt("org.jetbrains:annotations:23.0.0"),
		testArt("org.jetbrains:annotations:13.0.0"),
	}
	in[0].Packaging = "pom"
	out := DeduplicateVersions(in, []string{
		"org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0",
		"org.jetbrains.kotlin:kotlin-stdlib:2.4.21",
	}, []string{
		"org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0",
		"org.jetbrains.kotlin:kotlin-stdlib:2.4.21",
	})
	kept := coordsOf(t, out)
	for _, want := range []string{
		"org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0",
		"org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0",
		"org.jetbrains.kotlin:kotlin-stdlib:2.4.21",
		"org.jetbrains:annotations:23.0.0",
	} {
		if !kept[want] {
			t.Errorf("expected %s to be kept", want)
		}
	}
	if kept["org.jetbrains:annotations:13.0.0"] {
		t.Error("expected losing annotations 13.0.0 to be dropped")
	}
}

// Final round (2026-11-23): when several non-jar winners share one
// triple, the triple fallback used to pick whichever the map
// iteration happened to visit first — the rewritten edge (and the
// BFS order) changed run to run. It must be deterministic: the
// plain aar winner wins the edge, and winnerFor returns matches
// sorted. (A jar winner never reaches the fallback: a bare
// coordinate's conflict key is g:a:jar, so the exact-key lookup
// matches it first.)
func TestFinalResolverTripleFallbackDeterministic(t *testing.T) {
	winner := map[string]Artifact{
		"com.example:lib:aar":       {Coordinate: "com.example:lib:aar:1.0", Scope: ScopeCompile},
		"com.example:lib:aar:tests": {Coordinate: "com.example:lib:aar:tests:1.0", Scope: ScopeCompile},
		"com.example:lib:pom":       {Coordinate: "com.example:lib:pom:1.0", Scope: ScopeCompile},
	}
	want := []string{
		"com.example:lib:aar:1.0",
		"com.example:lib:aar:tests:1.0",
		"com.example:lib:pom:1.0",
	}
	for run := 0; run < 50; run++ {
		got := winnerFor(winner, "com.example:lib:1.0")
		if len(got) != len(want) {
			t.Fatalf("run %d: winnerFor returned %d artifacts, want %d", run, len(got), len(want))
		}
		for i := range want {
			if got[i].Coordinate != want[i] {
				t.Fatalf("run %d: winnerFor[%d] = %q, want %q", run, i, got[i].Coordinate, want[i])
			}
		}
	}

	winnerCoord := map[string]string{
		"com.example:lib:aar":       "com.example:lib:aar:1.0",
		"com.example:lib:aar:tests": "com.example:lib:aar:tests:1.0",
		"com.example:lib:pom":       "com.example:lib:pom:1.0",
	}
	for run := 0; run < 50; run++ {
		got := rewriteDeps([]string{"com.example:lib:1.0"}, winnerCoord)
		if len(got) != 1 || got[0] != "com.example:lib:aar:1.0" {
			t.Fatalf("run %d: rewriteDeps = %q, want [com.example:lib:aar:1.0]", run, got)
		}
	}
}

// FP1-1 (2026-11-28): a provided winner reachable from a compile
// root must ship as compile — the merge loop only merges
// compile/runtime scope, so a provided winner was silently dropped
// and the app crashed at runtime with NoClassDefFoundError.
func TestDeduplicateVersionsProvidedWinnerPromotedByCompileRoot(t *testing.T) {
	// Compile root a:1.0 -> lib:1.0; provided root p:1.0 ->
	// lib:2.0. Highest version wins, but lib is reachable from
	// the compile root, so the winner must end up compile.
	in := []Artifact{
		testArtScope("com.example:a:1.0", ScopeCompile, "com.example:lib:1.0"),
		testArtScope("com.example:p:1.0", ScopeProvided, "com.example:lib:2.0"),
		testArtScope("com.example:lib:1.0", ScopeCompile),
		testArtScope("com.example:lib:2.0", ScopeProvided),
	}
	out := DeduplicateVersions(in, []string{"com.example:a:1.0", "com.example:p:1.0"}, []string{"com.example:a:1.0"})
	lib := findArt(out, "com.example:lib:2.0")
	if lib == nil {
		t.Fatal("expected lib:2.0 to be kept")
	}
	if lib.Scope != ScopeCompile {
		t.Errorf("lib winner scope = %q, want compile (reachable from compile root a:1.0)", lib.Scope)
	}
}

func TestDeduplicateVersionsProvidedOnlyStaysProvided(t *testing.T) {
	// Control: a library reachable only from provided roots stays
	// provided (the J14 invariant — it must never merge).
	in := []Artifact{
		testArtScope("com.example:p:1.0", ScopeProvided, "com.example:lib:2.0"),
		testArtScope("com.example:lib:2.0", ScopeProvided),
	}
	out := DeduplicateVersions(in, []string{"com.example:p:1.0"}, nil)
	lib := findArt(out, "com.example:lib:2.0")
	if lib == nil {
		t.Fatal("expected lib:2.0 to be kept")
	}
	if lib.Scope != ScopeProvided {
		t.Errorf("provided-only lib scope = %q, want provided", lib.Scope)
	}
}

func TestDeduplicateVersionsLoserScopeDoesNotPromote(t *testing.T) {
	// Exactness: the promotion follows the KEPT graph, not the
	// version group. lib:1.0 is compile-scoped, but its only
	// referrer is x:1.0 — a loser (x:2.0 wins and drops the lib
	// edge) — so the kept graph reaches lib:2.0 only from the
	// provided root p. A group-max rule would wrongly promote it.
	in := []Artifact{
		testArtScope("com.example:a:1.0", ScopeCompile, "com.example:x:1.0"),
		testArtScope("com.example:x:1.0", ScopeCompile, "com.example:lib:1.0"),
		testArtScope("com.example:p:1.0", ScopeProvided, "com.example:x:2.0", "com.example:lib:2.0"),
		testArtScope("com.example:x:2.0", ScopeProvided),
		testArtScope("com.example:lib:1.0", ScopeCompile),
		testArtScope("com.example:lib:2.0", ScopeProvided),
	}
	out := DeduplicateVersions(in, []string{"com.example:a:1.0", "com.example:p:1.0"}, []string{"com.example:a:1.0"})
	lib := findArt(out, "com.example:lib:2.0")
	if lib == nil {
		t.Fatal("expected lib:2.0 to be kept")
	}
	if lib.Scope != ScopeProvided {
		t.Errorf("lib winner scope = %q, want provided (kept graph reaches it only from provided root p:1.0)", lib.Scope)
	}
}

func TestDeduplicateVersionsRuntimeWinnerUntouched(t *testing.T) {
	// A runtime winner is already shippable: the promotion only
	// ever raises below-compile scope to compile, never churns
	// compile/runtime (a runtime winner must stay off the javac
	// classpath).
	in := []Artifact{
		testArtScope("com.example:a:1.0", ScopeCompile, "com.example:lib:1.0"),
		testArtScope("com.example:p:1.0", ScopeProvided, "com.example:lib:2.0"),
		testArtScope("com.example:lib:1.0", ScopeCompile),
		testArtScope("com.example:lib:2.0", ScopeRuntime),
	}
	out := DeduplicateVersions(in, []string{"com.example:a:1.0", "com.example:p:1.0"}, []string{"com.example:a:1.0"})
	lib := findArt(out, "com.example:lib:2.0")
	if lib == nil {
		t.Fatal("expected lib:2.0 to be kept")
	}
	if lib.Scope != ScopeRuntime {
		t.Errorf("lib winner scope = %q, want runtime (untouched)", lib.Scope)
	}
}
