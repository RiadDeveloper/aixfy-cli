package commands

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
)

func TestHealMissingLocalDepFromGoogleMaven(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/com/google/mlkit/translate/17.0.3/translate-17.0.3.aar" {
			w.Write([]byte("PK\x03\x04fake-aar"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	oldG, oldS := googleMavenBase, mavenSearchBase
	googleMavenBase, mavenSearchBase = srv.URL, srv.URL+"/none"
	defer func() { googleMavenBase, mavenSearchBase = oldG, oldS }()

	fs := setupC4Project(t, nil)
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"translate-17.0.3.aar"}
	var warnings []string
	if err := checkLocalDeps(fs, cfg, func(m string) { warnings = append(warnings, m) }); err != nil {
		t.Fatalf("checkLocalDeps: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(fs.LocalDepsDir(), "translate-17.0.3.aar"))
	if err != nil || !strings.HasPrefix(string(data), "PK") {
		t.Fatalf("healed file missing/bad: %v %q", err, data)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "com.google.mlkit:translate:17.0.3") {
		t.Fatalf("warnings = %v", warnings)
	}
}

func TestHealMissingLocalDepNoMatchErrorsClearly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	oldG, oldS := googleMavenBase, mavenSearchBase
	googleMavenBase, mavenSearchBase = srv.URL, srv.URL
	defer func() { googleMavenBase, mavenSearchBase = oldG, oldS }()

	fs := setupC4Project(t, nil)
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"gone-1.0.jar"}
	err := checkLocalDeps(fs, cfg, nil)
	if err == nil || !strings.Contains(err.Error(), "group:artifact:version") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseLocalDepName(t *testing.T) {
	a, v, ext, ok := parseLocalDepName("translate-17.0.3.aar")
	if !ok || a != "translate" || v != "17.0.3" || ext != "aar" {
		t.Fatalf("%s %s %s %v", a, v, ext, ok)
	}
	if _, _, _, ok := parseLocalDepName("gone.jar"); ok {
		t.Fatal("versionless name must not parse")
	}
}
