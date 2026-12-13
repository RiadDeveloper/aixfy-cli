package utils

import (
	"sync/atomic"
	"time"
)

// Shared output activity: the one silence clock every heartbeat
// reads. Three heartbeats used to run independently — the task
// heartbeat in the logger, the ProcessRunner "still working"
// line, and the download progress display — so a long phase
// could print two near-identical "Still working" lines a few
// seconds apart, and a download that was visibly progressing
// still got a heartbeat stapled onto it. Now every output path
// (a logged line, a live progress rewrite, a throttled progress
// line, a child process line) stamps this clock, and a
// heartbeat only speaks after a full interval with no stamp
// from ANY of them. While a child process heartbeat is
// registered it is the single owner: the logger's task
// heartbeat stands down (ChildHeartbeatActive), because the
// child's line names the actual step.
//
// The clock lives in utils, not services: services imports
// utils, so the logger can stamp it, and ProcessRunner (utils)
// can read it without an import cycle.
var (
	lastOutputActivityNano atomic.Int64
	childHeartbeats        atomic.Int32
)

// MarkOutputActivity records that something was just shown to
// the user (or a child process just produced a line, even one
// folded away): every heartbeat's silence clock restarts here.
func MarkOutputActivity() {
	lastOutputActivityNano.Store(time.Now().UnixNano())
}

// LastOutputActivity is the last MarkOutputActivity stamp, or
// the zero time when nothing has been shown yet.
func LastOutputActivity() time.Time {
	n := lastOutputActivityNano.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// ChildHeartbeatActive reports whether a ProcessRunner
// heartbeat is currently the heartbeat owner. The logger's
// task heartbeat checks this before speaking, so the two never
// print competing "Still working" lines for the same wait.
func ChildHeartbeatActive() bool {
	return childHeartbeats.Load() > 0
}

func registerChildHeartbeat() func() {
	childHeartbeats.Add(1)
	return func() { childHeartbeats.Add(-1) }
}

// heartbeatDue reports whether a heartbeat may speak at now:
// a full interval of silence since the last activity of any
// kind (the phase start, the child's own last line, the shared
// output clock, and the previous heartbeat line itself all
// count), so beats repeat once per interval and never stack
// onto output that just appeared.
func heartbeatDue(now, start, lastChildOutput, lastShared, lastBeat time.Time, interval time.Duration) bool {
	last := start
	for _, t := range []time.Time{lastChildOutput, lastShared, lastBeat} {
		if t.After(last) {
			last = t
		}
	}
	return now.Sub(last) >= interval
}

// SetOutputActivity restores the shared clock to t. It exists
// for the logger's task heartbeat: the heartbeat line itself
// stamps the clock through the normal log path, and without
// restoring the pre-beat value the next tick would compare
// against the heartbeat's own print time and skip beats.
func SetOutputActivity(t time.Time) {
	if t.IsZero() {
		lastOutputActivityNano.Store(0)
		return
	}
	lastOutputActivityNano.Store(t.UnixNano())
}
