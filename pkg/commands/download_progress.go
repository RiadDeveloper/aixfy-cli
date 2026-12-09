package commands

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"aixfy/pkg/services"
)

// downloadTracker renders live per-dependency download progress
// during a sync: each file's name, size and percent, the totals
// up front, and a final summary. It is fed by the resolver's
// OnDownloadProgress (per-file byte counts) and OnDownload
// (completion) hooks, which fire from parallel download workers
// — every method takes the mutex.
//
// On a TTY it renders one live summary line, refreshed at most
// ~5 times a second through Logger.Progress (a \r rewrite, no
// ANSI erase, so it works on cmd.exe). On a pipe it prints the
// same single summary line, throttled to one full line every ~2s
// through Logger.ProgressThrottled — never one line per file, so
// piped output and the app's line-by-line terminal stay readable.
// The final summary is one line on both forms; a warm sync
// (nothing downloaded) prints nothing at all.
type downloadTracker struct {
	mu sync.Mutex

	lgr  *services.Logger
	live bool // lgr.LiveProgress()

	totalFiles int
	doneFiles  int
	files      map[string]*trackedDownload
	order      []string // display coords, first-seen order

	started   time.Time
	totalSize int64 // sum of known per-file totals (0 = none known yet)
	doneSize  int64 // sum of bytes downloaded so far

	lastRender time.Time
}

type trackedDownload struct {
	coord    string // display coord: "g:a:v" or "g:a:v (sources)"
	fileName string
	total    int64 // -1 when the server sent no Content-Length
	download int64
	started  bool
	finished bool
	start    time.Time
	// finishedAt is when the resolver's OnDownload hook fired;
	// start..finishedAt is the file's own download time (see
	// finish: the slowest files are named in the summary).
	finishedAt time.Time
}

func newDownloadTracker(lgr *services.Logger, totalFiles int) *downloadTracker {
	return &downloadTracker{
		lgr:        lgr,
		live:       lgr.LiveProgress(),
		totalFiles: totalFiles,
		files:      make(map[string]*trackedDownload),
		started:    time.Now(),
	}
}

// progress records a byte-count event for one file. Unknown
// coordinates are ignored — the resolver only reports files the
// sync registered, but a stale event after the phase ends must
// never create a phantom entry.
func (t *downloadTracker) progress(coord, fileName string, downloaded, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()

	f, ok := t.files[coord]
	if !ok {
		if len(t.files) >= t.totalFiles {
			return
		}
		f = &trackedDownload{coord: coord, fileName: fileName, total: -1}
		t.files[coord] = f
		t.order = append(t.order, coord)
	}
	if !f.started {
		f.started = true
		f.start = time.Now()
	}
	f.download = downloaded
	if total >= 0 && f.total != total {
		// A file's total is fixed by its Content-Length; when it
		// changes (it should not), re-sum the known totals.
		if f.total > 0 {
			t.totalSize -= f.total
		}
		f.total = total
		if total > 0 {
			t.totalSize += total
		}
	}
	if f.total > 0 && f.download > f.total {
		f.download = f.total
	}
	t.doneSize = t.sumDownloadedLocked()
	t.renderLocked()
}

// downloaded records a file's completion (the resolver's
// OnDownload hook, fired after a successful fetch). A file that
// never reported progress (a tiny file, one read) completes with
// no size — the line then reads like the old plain one.
func (t *downloadTracker) downloaded(coord string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	f, ok := t.files[coord]
	if !ok {
		return
	}
	if f.finished {
		return
	}
	f.finished = true
	f.finishedAt = time.Now()
	t.doneFiles++
	t.doneSize = t.sumDownloadedLocked()
	t.renderLocked()
}

// finish ends the phase: it clears the live line and prints the
// final summary, one line, on both TTY and pipe. When nothing
// downloaded (a warm sync), it prints nothing at all — the totals
// line up front already said everything was cached, and
// "Downloaded 0 files" would be noise. The slowest files are
// named with their own times, so a slow download is visible at a
// glance instead of hidden inside the phase total.
func (t *downloadTracker) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.doneFiles == 0 {
		return
	}
	elapsed := time.Since(t.started).Round(100 * time.Millisecond)
	summary := fmt.Sprintf("Downloaded %d file%s", t.doneFiles, plural(t.doneFiles))
	if t.doneSize > 0 {
		summary += " (" + formatBytes(t.doneSize) + ")"
	}
	summary += " in " + elapsed.String()
	if slowest := t.slowestLocked(3); len(slowest) > 0 {
		summary += " · slowest: " + slowest
	}
	if t.live {
		t.lgr.ProgressDone(summary)
		return
	}
	t.lgr.Info(summary)
}

