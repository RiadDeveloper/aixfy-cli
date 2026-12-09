package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// Item 10 (next round): guava-parent's <jdk> profiles
// (javadocs-jdk11-12, open-jre-modules, javac-for-jvm18plus) must
// never warn "no JDK version known" — the commands layer pins the
// JDK version it already runs with, so activation evaluates
// instead of warning. On the phone the env/probe chain is empty
// (digit-less ".../jdk" home, no JAVA_HOME, no `java` on PATH),
// so without the pin the warning fires on every build.

func TestKnownJDKVersionWinsOverEnvAndProbe(t *testing.T) {
	// Hostile env: JAVA_VERSION claims 99, JAVA_HOME is a
	// digit-less "jdk" dir like the phone's bundled JDK.
	t.Setenv("JAVA_VERSION", "99")
	home := filepath.Join(t.TempDir(), "jdk")
	if err := os.MkdirAll(home, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", home)

	SetKnownJDKVersion("17.0.21")
	defer SetKnownJDKVersion("")
	if got := jdkVersionForActivation(); got != "17.0.21" {
		t.Fatalf("jdkVersionForActivation with pinned version = %q, want 17.0.21", got)
	}
	// And ${java.version} resolves to the pinned version too.
	if got := NewJavaSystemProperties().GetProperty("java.version"); got != "17.0.21" {
		t.Fatalf("java.version property with pinned version = %q, want 17.0.21", got)
	}
}

func TestKnownJDKVersionSuppressesProfileWarning(t *testing.T) {
	// A guava-parent-shaped POM: one profile for old JDKs, one
	// for JDK 18+, one matching JDK 17.
	pom := &Pom{GroupID: "com.google.guava", ArtifactID: "guava-parent", Version: "33.0.0",
		Profiles: []Profile{
			{ID: "javadocs-jdk11-12", Activation: &ProfileActivation{JDK: "[11,12]"},
				Dependencies: []Dependency{{GroupID: "g", ArtifactID: "old-javadoc-dep", Version: "1"}}},
			{ID: "javac-for-jvm18plus", Activation: &ProfileActivation{JDK: "[18,)"},
				Dependencies: []Dependency{{GroupID: "g", ArtifactID: "new-javac-dep", Version: "1"}}},
			{ID: "jdk17-profile", Activation: &ProfileActivation{JDK: "[17,21)"},
				Dependencies: []Dependency{{GroupID: "g", ArtifactID: "jdk17-dep", Version: "1"}}},
		}}
	SetKnownJDKVersion("17.0.21")
	defer SetKnownJDKVersion("")
	pom.applyActivatedProfiles("")
	for _, w := range pom.ParseWarnings {
		t.Errorf("pinned JDK version still warned: %q", w)
	}
	// The [17,21) profile activates (its dep merges in); the
	// other two stay inactive — silently, like Maven.
	if !hasDependency(pom.Dependencies, Dependency{GroupID: "g", ArtifactID: "jdk17-dep", Version: "1"}) {
		t.Error("jdk17 profile did not activate with pinned version 17.0.21")
	}
	for _, unwanted := range []string{"old-javadoc-dep", "new-javac-dep"} {
		if hasDependency(pom.Dependencies, Dependency{GroupID: "g", ArtifactID: unwanted, Version: "1"}) {
			t.Errorf("profile for %s activated with pinned version 17.0.21, want inactive", unwanted)
		}
	}
}

func TestSetKnownJDKVersionTrimsAndClears(t *testing.T) {
	SetKnownJDKVersion("  17.0.21  ")
	if got := KnownJDKVersion(); got != "17.0.21" {
		t.Fatalf("KnownJDKVersion = %q, want 17.0.21", got)
	}
	SetKnownJDKVersion("")
	if got := KnownJDKVersion(); got != "" {
		t.Fatalf("KnownJDKVersion after clear = %q, want empty", got)
	}
	// A cleared pin falls back to the env/probe chain instead of
	// sticking: with JAVA_VERSION set, the env value answers.
	t.Setenv("JAVA_VERSION", "21.0.1")
	if got := jdkVersionForActivation(); got != "21.0.1" {
		t.Fatalf("jdkVersionForActivation after clear = %q, want 21.0.1", got)
	}
}
