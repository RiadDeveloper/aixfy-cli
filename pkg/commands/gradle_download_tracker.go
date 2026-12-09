package commands

import (
	"fmt"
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
	order        []string // URIs in start order

	lastRender time.Time
}

func newGradleDownloadTracker(lgr *services.Logger) *gradleDownloadTracker {
	return &gradleDownloadTracker{
		lgr:     lgr,
		live:    lgr.LiveProgress(),
		started: time.Now(),
		active:  make(map[string]string),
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
		delete(t.active, uri)
	}
	t.doneFiles++
	if bytes > 0 {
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
	if t.live {
		t.lgr.ProgressDone(summary)
		return
	}
	t.lgr.Info(summary)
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