// slowestLocked names the n slowest finished files with their own
// download times, slowest first — "gson-2.10.1.jar 3.2s,
// kotlin-stdlib-2.4.21.jar 1.1s". Files that never reported
// progress have no start time and are left out, and files under
// 100ms are left out too: a sub-100ms file is not a slow download
// and naming it would be noise next to the phase total.
func (t *downloadTracker) slowestLocked(n int) string {
	type timed struct {
		name string
		took time.Duration
	}
	var done []timed
	for _, coord := range t.order {
		f := t.files[coord]
		if !f.finished || f.start.IsZero() || f.finishedAt.IsZero() {
			continue
		}
		if took := f.finishedAt.Sub(f.start); took >= 100*time.Millisecond {
			done = append(done, timed{name: f.fileName, took: took})
		}
	}
	sort.Slice(done, func(i, j int) bool { return done[i].took > done[j].took })
	if len(done) > n {
		done = done[:n]
	}
	var parts []string
	for _, d := range done {
		parts = append(parts, fmt.Sprintf("%s %s", d.name, d.took.Round(100*time.Millisecond)))
	}
	return strings.Join(parts, ", ")
}

// renderLocked refreshes the live summary line: on a TTY at most
// ~5 times a second — the resolver already throttles its events
// to ~100ms per file, and eight files at once would still flood
// the terminal without this second throttle — and on a pipe
// through Logger.ProgressThrottled, which prints a full line at
// most once per ~2s. No per-file lines anywhere: the one summary
// line is the whole download display.
func (t *downloadTracker) renderLocked() {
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

// summaryLocked builds the live line: counts and bytes first, then
// the speed, then up to three in-flight files with their percent,
// then "+N more".
//
//	Downloading 3/7 files · 5.1/12.3 MB (41%) · 420 KB/s · play-services-ads-lite-25.5.0.aar 47% · gson-2.10.1.jar 82%
func (t *downloadTracker) summaryLocked() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Downloading %d/%d files", t.doneFiles, t.totalFiles)
	if t.totalSize > 0 {
		pct := int64(0)
		if t.totalSize > 0 {
			pct = t.doneSize * 100 / t.totalSize
		}
		fmt.Fprintf(&b, " · %s/%s (%d%%)", formatBytes(t.doneSize), formatBytes(t.totalSize), pct)
	} else if t.doneSize > 0 {
		fmt.Fprintf(&b, " · %s", formatBytes(t.doneSize))
	}
	// Speed over the phase so far (omitted in the first ~100ms,
	// when the division would be meaningless noise).
	if elapsed := time.Since(t.started); elapsed >= 100*time.Millisecond && t.doneSize > 0 {
		fmt.Fprintf(&b, " · %s/s", formatBytes(t.doneSize*int64(time.Second)/int64(elapsed)))
	}
	active := 0
	shown := 0
	for _, coord := range t.order {
		f := t.files[coord]
		if !f.started || f.finished {
			continue
		}
		active++
		if shown >= 3 {
			continue
		}
		shown++
		b.WriteString(" · ")
		b.WriteString(f.fileName)
		b.WriteString(" ")
		if f.total > 0 {
			fmt.Fprintf(&b, "%d%%", f.download*100/f.total)
		} else if f.download > 0 {
			b.WriteString(formatBytes(f.download))
		} else {
			b.WriteString("…")
		}
	}
	if active > shown {
		fmt.Fprintf(&b, " · +%d more", active-shown)
	}
	return b.String()
}

func (t *downloadTracker) sumDownloadedLocked() int64 {
	var sum int64
	for _, f := range t.files {
		sum += f.download
	}
	return sum
}

// formatBytes lives in native.go (the size breakdown's renderer:
// "842 KB", "2.40 MB") and is reused here so the progress line
// and the size report spell the same number the same way.

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
