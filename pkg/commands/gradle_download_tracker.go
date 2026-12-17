package commands

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"aixfy/pkg/services"
)

// gradleDownloadTracker renders the Gradle download phase as ONE
// live line, fed by the launcher's machine-readable events
// (AIXFY-DL-START / AIXFY-DL-FINISH — see Main.kt). The Tooling
// API reports no byte counts while a download runs and no total
// size at all, so this line shows what actually exists: files
// started/finished, MB downloaded so far, speed, and the current
// file name(s) — and NEVER a percent, which would have to be
// invented. Rendering matches the Maven tracker: a \r rewrite on
// a TTY, a throttled full line (at most one per ~2s) on a pipe,
// and one final summary line; a warm Gradle run (nothing
// downloaded) prints nothing at all.
type gradleDownloadTracker struct {
	mu sync.Mutex

	lgr  *services.Logger
	live bool // lgr.LiveProgress()

	started      time.Time
	startedFiles int
	doneFiles    int
	doneSize     int64 // sum of finish-event bytes
	active       map[string]string
	starts       map[string]time.Time // start time per active URI
	durations    []gradleFileDuration // finished files, for the slowest list
	order        []string             // URIs in start order

	lastRender time.Time
}

// gradleFileDuration is one finished Gradle download with its own
// time, for the slowest-files list in the phase summary.
type gradleFileDuration struct {
	name string
	took time.Duration
}

func newGradleDownloadTracker(lgr *services.Logger) *gradleDownloadTracker {
	return &gradleDownloadTracker{
		lgr:     lgr,
		live:    lgr.LiveProgress(),
		started: time.Now(),
		active:  make(map[string]string),
		starts:  make(map[string]time.Time),
	}
}

func gradleFileName(uri string) string {
	if i := strings.LastIndex(uri, "/"); i >= 0 {
		return uri[i+1:]
	}
	return uri
}

// start records a download start event. A duplicate start for an
// already-active URI is ignored — the listener must never double
// count a file the daemon reports twice.
func (t *gradleDownloadTracker) start(uri string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, ok := t.active[uri]; ok {
		return
	}
	t.active[uri] = gradleFileName(uri)
	t.starts[uri] = time.Now()
	t.order = append(t.order, uri)
	t.startedFiles++
	t.renderLocked()
}

// startFile is the legacy-launcher form of start: an old jar
// prints "Downloading <file> (#n)..." instead of events, and the
// file name is all that arrives — the URI is the name itself.
func (t *gradleDownloadTracker) startFile(fileName string) {
	t.start(fileName)
}

// finish records a download finish event with its byte count. A
// finish for an unknown URI (a start the listener missed) still
// counts: the bytes landed, and dropping them would under-report
// the phase.
func (t *gradleDownloadTracker) finish(uri string, bytes int64) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, ok := t.active[uri]; ok {
		if start, ok := t.starts[uri]; ok {
			t.durations = append(t.durations, gradleFileDuration{name: gradleFileName(uri), took: time.Since(start)})
		}
		delete(t.active, uri)
		delete(t.starts, uri)
	}
	// A finish with 0 bytes is a download that failed (the
	// launcher reports 0 when the event carries no result —
	// not found, network error): counting it made a failed
	// sync claim "Downloaded 1 Gradle file" for the very file
	// that could not be fetched.
	if bytes > 0 {
		t.doneFiles++
		t.doneSize += bytes
	}
	t.renderLocked()
}

// finishPhase ends the phase: one summary line, on both TTY and pipe.
// When nothing downloaded (a warm sync), it prints nothing — the
// "Resolved N artifacts" line already said the sync found
// everything, and "Downloaded 0 files" would be noise.
func (t *gradleDownloadTracker) finishPhase() {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.doneFiles == 0 {
		return
	}
	elapsed := time.Since(t.started).Round(100 * time.Millisecond)
	summary := fmt.Sprintf("Downloaded %d Gradle file%s", t.doneFiles, plural(t.doneFiles))
	if t.doneSize > 0 {
		summary += " (" + formatBytes(t.doneSize) + ")"
	}
	summary += " in " + elapsed.String()
	if slowest := gradleSlowest(t.durations, 3); slowest != "" {
		summary += " · slowest: " + slowest
	}
	if t.live {
		t.lgr.ProgressDone(summary)
		return
	}
	t.lgr.Info(summary)
}

// gradleSlowest names the n slowest finished files with their own
// download times, slowest first. Files under 100ms are left out:
// a sub-100ms file is not a slow download and naming it would be
// noise next to the phase total.
func gradleSlowest(durations []gradleFileDuration, n int) string {
	var slow []gradleFileDuration
	for _, d := range durations {
		if d.took >= 100*time.Millisecond {
			slow = append(slow, d)
		}
	}
	sorted := make([]gradleFileDuration, len(slow))
	copy(sorted, slow)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].took > sorted[j].took })
	if len(sorted) > n {
		sorted = sorted[:n]
	}
	var parts []string
	for _, d := range sorted {
		parts = append(parts, fmt.Sprintf("%s %s", d.name, d.took.Round(100*time.Millisecond)))
	}
	return strings.Join(parts, ", ")
}

// renderLocked refreshes the live summary line: on a TTY at most
// ~5 times a second, on a pipe through Logger.ProgressThrottled
// (one full line per ~2s). No per-file lines anywhere.
func (t *gradleDownloadTracker) renderLocked() {
	if !t.live {
		t.lgr.ProgressThrottled(t.summaryLocked())
		return
	}
	now := time.Now()
	if !t.lastRender.IsZero() && now.Sub(t.lastRender) < 200*time.Millisecond {
		return
	}
	t.lastRender = now
	t.lgr.Progress(t.summaryLocked())
}

// summaryLocked builds the live line: started/finished counts,
// MB downloaded so far, speed, then up to two in-flight files,
// then "+N more". No percent anywhere — Gradle reports no total.
//
//	Gradle: 5/12 files · 3.20 MB · 1.10 MB/s · gson-2.10.1.jar
func (t *gradleDownloadTracker) summaryLocked() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Gradle: %d/%d files", t.doneFiles, t.startedFiles)
	if t.doneSize > 0 {
		fmt.Fprintf(&b, " · %s", formatBytes(t.doneSize))
	}
	// Speed over the phase so far (omitted in the first ~100ms,
	// when the division would be meaningless noise).
	if elapsed := time.Since(t.started); elapsed >= 100*time.Millisecond && t.doneSize > 0 {
		fmt.Fprintf(&b, " · %s/s", formatBytes(t.doneSize*int64(time.Second)/int64(elapsed)))
	}
	shown := 0
	for _, uri := range t.order {
		fileName, ok := t.active[uri]
		if !ok {
			continue
		}
		if shown >= 2 {
			break
		}
		shown++
		b.WriteString(" · ")
		b.WriteString(fileName)
	}
	if active := len(t.active); active > shown {
		fmt.Fprintf(&b, " · +%d more", active-shown)
	}
	return b.String()
}
