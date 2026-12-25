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
//
// The headline counts only the files the phase's totals line
// counted: artifacts in the Maven download phase (countSources
// false), sources jars in the Gradle sources phase (countSources
// true). A sources jar in the Maven phase still shows in flight
// with its percent and still lands in the slowest list and the
// finish line ("+ N sources jars"), but it never moves the
// "x/y files" headline — it is a bonus download next to the
// artifacts the totals line promised, so counting it would push
// the headline past its own denominator ("6/5 files") while a
// cached artifact would hold the denominator at files that will
// never download ("1/105 files" for 5 real downloads).
type downloadTracker struct {
	mu sync.Mutex

	lgr  *services.Logger
	live bool // lgr.LiveProgress()

	totalFiles    int
	countSources  bool
	capFiles      int // max artifact entries recorded (see withEntryCap)
	doneFiles     int
	sourcesDone   int
	artifactFiles int // non-sources entries in files (the cap's count)
	files         map[string]*trackedDownload
	order         []string // display coords, first-seen order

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
	sources  bool // a "-sources.jar" fetch, not the artifact itself
	start    time.Time
	// finishedAt is when the resolver's OnDownload hook fired;
	// start..finishedAt is the file's own download time (see
	// finish: the slowest files are named in the summary).
	finishedAt time.Time
}

func newDownloadTracker(lgr *services.Logger, totalFiles int, countSources bool) *downloadTracker {
	return &downloadTracker{
		lgr:          lgr,
		live:         lgr.LiveProgress(),
		totalFiles:   totalFiles,
		capFiles:     totalFiles,
		countSources: countSources,
		files:        make(map[string]*trackedDownload),
		started:      time.Now(),
	}
}

// withEntryCap raises the number of artifact entries the tracker
// will record above totalFiles — the headline denominator stays
// totalFiles. The Maven phase needs it: a cached artifact whose
// checksum fails is re-downloaded (IsCached counts it cached, so
// it is not in toDownload), and its first progress event must
// still get an entry, or finish() undercounts by one and the live
// headline can read N/N while a file is still in flight.
func (t *downloadTracker) withEntryCap(n int) *downloadTracker {
	if n > t.capFiles {
		t.capFiles = n
	}
	return t
}

