package resolver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R2-R9: the requested packaging was never reconciled with the
// POM's packaging — g:a:aar:1.0 for a jar module silently came
// back as a plain jar and merged as one (and g:a:jar:1.0 for an
// aar module silently came back as the aar). The fix fails loudly
// when the request EXPLICITLY names a packaging that differs from
// the POM's; a bare g:a:v names no packaging and must keep
// resolving (most AAR modules are requested that way).
func pomDocPackaging(g, a, v, packaging, inner string) string {
	return `<project><modelVersion>4.0.0</modelVersion><groupId>` + g + `</groupId><artifactId>` + a + `</artifactId><version>` + v + `</version><packaging>` + packaging + `</packaging>` + inner + `</project>`
}

func TestPackagingMismatchAarRequestedForJarModule(t *testing.T) {
	local := NewLocalRepository(t.TempDir(), "test")
	writeFixPom(t, local, "com.example:lib:1.0", pomDocPackaging("com.example", "lib", "1.0", "jar", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	_, err := ar.ResolveArtifact("com.example:lib:aar:1.0", ScopeCompile, nil)
	if err == nil {
		t.Fatalf("expected an error requesting aar for a jar module, got none")
	}
	if !strings.Contains(err.Error(), "aar") || !strings.Contains(err.Error(), "jar") {
		t.Fatalf("error should name both packagings, got: %v", err)
	}
}

func TestPackagingMismatchJarRequestedForAarModule(t *testing.T) {
	local := NewLocalRepository(t.TempDir(), "test")
	writeFixPom(t, local, "com.example:lib:1.0", pomDocPackaging("com.example", "lib", "1.0", "aar", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	_, err := ar.ResolveArtifact("com.example:lib:jar:1.0", ScopeCompile, nil)
	if err == nil {
		t.Fatalf("expected an error requesting jar for an aar module, got none")
	}
}

func TestPackagingBareCoordinateResolvesAarModule(t *testing.T) {
	local := NewLocalRepository(t.TempDir(), "test")
	writeFixPom(t, local, "com.example:lib:1.0", pomDocPackaging("com.example", "lib", "1.0", "aar", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("bare coordinate for an aar module must resolve: %v", err)
	}
	if len(arts) == 0 || arts[0].Packaging != "aar" {
		t.Fatalf("expected the aar artifact, got %+v", arts)
	}
}

func TestPackagingMatchingExplicitResolves(t *testing.T) {
	for _, tc := range []struct{ packaging, coord string }{
		{"aar", "com.example:lib:aar:1.0"},
		{"jar", "com.example:lib:jar:1.0"},
	} {
		local := NewLocalRepository(t.TempDir(), "test")
		writeFixPom(t, local, "com.example:lib:1.0", pomDocPackaging("com.example", "lib", "1.0", tc.packaging, ""))
		ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
		arts, err := ar.ResolveArtifact(tc.coord, ScopeCompile, nil)
		if err != nil {
			t.Fatalf("matching explicit packaging %s must resolve: %v", tc.coord, err)
		}
		if len(arts) == 0 || arts[0].Packaging != tc.packaging {
			t.Fatalf("expected packaging %s, got %+v", tc.packaging, arts)
		}
	}
}

func TestPackagingExplicitJarWithRangeForAarModule(t *testing.T) {
	// An explicit :jar: must still fail even when a version range
	// re-serialises the coordinate (String() drops ":jar:") before
	// the packaging check runs.
	dir := t.TempDir()
	local := NewLocalRepository(dir, "test")
	writeFixPom(t, local, "com.example:lib:1.0", pomDocPackaging("com.example", "lib", "1.0", "aar", ""))
	if err := os.MkdirAll(filepath.Join(dir, "com", "example", "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "com", "example", "lib", "maven-metadata.xml"), []byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`), 0644); err != nil {
		t.Fatal(err)
	}
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	_, err := ar.ResolveArtifact("com.example:lib:jar:[1.0,2.0)", ScopeCompile, nil)
	if err == nil {
		t.Fatalf("expected an error requesting jar (with a range) for an aar module, got none")
	}
}
