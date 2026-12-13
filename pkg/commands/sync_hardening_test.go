package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// syncServer serves POMs/jars for com.example artifacts: app
// depends on lib:1.0; every artifact has a jar; sources exist
// only where withSources says so.
func syncHardeningServer(t *testing.T, withSources map[string]bool, jarHits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		// com/example/<art>/<ver>/<file>
		if len(parts) != 5 {
			http.NotFound(w, r)
			return
		}
		art, ver, file := parts[2], parts[3], parts[4]
		switch {
		case strings.HasSuffix(file, ".pom"):
			deps := ""
			if art == "app" {
				deps = `<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies>`
			}
			fmt.Fprintf(w, `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>%s</artifactId><version>%s</version><packaging>jar</packaging>%s</project>`, art, ver, deps)
		case strings.HasSuffix(file, "-sources.jar"):
			if withSources[art] {
				w.Write([]byte("sources-" + art))
			} else {
				http.NotFound(w, r)
			}
		case strings.HasSuffix(file, ".jar"):
			if jarHits != nil {
				jarHits.Add(1)
			}
			w.Write([]byte("jar-" + art + "-" + ver))
		default:
			http.NotFound(w, r)
		}
	}))
}

// Losing versions are collapsed before downloading: app pulls
// lib:1.0, the declared root lib:2.0 wins, and lib-1.0.jar
// (and its sources) are never fetched.
func TestSyncArtifactsDedupBeforeDownload(t *testing.T) {
	var lib10Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "lib-1.0.jar") || strings.HasSuffix(r.URL.Path, "lib-1.0-sources.jar") {
			lib10Hits.Add(1)
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) != 5 {
			http.NotFound(w, r)
			return
		}
		art, ver, file := parts[2], parts[3], parts[4]
		switch {
		case strings.HasSuffix(file, ".pom"):
			deps := ""
			if art == "app" {
				deps = `<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies>`
			}
			fmt.Fprintf(w, `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>%s</artifactId><version>%s</version><packaging>jar</packaging>%s</project>`, art, ver, deps)
		case strings.HasSuffix(file, ".jar"):
			w.Write([]byte("jar"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	res := resolver.NewArtifactResolver([]string{srv.URL})
	box, err := resolver.OpenCacheBox(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	dc := &DepsCommand{lgr: services.NewDiscardingLogger()}
	coords := map[resolver.Scope][]string{
		resolver.ScopeCompile: {"com.example:app:1.0", "com.example:lib:2.0"},
	}
	all, err := dc.syncArtifacts(res, box, coords, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := all["com.example:lib:2.0"]; !ok {
		t.Fatalf("winner lib:2.0 missing from %v", all)
	}
	if _, ok := all["com.example:lib:1.0"]; ok {
		t.Fatalf("losing lib:1.0 stored: %v", all)
	}
	if got := lib10Hits.Load(); got != 0 {
		t.Fatalf("losing version fetched %d times, want 0 (dedup before download)", got)
	}
}

// The totals line counts sources separately and honestly.
func TestDownloadArtifactsParallelTotalsCountSources(t *testing.T) {
	srv := syncHardeningServer(t, map[string]bool{"lib": true}, nil)
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	res := resolver.NewArtifactResolver([]string{srv.URL})
	all := make(map[string]resolver.Artifact)
	resolved, err := res.ResolveArtifact("com.example:app:1.0", resolver.ScopeCompile, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, art := range resolved {
		all[art.Coordinate] = art
	}
	dc := &DepsCommand{lgr: services.NewLogger()}
	out := captureStdout(t, func() {
		if err := dc.downloadArtifactsParallel(res, all, false); err != nil {
			t.Errorf("downloadArtifactsParallel: %v", err)
		}
	})
	// app + lib artifacts, neither cached; sources: 0 cached,
	// 2 to fetch (app's will 404, lib's exists — both are
	// promised network work, so both count).
	if !strings.Contains(out, "2 artifacts: 0 cached, 2 to download; sources: 0 cached") {
		t.Fatalf("totals line does not count sources separately:\n%s", out)
	}
	if !strings.Contains(out, "2 to fetch") {
		t.Fatalf("totals line missing sources to-fetch count:\n%s", out)
	}
}

// Upgrade archive download: a stalled first attempt retries
// once and succeeds; bytes flowing slowly never trip it.
func TestUpgradeDownloadStallRetry(t *testing.T) {
	old := upgradeDownloadStallTimeout
	upgradeDownloadStallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { upgradeDownloadStallTimeout = old })

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			fl := w.(http.Flusher)
			w.Write([]byte("x"))
			fl.Flush()
			<-r.Context().Done()
			return
		}
		w.Write([]byte("full-archive"))
	}))
	defer srv.Close()

	u := &UpgradeCommand{}
	dest := filepath.Join(t.TempDir(), "a.zip")
	if err := u.downloadFile(srv.URL, dest, ""); err != nil {
		t.Fatalf("downloadFile after one stall: %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "full-archive" {
		t.Fatalf("dest = %q, err %v", data, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("server saw %d requests, want 2", hits.Load())
	}
}

// An env-derived data-dir candidate without Aixfy markers is
// never an uninstall target; with markers it is.
func TestUninstallEnvDataDirNeedsMarkers(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	docs := filepath.Join(home, "Documents")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docs, "keep.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	uc := newUninstallTestCommand(t, home, docs)
	// Portable mode: the resolved home IS the install root, so
	// the AIXFY_HOME candidate is a separate env-derived dir.
	uc.fs.AIXFYHomeDir = root
	targets, _, err := uc.collectTargets(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		if tg.path == docs {
			t.Fatalf("marker-less AIXFY_HOME dir %s is an uninstall target", docs)
		}
	}
	// With a marker it becomes a target again.
	if err := os.MkdirAll(filepath.Join(docs, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	targets, _, err = uc.collectTargets(exe)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tg := range targets {
		if tg.path == docs {
			found = true
		}
	}
	if !found {
		t.Fatalf("AIXFY_HOME dir with markers %s missing from targets %v", docs, targets)
	}
}
