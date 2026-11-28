package resolver

import "testing"

// NEW-20 (final-phase regression, FIMP-1): the strict compile
// classpath fails the build on any ClasspathJars error, but a
// pom-packaged artifact has no classes by design —
// Kotlin-multiplatform root artifacts (kotlinx-coroutines-core,
// atomicfu) declare <packaging>pom</packaging> and the real
// classes ship in the -jvm variant, which is also in the closure.
// Pre-FIMP-1 the build warned and skipped the pom artifact
// (correct — nothing is missing); post-FIMP-1 AdMob and OneSignal
// failed loudly on exactly this shape. ClasspathJars must skip a
// pom artifact (same field check as collectEditorJars' C1 pom
// marker) while still failing loudly on every other ClassesJar
// error.
func TestNEW20_ClasspathJarsSkipsPomArtifact(t *testing.T) {
	root := &Artifact{Coordinate: "com.example:root:1.0", Packaging: "jar", ArtifactFile: "/tmp/root.jar", Dependencies: []string{"org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0"}}
	// The pom root: ArtifactFile points at the .pom, exactly like
	// the real AdMob deps.json entry.
	pom := &Artifact{Coordinate: "org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0", Packaging: "pom", ArtifactFile: "/tmp/kotlinx-coroutines-core-1.8.0.pom", Dependencies: []string{"org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0"}}
	jvm := &Artifact{Coordinate: "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0", Packaging: "jar", ArtifactFile: "/tmp/kotlinx-coroutines-core-jvm-1.8.0.jar"}
	idx := map[string]*Artifact{
		root.Coordinate: root,
		pom.Coordinate:  pom,
		jvm.Coordinate:  jvm,
	}
	jars, err := root.ClasspathJars(idx)
	if err != nil {
		t.Fatalf("ClasspathJars must not fail on a pom-packaged artifact, got: %v", err)
	}
	// The pom root contributes no jar, but the -jvm variant below
	// it still lands on the classpath.
	want := map[string]bool{"/tmp/root.jar": true, "/tmp/kotlinx-coroutines-core-jvm-1.8.0.jar": true}
	if len(jars) != len(want) {
		t.Fatalf("ClasspathJars = %v, want exactly %v", jars, want)
	}
	for _, j := range jars {
		if !want[j] {
			t.Fatalf("ClasspathJars = %v, want exactly %v", jars, want)
		}
	}
}

// The boundary: a non-pom artifact whose ClassesJar fails must
// STILL surface the error — NEW-20 only exempts packaging "pom".
func TestNEW20_ClasspathJarsStillFailsNonPom(t *testing.T) {
	root := &Artifact{Coordinate: "com.example:root:1.0", Packaging: "jar", ArtifactFile: "/tmp/root.jar", Dependencies: []string{"com.example:bad:1.0"}}
	bad := &Artifact{Coordinate: "com.example:bad:1.0", Packaging: "war", ArtifactFile: "/tmp/bad.war"}
	idx := map[string]*Artifact{
		root.Coordinate: root,
		bad.Coordinate:  bad,
	}
	jars, err := root.ClasspathJars(idx)
	if err == nil {
		t.Fatalf("ClasspathJars must still fail on a non-pom packaging error, got jars %v", jars)
	}
	if len(jars) != 1 || jars[0] != "/tmp/root.jar" {
		t.Fatalf("ClasspathJars = %v, want [/tmp/root.jar] alongside the error", jars)
	}
}
