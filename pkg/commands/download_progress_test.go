package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// The live summary line reads at a glance: counts, bytes and
// percent first, then each in-flight file with its percent.
func TestDownloadTrackerSummary(t *testing.T) {
	lgr := services.NewLogger()
	tr := newDownloadTracker(lgr, 4)
	tr.progress("com.example:a:1.0", "a-1.0.jar", 500, 1000)
	tr.progress("com.example:b:1.0", "b-1.0.jar", 250, 1000)
	tr.downloaded("com.example:a:1.0")

	summary := tr.summaryLocked()
	for _, want := range []string{
		"Downloading 1/4 files",
		"750 B/1.95 KB (37%)",
		"b-1.0.jar 25%",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary %q must contain %q", summary, want)
		}
	}
	if strings.Contains(summary, "a-1.0.jar") {
		t.Fatalf("finished file must drop out of the summary: %q", summary)
	}
}

// A file whose server sends no Content-Length shows bytes, never
// a percent — the total is unknown, not zero.
func TestDownloadTrackerUnknownTotal(t *testing.T) {
	lgr := services.NewLogger()
	tr := newDownloadTracker(lgr, 1)
	tr.progress("com.example:a:1.0", "a-1.0.jar", 500, -1)

	summary := tr.summaryLocked()
	if !strings.Contains(summary, "a-1.0.jar 500 B") {
		t.Fatalf("unknown-total file must show bytes: %q", summary)
	}
	if strings.Contains(summary, "%") {
		t.Fatalf("unknown-total file must not show a percent: %q", summary)
	}
}

// finish() names the slowest downloads with their own times, so a
// slow file is visible at a glance instead of hidden inside the
// phase total — slowest first, at most three, and only files that
// took at least 100ms (a faster file is not a slow download).
func TestDownloadTrackerSlowest(t *testing.T) {
	lgr := services.NewLogger()
	tr := newDownloadTracker(lgr, 3)
	now := time.Now()
	tr.files["com.example:slow:1.0"] = &trackedDownload{coord: "com.example:slow:1.0", fileName: "slow-1.0.jar", finished: true, start: now.Add(-3200 * time.Millisecond), finishedAt: now}
	tr.files["com.example:mid:1.0"] = &trackedDownload{coord: "com.example:mid:1.0", fileName: "mid-1.0.jar", finished: true, start: now.Add(-1100 * time.Millisecond), finishedAt: now}
	tr.files["com.example:fast:1.0"] = &trackedDownload{coord: "com.example:fast:1.0", fileName: "fast-1.0.jar", finished: true, start: now.Add(-50 * time.Millisecond), finishedAt: now}
	tr.order = []string{"com.example:slow:1.0", "com.example:mid:1.0", "com.example:fast:1.0"}

	if got := tr.slowestLocked(3); got != "slow-1.0.jar 3.2s, mid-1.0.jar 1.1s" {
		t.Fatalf("slowestLocked = %q, want %q", got, "slow-1.0.jar 3.2s, mid-1.0.jar 1.1s")
	}
	if got := tr.slowestLocked(1); got != "slow-1.0.jar 3.2s" {
		t.Fatalf("slowestLocked(1) = %q, want %q", got, "slow-1.0.jar 3.2s")
	}
	// Nothing slow enough: no slowest part at all.
	quiet := newDownloadTracker(lgr, 1)
	quiet.files["com.example:fast:1.0"] = &trackedDownload{coord: "com.example:fast:1.0", fileName: "fast-1.0.jar", finished: true, start: now.Add(-50 * time.Millisecond), finishedAt: now}
	quiet.order = []string{"com.example:fast:1.0"}
	if got := quiet.slowestLocked(3); got != "" {
		t.Fatalf("slowestLocked with only fast files = %q, want empty", got)
	}
}

// finish() prints one final summary line, on a pipe as well as a
// TTY — the sync's last word on what actually landed. A warm
// sync (nothing downloaded) prints nothing: the totals line
// already said everything was cached.
func TestDownloadTrackerFinish(t *testing.T) {
	lgr := services.NewLogger()
	tr := newDownloadTracker(lgr, 2)
	tr.progress("com.example:a:1.0", "a-1.0.jar", 1000, 1000)
	tr.downloaded("com.example:a:1.0")

	out := captureStdout(t, func() { tr.finish() })
	if !strings.Contains(out, "Downloaded 1 file") {
		t.Fatalf("finish line missing from output: %q", out)
	}
	if !strings.Contains(out, "1000 B") {
		t.Fatalf("finish line must carry the downloaded size: %q", out)
	}

	warm := newDownloadTracker(lgr, 2)
	out = captureStdout(t, func() { warm.finish() })
	if out != "" {
		t.Fatalf("warm sync must print no finish line, got %q", out)
	}
}

