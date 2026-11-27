package resolver

import (
	"strings"
	"testing"
)

// D-P2-33: ParseDependencyScope treated an unknown scope as
// compile — Maven rejects unknown scopes, so a typo like
// "compil" built a closure Maven itself would refuse, and the
// typo stayed invisible until the app build failed elsewhere.

func TestParseDependencyScopeKnown(t *testing.T) {
	cases := map[string]DependencyScope{
		"":         ScopeCompileMediated,
		"compile":  ScopeCompileMediated,
		"COMPILE":  ScopeCompileMediated,
		"runtime":  ScopeRuntimeMediated,
		"provided": ScopeProvidedMediated,
		"test":     ScopeTestMediated,
		"system":   ScopeSystemMediated,
		"import":   ScopeImportMediated,
	}
	for in, want := range cases {
		got, err := ParseDependencyScope(in)
		if err != nil {
			t.Errorf("ParseDependencyScope(%q) errored: %v", in, err)
		} else if got != want {
			t.Errorf("ParseDependencyScope(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseDependencyScopeUnknown(t *testing.T) {
	for _, in := range []string{"compil", "tests", "bogus", "compile-time"} {
		if _, err := ParseDependencyScope(in); err == nil {
			t.Errorf("ParseDependencyScope(%q) = no error, want a loud rejection", in)
		} else if !strings.Contains(err.Error(), in) {
			t.Errorf("ParseDependencyScope(%q) error %q does not name the bad scope", in, err.Error())
		}
	}
}

func TestParsePomUnknownScopeFailsLoudly(t *testing.T) {
	pomXML := `<project>
		<modelVersion>4.0.0</modelVersion>
		<groupId>com.example</groupId><artifactId>app</artifactId><version>1.0</version>
		<dependencies><dependency>
			<groupId>com.example</groupId><artifactId>lib</artifactId>
			<version>1.0</version><scope>compil</scope>
		</dependency></dependencies>
	</project>`
	_, err := ParsePom([]byte(pomXML))
	if err == nil {
		t.Fatal("a POM with scope \"compil\" parsed without an error")
	}
	if !strings.Contains(err.Error(), "compil") || !strings.Contains(err.Error(), "com.example:lib") {
		t.Fatalf("error %q must name the bad scope and the dependency", err.Error())
	}

	// The valid scopes still parse, and an absent scope still
	// means compile.
	goodXML := `<project>
		<modelVersion>4.0.0</modelVersion>
		<groupId>com.example</groupId><artifactId>app</artifactId><version>1.0</version>
		<dependencies>
			<dependency><groupId>com.example</groupId><artifactId>a</artifactId><version>1.0</version><scope>provided</scope></dependency>
			<dependency><groupId>com.example</groupId><artifactId>b</artifactId><version>1.0</version></dependency>
		</dependencies>
	</project>`
	pom, err := ParsePom([]byte(goodXML))
	if err != nil {
		t.Fatalf("valid scopes must still parse: %v", err)
	}
	if pom.Dependencies[0].Scope != ScopeProvidedMediated {
		t.Errorf("provided scope parsed as %q", pom.Dependencies[0].Scope)
	}
	if pom.Dependencies[1].Scope != ScopeCompileMediated {
		t.Errorf("absent scope parsed as %q, want compile", pom.Dependencies[1].Scope)
	}
}
