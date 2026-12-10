package resolver

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// OnPomResolved fires once per graph node, in walk order: the
// root first, then each transitive dependency as its POM is
// resolved. A second resolve of the same root fires nothing —
// the memoised graph is reused, so the count is distinct nodes
// per run.
func TestOnPomResolvedFiresPerGraphNode(t *testing.T) {
	libPom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version><packaging>jar</packaging><dependencies><dependency><groupId>com.example</groupId><artifactId>dep</artifactId><version>1.0</version></dependency></dependencies></project>`
	depPom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>dep</artifactId><version>1.0</version><packaging>jar</packaging></project>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "lib-1.0.pom"):
			w.Write([]byte(libPom))
		case strings.HasSuffix(r.URL.Path, "dep-1.0.pom"):
			w.Write([]byte(depPom))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	ar := NewArtifactResolver([]string{srv.URL})
	var mu sync.Mutex
	var resolved []string
	ar.OnPomResolved = func(coord string) {
		mu.Lock()
		defer mu.Unlock()
		resolved = append(resolved, coord)
	}
	arts, err := ar.ResolveArtifact("com.example:lib:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("ResolveArtifact returned error: %v", err)
	}
	if len(arts) == 0 {
		t.Fatal("ResolveArtifact returned no artifacts")
	}
	mu.Lock()
	got := append([]string(nil), resolved...)
	mu.Unlock()
	want := []string{"com.example:lib:1.0", "com.example:dep:1.0"}
	if !slices.Equal(got, want) {
		t.Fatalf("OnPomResolved fired %v, want %v", got, want)
	}

	// Resolving the same root again fires nothing.
	if _, err := ar.ResolveArtifact("com.example:lib:1.0", ScopeCompile, nil); err != nil {
		t.Fatalf("second ResolveArtifact returned error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(resolved) != len(want) {
		t.Fatalf("second resolve fired %d more events, want none (total %v)", len(resolved)-len(want), resolved)
	}
}