// Piped output gets ONE throttled progress line for the whole
// download, never one line per file: twenty progress events in
// quick succession collapse to a single "Downloading ..." line,
// no per-file "Downloading <file> (n/N)" start line and no
// per-file "Downloaded <coord>" finish line ever appear, and the
// one final summary still lands. (The 2026-12-09 PC log drowned
// in 209 per-file lines; the single throttled line replaces them.)
func TestDownloadTrackerPipedNoPerFileLines(t *testing.T) {
	lgr := services.NewLogger()
	tr := newDownloadTracker(lgr, 4)
	out := captureStdout(t, func() {
		for i := 0; i < 20; i++ {
			tr.progress("com.example:a:1.0", "a-1.0.jar", int64(100*(i+1)), 2000)
			tr.progress("com.example:b:1.0", "b-1.0.jar", int64(50*(i+1)), 1000)
		}
		tr.downloaded("com.example:a:1.0")
		tr.downloaded("com.example:b:1.0")
		tr.finish()
	})
	if strings.Contains(out, "Downloading a-1.0.jar (") || strings.Contains(out, "Downloading b-1.0.jar (") {
		t.Fatalf("per-file start line leaked into piped output: %q", out)
	}
	if strings.Contains(out, "Downloaded com.example:a:1.0") || strings.Contains(out, "Downloaded com.example:b:1.0") {
		t.Fatalf("per-file finish line leaked into piped output: %q", out)
	}
	if n := strings.Count(out, "Downloading "); n != 1 {
		t.Fatalf("want exactly 1 throttled progress line, got %d in %q", n, out)
	}
	if !strings.Contains(out, "Downloaded 2 files") {
		t.Fatalf("final summary missing from piped output: %q", out)
	}
	if strings.Contains(out, "\r") {
		t.Fatalf("carriage return leaked into piped output: %q", out)
	}
}

// A sources jar the repository never publishes must not survive
// in the box: the resolver sets SourcesJar by convention at
// resolve time, so a failed DownloadSourcesJar used to leave the
// box pointing at a file that was never fetched — and every later
// editor-file refresh warned about each such entry (7 identical
// lines per AdMob sync, advising "run `aixfy sync`", which can
// never produce the file). downloadArtifactsParallel must clear
// SourcesJar when the file is not on disk after the download.
func TestDownloadArtifactsParallelClearsMissingSourcesJar(t *testing.T) {
	jar := make([]byte, 8*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "-sources.jar") {
			// Google publishes no -sources.jar for these
			// artifacts: the download 404s, like the real repo.
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".pom") {
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			art, ver := parts[2], parts[3]
			fmt.Fprintf(w, `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>%s</artifactId><version>%s</version><packaging>jar</packaging></project>`, art, ver)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".jar") {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(jar)))
			w.Write(jar)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	res := resolver.NewArtifactResolver([]string{srv.URL})

	all := make(map[string]resolver.Artifact)
	resolved, err := res.ResolveArtifact("com.example:lib0:1.0", resolver.ScopeCompile, nil)
	if err != nil {
		t.Fatalf("ResolveArtifact returned error: %v", err)
	}
	for _, art := range resolved {
		all[art.Coordinate] = art
	}
	art := all["com.example:lib0:1.0"]
	if art.SourcesJar == "" {
		t.Fatalf("precondition: the resolver must set SourcesJar by convention, got empty")
	}

	dc := &DepsCommand{lgr: services.NewDiscardingLogger()}
	if err := dc.downloadArtifactsParallel(res, all, false); err != nil {
		t.Fatalf("downloadArtifactsParallel returned error: %v", err)
	}
	art = all["com.example:lib0:1.0"]
	if _, err := os.Stat(art.ArtifactFile); err != nil {
		t.Fatalf("binary jar %s missing after the download: %v", art.ArtifactFile, err)
	}
	if art.SourcesJar != "" {
		t.Fatalf("SourcesJar = %q, want empty: the -sources.jar 404d and the file is not on disk", art.SourcesJar)
	}
}

// take 400ms on the server must land in well under the 1.6s a
// sequential sync would need, with every artifact file filled in.
// AIXFY_HOME points the resolver's local store at a temp dir, so
// the test never touches the real user cache.
func TestDownloadArtifactsParallel(t *testing.T) {
	const n = 4
	const delay = 400 * time.Millisecond
	jar := make([]byte, 8*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".pom") {
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			// com/example/<art>/<ver>/<art>-<ver>.pom
			art, ver := parts[2], parts[3]
			fmt.Fprintf(w, `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>%s</artifactId><version>%s</version><packaging>jar</packaging></project>`, art, ver)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".jar") {
			time.Sleep(delay)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(jar)))
			w.Write(jar)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	res := resolver.NewArtifactResolver([]string{srv.URL})

	// Resolve the four roots first (POMs only — fast), exactly
	// as syncArtifacts does before the download phase.
	all := make(map[string]resolver.Artifact)
	for i := 0; i < n; i++ {
		coord := fmt.Sprintf("com.example:lib%d:1.0", i)
		resolved, err := res.ResolveArtifact(coord, resolver.ScopeCompile, nil)
		if err != nil {
			t.Fatalf("ResolveArtifact(%s) returned error: %v", coord, err)
		}
		for _, art := range resolved {
			all[art.Coordinate] = art
		}
	}
	if len(all) != n {
		t.Fatalf("expected %d resolved artifacts, got %d: %v", n, len(all), all)
	}

	dc := &DepsCommand{lgr: services.NewDiscardingLogger()}
	start := time.Now()
	if err := dc.downloadArtifactsParallel(res, all, true); err != nil {
		t.Fatalf("downloadArtifactsParallel returned error: %v", err)
	}
	elapsed := time.Since(start)
	// Sequential would need n*delay = 1.6s; parallel needs ~delay
	// plus overhead. 1.2s leaves room for a loaded machine while
	// still failing a sequential implementation.
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("parallel download took %v, expected under 1.2s for %d x %v files", elapsed, n, delay)
	}
	for coord, art := range all {
		if art.ArtifactFile == "" {
			t.Fatalf("artifact %s has no ArtifactFile after the download", coord)
		}
		if _, err := os.Stat(art.ArtifactFile); err != nil {
			t.Fatalf("artifact %s file %s missing: %v", coord, art.ArtifactFile, err)
		}
	}
}
