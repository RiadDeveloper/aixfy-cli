package resolver

import "testing"

// D-P2-18: ClasspathJars used to silently drop a whole subtree when
// ClassesJar() errored on one artifact (it returned nil before
// recursing into that artifact's dependencies), so the build compiled
// against a partial classpath with no word about the missing jars.
// Now it still walks the failed artifact's dependencies (their jars
// are known and usable) and returns the error, so every caller can
// surface it instead of silently dropping the subtree.
func TestDP2_18_ClasspathJarsSurfacesError(t *testing.T) {
	root := &Artifact{Coordinate: "com.example:root:1.0", Packaging: "jar", ArtifactFile: "/tmp/root.jar", Dependencies: []string{"com.example:mid:1.0"}}
	// NEW-20: mid must be a genuinely bad packaging here, not
	// "pom" — a pom artifact is skipped by design now (no classes
	// to resolve), so it no longer produces an error to surface.
	mid := &Artifact{Coordinate: "com.example:mid:1.0", Packaging: "war", ArtifactFile: "/tmp/mid.war", Dependencies: []string{"com.example:leaf:1.0"}}
	leaf := &Artifact{Coordinate: "com.example:leaf:1.0", Packaging: "jar", ArtifactFile: "/tmp/leaf.jar"}
	idx := map[string]*Artifact{
		root.Coordinate: root,
		mid.Coordinate:  mid,
		leaf.Coordinate: leaf,
	}
	jars, err := root.ClasspathJars(idx)
	if err == nil {
		t.Fatalf("ClasspathJars must surface the ClassesJar() error for %s, got nil", mid.Coordinate)
	}
	// The failed artifact's own jar is unknown, but the healthy
	// jars around it — the root and the leaf below the failure —
	// must still be there: no silent subtree drop.
	want := map[string]bool{"/tmp/root.jar": true, "/tmp/leaf.jar": true}
	if len(jars) != len(want) {
		t.Fatalf("ClasspathJars = %v, want exactly %v (err: %v)", jars, want, err)
	}
	for _, j := range jars {
		if !want[j] {
			t.Fatalf("ClasspathJars = %v, want exactly %v (err: %v)", jars, want, err)
		}
	}
	// A healthy tree still returns no error.
	healthy, err := leaf.ClasspathJars(idx)
	if err != nil {
		t.Fatalf("healthy ClasspathJars returned error: %v", err)
	}
	if len(healthy) != 1 || healthy[0] != "/tmp/leaf.jar" {
		t.Fatalf("healthy ClasspathJars = %v, want [/tmp/leaf.jar]", healthy)
	}
}
