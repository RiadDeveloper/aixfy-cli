package commands

import (
	"strings"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// The launcher's download events are machine-readable only: the
// Go side must parse them into tracker updates and never print
// one raw — a raw AIXFY-DL line in the output means the flood is
// back in a new costume.
func TestParseGradleDownloadEvent(t *testing.T) {
	kind, uri, n, ok := parseGradleDownloadEvent("AIXFY-DL-START https://repo1.maven.org/maven2/com/google/gson/gson/2.10.1/gson-2.10.1.jar")
	if !ok || kind != "start" || uri != "https://repo1.maven.org/maven2/com/google/gson/gson/2.10.1/gson-2.10.1.jar" || n != 0 {
		t.Fatalf("start event parsed as kind=%q uri=%q bytes=%d ok=%v", kind, uri, n, ok)
	}
	kind, uri, n, ok = parseGradleDownloadEvent("AIXFY-DL-FINISH https://repo1.maven.org/maven2/com/google/gson/gson/2.10.1/gson-2.10.1.jar 298375")
	if !ok || kind != "finish" || uri != "https://repo1.maven.org/maven2/com/google/gson/gson/2.10.1/gson-2.10.1.jar" || n != 298375 {
		t.Fatalf("finish event parsed as kind=%q uri=%q bytes=%d ok=%v", kind, uri, n, ok)
	}
	for _, bad := range []string{
		"",
		"BUILD SUCCESSFUL in 38s",
		"AIXFY-DL-START",
		"AIXFY-DL-START ",
		"AIXFY-DL-FINISH https://example.com/x.jar",
		"AIXFY-DL-FINISH https://example.com/x.jar not-a-number",
		"AIXFY-DL-FINISH https://example.com/x.jar -5",
		"AIXFY-DL-STARTX https://example.com/x.jar",
		"Downloading gson-2.10.1.jar (#12)...",
	} {
		if _, _, _, ok := parseGradleDownloadEvent(bad); ok {
			t.Fatalf("parseGradleDownloadEvent(%q) = ok, want not-ok", bad)
		}
	}
}

// The old launcher's per-file line is caught as a tracker start,
// so a stale jar cannot flood the terminal again — and anything
// that merely looks like it (a real Gradle line mentioning
// "Downloading") is left alone.
func TestParseLegacyGradleDownloadLine(t *testing.T) {
	name, ok := parseLegacyGradleDownloadLine("Downloading play-services-ads-lite-25.5.0.aar (#12)...")
	if !ok || name != "play-services-ads-lite-25.5.0.aar" {
		t.Fatalf("legacy line parsed as name=%q ok=%v", name, ok)
	}
	for _, bad := range []string{
		"",
		"Downloading gson-2.10.1.jar",
		"Downloading gson-2.10.1.jar (#12)",
		"Downloading gson-2.10.1.jar (#x)...",
		"Downloading gson-2.10.1.jar ()...",
		"BUILD SUCCESSFUL in 38s",
		"AIXFY-DL-START https://example.com/x.jar",
	} {
		if _, ok := parseLegacyGradleDownloadLine(bad); ok {
			t.Fatalf("parseLegacyGradleDownloadLine(%q) = ok, want not-ok", bad)
		}
	}
}

// The Gradle tracker shows counts + MB + speed + current file,
// and never a percent: Gradle reports no total, so a percent
// would have to be invented.
func TestGradleDownloadTrackerSummary(t *testing.T) {
	// Discarding logger: the live renders go nowhere, only the
	// built summary string is asserted.
	lgr := services.NewDiscardingLogger()
	tr := newGradleDownloadTracker(lgr)
	tr.started = time.Now().Add(-10 * time.Second)
	tr.start("https://repo1.maven.org/maven2/com/google/gson/gson/2.10.1/gson-2.10.1.jar")
	tr.start("https://repo1.maven.org/maven2/com/google/guava/guava/32.0/guava-32.0.jar")
	tr.finish("https://repo1.maven.org/maven2/com/google/gson/gson/2.10.1/gson-2.10.1.jar", 1024*1024)

	summary := tr.summaryLocked()
	for _, want := range []string{
		"Gradle: 1/2 files",
		"1.00 MB",
		"/s",
		"guava-32.0.jar",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary %q must contain %q", summary, want)
		}
	}
	if strings.Contains(summary, "%") {
		t.Fatalf("Gradle summary must never show a percent (no total exists): %q", summary)
	}
	if strings.Contains(summary, "gson-2.10.1.jar") {
		t.Fatalf("finished file must drop out of the summary: %q", summary)
	}
}

