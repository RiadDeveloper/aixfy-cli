package utils

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// heartbeatDue is the single-owner gate: a beat needs a full
// interval of silence from every output path — the phase start,
// the child's own lines, the shared clock (download progress, a
// parallel phase's log line) and the previous beat.
func TestHeartbeatDueGating(t *testing.T) {
	start := time.Unix(1000, 0)
	interval := 15 * time.Second
	cases := []struct {
		name string
		now  time.Time
		// lastChild, lastShared, lastBeat as offsets from start
		child, shared, beat time.Duration
		want                bool
	}{
		{"silent full interval", start.Add(15 * time.Second), 0, 0, 0, true},
		{"not yet", start.Add(14 * time.Second), 0, 0, 0, false},
		{"child spoke recently", start.Add(20 * time.Second), 10 * time.Second, 0, 0, false},
		{"shared output recently", start.Add(20 * time.Second), 0, 10 * time.Second, 0, false},
		{"previous beat recently", start.Add(20 * time.Second), 0, 0, 10 * time.Second, false},
		{"all quiet since beat", start.Add(31 * time.Second), 0, 0, 15 * time.Second, true},
	}
	for _, tc := range cases {
		at := func(d time.Duration) time.Time {
			if d == 0 {
				return time.Time{}
			}
			return start.Add(d)
		}
		if got := heartbeatDue(tc.now, start, at(tc.child), at(tc.shared), at(tc.beat), interval); got != tc.want {
			t.Errorf("%s: heartbeatDue = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A chatty child must never get a heartbeat stapled onto its
// own output: lines every ~50ms against a 200ms interval.
func TestSlowNoteSilentWhenChildChatty(t *testing.T) {
	var mu sync.Mutex
	var got []string
	pr := &ProcessRunner{
		Timeout:   30 * time.Second,
		SlowNote:  "Compiling Xtend sources",
		SlowAfter: 200 * time.Millisecond,
		LogCallback: func(line string) {
			mu.Lock()
			got = append(got, line)
			mu.Unlock()
		},
	}
	shell, args := shellCmd(
		"i=0; while [ $i -lt 12 ]; do echo line$i; i=$((i+1)); sleep 0.05; done",
		"for /L %i in (1,1,12) do @echo line%i",
	)
	if err := pr.RunExecutable(shell, args, nil); err != nil {
		t.Fatalf("RunExecutable: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range got {
		if strings.Contains(line, "Still working") {
			t.Fatalf("heartbeat fired over a chatty child: %v", got)
		}
	}
	if len(got) == 0 {
		t.Fatal("child lines never reached the callback")
	}
}

// Output elsewhere (the shared clock — a download progress line
// while Gradle is silent) also holds the heartbeat off, and
// the child heartbeat registers as the single owner while it
// runs so the logger's task heartbeat stands down.
func TestSlowNoteGatedBySharedActivity(t *testing.T) {
	var mu sync.Mutex
	var got []string
	pr := &ProcessRunner{
		Timeout:   30 * time.Second,
		SlowNote:  "Resolving dependencies with Gradle",
		SlowAfter: 200 * time.Millisecond,
		LogCallback: func(line string) {
			mu.Lock()
			got = append(got, line)
			mu.Unlock()
		},
	}
	stop := make(chan struct{})
	ownerSeen := make(chan bool, 1)
	go func() {
		seen := false
		for {
			select {
			case <-stop:
				ownerSeen <- seen
				return
			default:
				MarkOutputActivity()
				if ChildHeartbeatActive() {
					seen = true
				}
				time.Sleep(30 * time.Millisecond)
			}
		}
	}()
	shell, args := sleepCmd(1)
	err := pr.RunExecutable(shell, args, nil)
	close(stop)
	if err != nil {
		t.Fatalf("RunExecutable: %v", err)
	}
	if !<-ownerSeen {
		t.Fatal("child heartbeat never registered as owner while running")
	}
	if ChildHeartbeatActive() {
		t.Fatal("child heartbeat still registered after the run")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range got {
		if strings.Contains(line, "Still working") {
			t.Fatalf("heartbeat fired while shared output was active: %v", got)
		}
	}
}