// progress records a byte-count event for one file. Unknown
// coordinates are ignored — the resolver only reports files the
// sync registered, but a stale event after the phase ends must
// never create a phantom entry. The cap counts artifacts only:
// sources jars are unbounded bonus downloads, so a sources event
// must never occupy a slot a real artifact's first progress event
// needs — a dropped artifact event would leave it uncounted at
// the end ("Downloaded 3 files" for 5 downloads).
func (t *downloadTracker) progress(coord, fileName string, downloaded, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()

	sources := strings.HasSuffix(coord, " (sources)")
	f, ok := t.files[coord]
	if !ok {
		if !sources && t.artifactFiles >= t.capFiles {
			return
		}
		f = &trackedDownload{coord: coord, fileName: fileName, total: -1, sources: sources}
		t.files[coord] = f
		t.order = append(t.order, coord)
		if !sources {
			t.artifactFiles++
		}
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
// no size — the line then reads like the old plain one. A
// sources jar counts separately (sourcesDone) unless this phase's
// headline counts sources (countSources): the Maven totals line
// promised artifacts, so a sources completion must not move its
// headline, while the Gradle sources phase has nothing else to
// count.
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
	if f.sources && !t.countSources {
		t.sourcesDone++
	} else {
		t.doneFiles++
	}
	t.doneSize = t.sumDownloadedLocked()
	t.renderLocked()
}

// finish ends the phase: it clears the live line and prints the
// final summary, one line, on both TTY and pipe. When nothing
// downloaded (a warm sync), it prints nothing at all — the totals
// line up front already said everything was cached, and
// "Downloaded 0 files" would be noise. The slowest files are
// named with their own times, so a slow download is visible at a
// glance instead of hidden inside the phase total. Sources jars
// land as their own count ("+ 2 sources jars"): they are real
// downloads, but they were never in the totals line's artifact
// count, so folding them into the file count would overstate it.
func (t *downloadTracker) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.doneFiles == 0 && t.sourcesDone == 0 {
		return
	}
	elapsed := time.Since(t.started).Round(100 * time.Millisecond)
	var summary string
	if t.doneFiles > 0 {
		summary = fmt.Sprintf("Downloaded %d file%s", t.doneFiles, plural(t.doneFiles))
		if t.sourcesDone > 0 {
			summary += fmt.Sprintf(" + %d sources jar%s", t.sourcesDone, plural(t.sourcesDone))
		}
	} else {
		summary = fmt.Sprintf("Downloaded %d sources jar%s", t.sourcesDone, plural(t.sourcesDone))
	}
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
// then "+N more". The counts are the headline files only —
// artifacts in the Maven phase, sources jars in the Gradle sources
// phase — and are omitted entirely when the phase expects no
// headline file (0 artifacts to download, sources jars still in
// flight): "Downloading 0/0 files" would be noise next to the
// totals line that already said 0 to download.
//
//	Downloading 3/7 files · 5.1/12.3 MB (41%) · 420 KB/s · play-services-ads-lite-25.5.0.aar 47% · gson-2.10.1.jar 82%
func (t *downloadTracker) summaryLocked() string {
	var b strings.Builder
	b.WriteString("Downloading")
	if t.totalFiles > 0 {
		fmt.Fprintf(&b, " %d/%d files", t.doneFiles, t.totalFiles)
	}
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

// resolveTracker renders live progress for the Maven resolution
// phase: the transitive POM graph walk inside one root, which used
// to run for minutes with only the "Resolving 1/3 <root>" line and
// the heartbeat to show for it. It counts every POM the resolver
// resolves (OnPomResolved, one event per graph node) and shows the
// running count plus the coordinate just resolved — one throttled
// summary line, never one line per POM, the same shape as the
// download tracker's live line. The final summary prints only when
// the phase actually made the user wait (over resolveQuietAfter):
// a warm sync resolves the whole graph from cache in well under
// that and stays quiet — the totals line that follows ("N
// artifacts: M cached, K to download") already says the outcome.
type resolveTracker struct {
	mu sync.Mutex

	lgr  *services.Logger
	live bool // lgr.LiveProgress()

	count     int
	lastCoord string
	rootIdx   int
	rootTotal int
	started   time.Time

	lastRender time.Time
}

// resolveQuietAfter is the phase length below which the final
// summary stays silent: a warm sync resolves the whole graph from
// cache in well under this, and naming its duration would be noise
// next to the totals line.
const resolveQuietAfter = 2 * time.Second

func newResolveTracker(lgr *services.Logger) *resolveTracker {
	return &resolveTracker{
		lgr:     lgr,
		live:    lgr.LiveProgress(),
		started: time.Now(),
	}
}

// setRoot records which declared library the walk is on, so the
// live line can say "library 3/14" instead of the sync printing
// one permanent line per library.
func (t *resolveTracker) setRoot(idx, total int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rootIdx = idx
	t.rootTotal = total
}

// resolved records one POM resolution: the resolver's OnPomResolved
// hook, fired once per graph node in walk order.
func (t *resolveTracker) resolved(coord string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.count++
	t.lastCoord = coord
	t.renderLocked()
}

// renderLocked refreshes the live summary line: on a TTY at most
// ~5 times a second, on a pipe through Logger.ProgressThrottled,
// which prints a full line at most once per ~2s — the same shape
// as the download tracker's live line.
func (t *resolveTracker) renderLocked() {
	if !t.live {
		// On a pipe every line is permanent, so a fast walk
		// prints nothing here at all. Only a walk that makes
		// the user wait earns progress lines.
		if time.Since(t.started) < resolveQuietAfter {
			return
		}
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

// summaryLocked builds the live line: which declared library,
// how many POMs checked so far, then the coordinate just
// resolved, so the user sees how far the walk has got and what
// it is working on, in one line.
//
//	Resolving · library 3/14 · 47 checked · com.google.guava:guava:32.1.2-android
func (t *resolveTracker) summaryLocked() string {
	if t.rootTotal > 0 {
		return fmt.Sprintf("Resolving · library %d/%d · %d checked · %s", t.rootIdx, t.rootTotal, t.count, t.lastCoord)
	}
	return fmt.Sprintf("Resolving · %d checked · %s", t.count, t.lastCoord)
}

// finishSummary returns the phase's final line, or "" when the
// phase stays quiet: nothing resolved, or the whole walk finished
// before the user could have noticed (under resolveQuietAfter).
// The caller prints a non-empty return.
func (t *resolveTracker) finishSummary() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.count == 0 {
		return ""
	}
	elapsed := time.Since(t.started)
	if elapsed < resolveQuietAfter {
		return ""
	}
	return fmt.Sprintf("Resolved %d dependencies in %s", t.count, elapsed.Round(100*time.Millisecond))
}

// finish ends the phase: it clears the live line and prints the
// final summary, one line, on both TTY and pipe. When the phase
// stays quiet it prints nothing at all — the totals line that
// follows already says the outcome.
func (t *resolveTracker) finish() {
	if summary := t.finishSummary(); summary != "" {
		if t.live {
			t.lgr.ProgressDone(summary)
			return
		}
		t.lgr.Info(summary)
	}
}
