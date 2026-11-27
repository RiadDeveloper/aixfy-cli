package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// D-P2-16: ${java.version} did not resolve — there was no
// `java -version` probe, so a JAVA_HOME without digits (or no
// JAVA_HOME at all) left the version unknown.

func TestParseJavaVersionOutput(t *testing.T) {
	cases := []struct{ in, want string }{
		{`openjdk version "17.0.21" 2026-10-20` + "\nOpenJDK Runtime Environment Temurin-17.0.21+9", "17.0.21"},
		{`java version "1.8.0_392"` + "\nJava(TM) SE Runtime Environment", "1.8.0_392"},
		{`openjdk version "21.0.1" 2023-10-17`, "21.0.1"},
		// No quoted form: first dotted-number token wins.
		{`java 17.0.21 something`, "17.0.21"},
		{`nothing version-like here`, ""},
		{``, ""},
	}
	for _, c := range cases {
		if got := parseJavaVersionOutput(c.in); got != c.want {
			t.Errorf("parseJavaVersionOutput(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestJdkVersionForActivationProbesJava(t *testing.T) {
	t.Setenv("JAVA_VERSION", "")
	// A JAVA_HOME with no digits and no bin/java in it: the
	// directory-name parse fails, so the probe must answer. (The
	// temp dir itself carries digits in its name, so use a
	// digit-less "jdk" leaf — only the last segment is parsed.)
	home := filepath.Join(t.TempDir(), "jdk")
	if err := os.MkdirAll(home, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", home)
	// Make sure a java is on PATH for the probe (the sandbox JDK).
	if dir := filepath.Join(os.Getenv("HOME"), "workspace", "tools", "jdk-17", "bin"); fileExists(dir) {
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	got := jdkVersionForActivation()
	if got == "" {
		t.Fatal("jdkVersionForActivation with digit-less JAVA_HOME returned empty — the probe did not resolve java.version")
	}
	if got[0] < '0' || got[0] > '9' {
		t.Fatalf("jdkVersionForActivation = %q, want a version number", got)
	}
	// And ${java.version} resolves through the system properties.
	props := NewJavaSystemProperties()
	if props.GetProperty("java.version") != got {
		t.Fatalf("java.version property = %q, want %q", props.GetProperty("java.version"), got)
	}
	// ... and through the interpolator, end to end.
	pi := NewPomInterpolator()
	pom := &Pom{GroupID: "g", ArtifactID: "app", Version: "1.0",
		Dependencies: []Dependency{{GroupID: "g", ArtifactID: "a", Version: "1.0-${java.version}"}}}
	eff := pi.Interpolate(pom, nil, nil, "")
	if want := "1.0-" + got; eff.Pom.Dependencies[0].Version != want {
		t.Fatalf("interpolated version = %q, want %q", eff.Pom.Dependencies[0].Version, want)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
