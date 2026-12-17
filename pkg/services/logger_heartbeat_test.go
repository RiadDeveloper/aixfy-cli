package services

import (
	"strings"
	"testing"
	"time"
)

// A running task that goes quiet must say so: after a full
// heartbeat interval with no logged line, a "Still working:
// <title> (<elapsed> elapsed)" line appears, repeating until the
// task ends. This is the fix for the 2026-12-09 report of minutes
// of silence after the Gradle sync with nothing on screen.
func TestTaskHeartbeatFiresAfterSilence(t *testing.T) {
	lgr := NewLogger()
	lgr.hbInterval = 50 * time.Millisecond
	out := captureStdout(t, func() {
		lgr.StartTask("Syncing project dependencies")
		time.Sleep(200 * time.Millisecond)
		lgr.StopTask(true)
	})
	if !strings.Contains(out, "Still working: Syncing project dependencies") {
		t.Fatalf("heartbeat line missing from task output: %q", out)
	}
	if !strings.Contains(out, "elapsed") {
		t.Fatalf("heartbeat line has no elapsed time: %q", out)
	}
	if !strings.Contains(out, "✓ Syncing project dependencies") {
		t.Fatalf("task verdict line missing after heartbeat: %q", out)
	}
}

// A silent task must beat REGULARLY, once per interval — not
// skip beats at random. The heartbeat line used to reset the
// silence clock itself (logLocked stamps lastLogAt), so the next
// tick compared against the heartbeat's own print time and
// randomly skipped (the 2026-12-09 PC log: 1m0s, 1m15s, [90s
// missing], 1m45s, ...). With a 100ms interval over ~550ms of
// silence, five ticks fire; require at least four, leaving room
// for scheduler jitter while still failing the old behaviour,
// which skipped roughly every other beat.
func TestTaskHeartbeatFiresRegularly(t *testing.T) {
	lgr := NewLogger()
	lgr.hbInterval = 100 * time.Millisecond
	out := captureStdout(t, func() {
		lgr.StartTask("Regular task")
		time.Sleep(550 * time.Millisecond)
		lgr.StopTask(true)
	})
	n := strings.Count(out, "Still working: Regular task")
	if n < 4 {
		t.Fatalf("heartbeat fired only %d times in ~550ms at a 100ms interval, want at least 4: %q", n, out)
	}
}

// A task that keeps logging must never get a heartbeat line stapled
// onto its own output: every logged line resets the silence clock.
// The interval is 100ms against a log every 20ms, so a beat needs
// a full 100ms scheduling stall to fire — the old 50ms interval
// fired under parallel-suite load on this 1.5-CPU box, where the
// logging goroutine can stall past 50ms between lines.
func TestTaskHeartbeatSilentWhenLogging(t *testing.T) {
	lgr := NewLogger()
	lgr.hbInterval = 100 * time.Millisecond
	out := captureStdout(t, func() {
		lgr.StartTask("Chatty task")
		stop := time.After(300 * time.Millisecond)
		for {
			select {
			case <-stop:
				lgr.StopTask(true)
				return
			default:
				lgr.Info("working")
				time.Sleep(20 * time.Millisecond)
			}
		}
	})
	if strings.Contains(out, "Still working") {
		t.Fatalf("heartbeat fired on a logging task: %q", out)
	}
}

// The heartbeat must stop when the task stops: no "Still working"
// line may appear after the verdict line. A leaked goroutine would
// print several more within the post-stop sleep (30ms interval).
// The second task stops immediately: a 20ms sleep against the
// 30ms interval flaked under parallel-suite load on this 1.5-CPU
// box, where the sleep stretched past the interval and the
// heartbeat then fired legitimately (2026-12-17 full-suite run).
func TestTaskHeartbeatStopsAtStopTask(t *testing.T) {
	lgr := NewLogger()
	lgr.hbInterval = 30 * time.Millisecond
	out := captureStdout(t, func() {
		lgr.StartTask("first")
		time.Sleep(100 * time.Millisecond)
		lgr.StopTask(true)
		time.Sleep(150 * time.Millisecond)
		lgr.StartTask("second")
		lgr.StopTask(true)
	})
	n := strings.Count(out, "Still working: first")
	if n == 0 {
		t.Fatalf("no heartbeat fired during the first task: %q", out)
	}
	if n > 4 {
		t.Fatalf("heartbeat kept firing after StopTask (%d lines): %q", n, out)
	}
	if strings.Contains(out, "Still working: second") {
		t.Fatalf("heartbeat fired during the immediate second task: %q", out)
	}
}