// Piped output gets ONE throttled progress line for the whole
// Gradle download phase, no raw event lines, and one final
// summary — the same shape as the Maven tracker, so the app's
// line-by-line terminal and a piped log stay readable.
func TestGradleDownloadTrackerPiped(t *testing.T) {
	lgr := services.NewLogger()
	tr := newGradleDownloadTracker(lgr)
	out := captureStdout(t, func() {
		for i := 0; i < 20; i++ {
			tr.start("https://example.com/lib-a.jar")
			tr.start("https://example.com/lib-b.jar")
			tr.finish("https://example.com/lib-a.jar", 2048)
			tr.start("https://example.com/lib-a.jar")
			tr.finish("https://example.com/lib-b.jar", 4096)
		}
		tr.finishPhase()
	})
	if strings.Contains(out, "AIXFY-DL-") {
		t.Fatalf("raw launcher event line leaked into output: %q", out)
	}
	if strings.Contains(out, "Downloading ") {
		t.Fatalf("per-file download line leaked into output: %q", out)
	}
	if n := strings.Count(out, "Gradle: "); n != 1 {
		t.Fatalf("want exactly 1 throttled progress line, got %d in %q", n, out)
	}
	if !strings.Contains(out, "Downloaded 40 Gradle files") {
		t.Fatalf("final summary missing from piped output: %q", out)
	}
	if !strings.Contains(out, "120.00 KB") {
		t.Fatalf("final summary must carry the downloaded size: %q", out)
	}
	if strings.Contains(out, "\r") {
		t.Fatalf("carriage return leaked into piped output: %q", out)
	}
}

// The slowest finished files are named with their own times in
// the phase summary — slowest first, at most three, only files
// that took at least 100ms.
func TestGradleSlowest(t *testing.T) {
	durations := []gradleFileDuration{
		{name: "fast.jar", took: 50 * time.Millisecond},
		{name: "slow.jar", took: 3200 * time.Millisecond},
		{name: "mid.jar", took: 1100 * time.Millisecond},
	}
	if got := gradleSlowest(durations, 3); got != "slow.jar 3.2s, mid.jar 1.1s" {
		t.Fatalf("gradleSlowest = %q, want %q", got, "slow.jar 3.2s, mid.jar 1.1s")
	}
	if got := gradleSlowest(durations, 1); got != "slow.jar 3.2s" {
		t.Fatalf("gradleSlowest(1) = %q, want %q", got, "slow.jar 3.2s")
	}
	if got := gradleSlowest([]gradleFileDuration{{name: "fast.jar", took: 50 * time.Millisecond}}, 3); got != "" {
		t.Fatalf("gradleSlowest with only fast files = %q, want empty", got)
	}
}

// A warm Gradle run (nothing downloaded) prints nothing: the
// "Resolved N artifacts" line already said the sync found
// everything.
func TestGradleDownloadTrackerWarmSilent(t *testing.T) {
	lgr := services.NewLogger()
	tr := newGradleDownloadTracker(lgr)
	// Warm means Gradle downloaded nothing at all: no start
	// events, no finish events — finishPhase then stays silent.
	out := captureStdout(t, func() {
		tr.finishPhase()
	})
	if out != "" {
		t.Fatalf("warm Gradle run must print nothing, got %q", out)
	}
}

// A finish event with 0 bytes is a failed download (not found /
// network error): it must not count as downloaded, or a failed
// sync claims it fetched the very file it could not get.
func TestGradleTrackerZeroByteFinishIsNotDownloaded(t *testing.T) {
	tr := newGradleDownloadTracker(services.NewLogger())
	tr.start("https://example.com/missing.pom")
	tr.finish("https://example.com/missing.pom", 0)
	if tr.doneFiles != 0 {
		t.Fatalf("doneFiles = %d, want 0 for a failed download", tr.doneFiles)
	}
	tr.start("https://example.com/real.jar")
	tr.finish("https://example.com/real.jar", 1234)
	if tr.doneFiles != 1 || tr.doneSize != 1234 {
		t.Fatalf("doneFiles=%d doneSize=%d, want 1/1234", tr.doneFiles, tr.doneSize)
	}
}