// A task that stays alive only through folded output must never
// get a heartbeat line either: MarkActivity records that output
// without printing it, so the silence clock sees the child
// talking. The interval is 100ms against a mark every 20ms, so a
// beat needs a full 100ms scheduling stall to fire — the same
// margin as the logging twin above.
func TestTaskHeartbeatSilentWhenMarkedActive(t *testing.T) {
	lgr := NewLogger()
	lgr.hbInterval = 100 * time.Millisecond
	out := captureStdout(t, func() {
		lgr.StartTask("Folded task")
		stop := time.After(300 * time.Millisecond)
		for {
			select {
			case <-stop:
				lgr.StopTask(true)
				return
			default:
				lgr.MarkActivity()
				time.Sleep(20 * time.Millisecond)
			}
		}
	})
	if strings.Contains(out, "Still working") {
		t.Fatalf("heartbeat fired on a task kept alive by folded output: %q", out)
	}
}

// ProgressThrottled on a pipe prints a full line, but at most
// once per interval: rapid calls collapse to the first line, and
// the next line only appears after the interval passes. No \r
// ever leaks into piped output, and the final ProgressDone line
// still lands.
func TestProgressThrottledPiped(t *testing.T) {
	lgr := NewLogger()
	lgr.pipedProgressInterval = 50 * time.Millisecond
	out := captureStdout(t, func() {
		lgr.ProgressThrottled("Downloading 1/4 files")
		lgr.ProgressThrottled("Downloading 2/4 files")
		lgr.ProgressThrottled("Downloading 3/4 files")
		time.Sleep(60 * time.Millisecond)
		lgr.ProgressThrottled("Downloading 4/4 files")
		lgr.ProgressDone("Downloaded 4 files")
	})
	if !strings.Contains(out, "Downloading 1/4 files") {
		t.Fatalf("first throttled line missing: %q", out)
	}
	if strings.Contains(out, "Downloading 2/4 files") || strings.Contains(out, "Downloading 3/4 files") {
		t.Fatalf("throttled lines leaked within the interval: %q", out)
	}
	if !strings.Contains(out, "Downloading 4/4 files") {
		t.Fatalf("line after the interval missing: %q", out)
	}
	if !strings.Contains(out, "Downloaded 4 files") {
		t.Fatalf("final summary missing: %q", out)
	}
	if strings.Contains(out, "\r") {
		t.Fatalf("carriage return leaked into piped output: %q", out)
	}
}

// Progress lines are a TTY-only feature: under test stdout is a
// pipe, so LiveProgress is false, Progress prints nothing, and
// ProgressDone degrades to a plain log line.
func TestProgressNoopWhenNotTTY(t *testing.T) {
	lgr := NewLogger()
	if lgr.LiveProgress() {
		t.Fatal("LiveProgress is true on a piped stdout, want false")
	}
	out := captureStdout(t, func() {
		lgr.Progress("Downloading foo 47%")
		lgr.ProgressDone("Downloaded 7 artifacts (12.3 MB)")
	})
	if strings.Contains(out, "Downloading foo") {
		t.Fatalf("Progress printed on a non-TTY: %q", out)
	}
	if !strings.Contains(out, "Downloaded 7 artifacts (12.3 MB)") {
		t.Fatalf("ProgressDone did not log the final line: %q", out)
	}
	if strings.Contains(out, "\r") {
		t.Fatalf("carriage return leaked into piped output: %q", out)
	}
}
