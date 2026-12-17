package commands

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// rawReplyDaemon accepts connections and answers each request
// with respond's raw bytes (after reading the request). Dial-
// only probes (connect + close, no request) get no reply.
func rawReplyDaemon(t *testing.T, respond func() string) (net.Listener, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	requests := &atomic.Int32{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if strings.TrimSpace(line) == "END" {
						break
					}
				}
				requests.Add(1)
				fmt.Fprint(conn, respond())
			}(conn)
		}
	}()
	return ln, requests
}

func warmFakeClient(t *testing.T, port int) *compilerDaemonClient {
	t.Helper()
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	c.markWarm(&compilerDaemonState{Fingerprint: fp})
	return c
}

// A wedged daemon must not OOM or hang the CLI: an over-cap
// header and an over-cap claimed output are daemon failures
// (served=false, cold fallback), never allocations.
func TestDaemonReplyCapsFallBackCold(t *testing.T) {
	cases := []struct {
		name    string
		reply   string
		wantSub string
	}{
		{"header cap", strings.Repeat("x", daemonReplyHeaderCap+100) + "\n", "cap"},
		{"output cap", fmt.Sprintf("EXIT 0 %d\n", daemonReplyOutputCap+1), "cap"},
		{"error header cap", "ERROR " + strings.Repeat("y", daemonReplyHeaderCap) + "\n", "cap"},
		{"negative code", "EXIT -1 0\n", "unexpected reply"},
		{"garbage retiring field", "EXIT 0 0 bogus\n", "unexpected reply"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ln, _ := rawReplyDaemon(t, func() string { return tc.reply })
			defer ln.Close()
			c := warmFakeClient(t, ln.Addr().(*net.TCPAddr).Port)
			var starts []bool
			served, err := c.compile("/tmp/fake.args", func(retiring bool) { starts = append(starts, retiring) })
			if served {
				t.Errorf("served=true, want cold fallback on a capped/garbage reply")
			}
			if err != nil {
				t.Errorf("err = %v, want nil (cold fallback carries no error)", err)
			}
			if len(starts) != 1 || starts[0] {
				t.Errorf("starter calls = %v, want one non-retiring start", starts)
			}
			// The cap reason is in the debug path; assert it at
			// the parser level too.
			ln2, _ := rawReplyDaemon(t, func() string { return tc.reply })
			defer ln2.Close()
			_, _, _, reqErr := c.compileRequest(ln2.Addr().(*net.TCPAddr).Port, "/tmp/fake.args", 5*time.Second, true)
			if reqErr == nil || !strings.Contains(reqErr.Error(), tc.wantSub) {
				t.Errorf("compileRequest err = %v, want containing %q", reqErr, tc.wantSub)
			}
		})
	}
}

// The retiring flag: a served compile (success or real compile
// failure) whose daemon retires invokes the starter with
// retiring=true so the replacement warms for the next build.
func TestDaemonRetiringStartsReplacement(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   string
		wantErr bool
	}{
		{"success", "STARTED\nEXIT 0 3 retiring\nok\n", false},
		{"compile failure", "STARTED\nEXIT 1 4 retiring\nbad\n", true},
		{"not retiring", "STARTED\nEXIT 0 3\nok\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, _ := rawReplyDaemon(t, func() string { return tc.reply })
			defer ln.Close()
			c := warmFakeClient(t, ln.Addr().(*net.TCPAddr).Port)
			var starts []bool
			served, err := c.compile("/tmp/fake.args", func(retiring bool) { starts = append(starts, retiring) })
			if !served {
				t.Fatal("served=false, want the daemon's answer served")
			}
			if tc.wantErr && err == nil {
				t.Error("err=nil, want the compile failure")
			}
			if !tc.wantErr && err != nil {
				t.Errorf("err = %v, want nil", err)
			}
			wantRetiring := strings.Contains(tc.reply, "retiring")
			if wantRetiring && (len(starts) != 1 || !starts[0]) {
				t.Errorf("starter calls = %v, want exactly one retiring start", starts)
			}
			if !wantRetiring && len(starts) != 0 {
				t.Errorf("starter calls = %v, want none", starts)
			}
		})
	}
}

// Queue wait is excluded from the compile deadline: STARTED
// arriving after most of the budget, then a reply a full
// budget later, still serves. Without the extension (the
// strip service's bounded total wait) the same timing times
// out.
func TestDaemonStartedExcludesQueueWait(t *testing.T) {
	slow := func(t *testing.T) net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(conn net.Conn) {
					defer conn.Close()
					reader := bufio.NewReader(conn)
					for {
						line, err := reader.ReadString('\n')
						if err != nil || strings.TrimSpace(line) == "END" {
							break
						}
					}
					time.Sleep(250 * time.Millisecond) // queued behind another compile
					fmt.Fprint(conn, "STARTED\n")
					time.Sleep(250 * time.Millisecond) // the compile itself
					fmt.Fprint(conn, "EXIT 0 0\n")
				}(conn)
			}
		}()
		return ln
	}
	c, _ := testDaemonClient(t)

	ln := slow(t)
	defer ln.Close()
	code, _, _, err := c.compileRequest(ln.Addr().(*net.TCPAddr).Port, "/tmp/fake.args", 400*time.Millisecond, true)
	if err != nil || code != 0 {
		t.Errorf("extended deadline: code=%d err=%v, want served (queue wait excluded)", code, err)
	}

	ln2 := slow(t)
	defer ln2.Close()
	_, _, _, err = c.compileRequest(ln2.Addr().(*net.TCPAddr).Port, "/tmp/fake.args", 400*time.Millisecond, false)
	var timeoutErr *daemonCompileTimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Errorf("fixed deadline: err = %v, want a daemonCompileTimeoutError", err)
	}
}

// Per-tool warm budgets: R8/Kotlin/D8 get more than the shared
// default a big phone compile legitimately exceeds.
func TestDaemonPerToolWarmBudgets(t *testing.T) {
	want := map[string]time.Duration{
		"Kotlin": 5 * time.Minute,
		"Xtend":  3 * time.Minute,
		"javac":  3 * time.Minute,
		"D8":     5 * time.Minute,
		"R8":     10 * time.Minute,
	}
	for _, tool := range []compilerDaemonTool{kotlinDaemonTool, xtendDaemonTool, javacDaemonTool, d8DaemonTool, r8DaemonTool} {
		c := &compilerDaemonClient{tool: tool}
		if got := c.warmCompileTimeout(); got != want[tool.Name] {
			t.Errorf("%s warm budget = %v, want %v", tool.Name, got, want[tool.Name])
		}
	}
}

func TestWarmupBackoffDurations(t *testing.T) {
	for failures, want := range map[int]time.Duration{
		1: 15 * time.Second, 2: 30 * time.Second, 3: time.Minute,
		4: 2 * time.Minute, 5: 4 * time.Minute, 6: 5 * time.Minute,
		9: 5 * time.Minute,
	} {
		if got := warmupBackoff(failures); got != want {
			t.Errorf("warmupBackoff(%d) = %v, want %v", failures, got, want)
		}
	}
}

// A failing warmup backs off: the next queued/background start
// sends no warmup COMPILE and says why; an explicit start
// retries at once; after the marker expires a queued start
// retries too.
func TestWarmupFailureBackoff(t *testing.T) {
	ln, requests := rawReplyDaemon(t, func() string { return "STARTED\nEXIT 1 5\nboom\n" })
	defer ln.Close()
	c := warmFakeClient(t, ln.Addr().(*net.TCPAddr).Port)
	// Not warm: drop the marker warmFakeClient wrote.
	if err := os.Remove(c.warmFile()); err != nil {
		t.Fatal(err)
	}
	queued := func() *compilerDaemonClient {
		q := *c
		q.startEpoch, q.startEpochSet = q.readStopEpoch(), true
		return &q
	}

	if _, warm, err := queued().start(nil, ""); err == nil || warm {
		t.Fatalf("first queued start: warm=%v err=%v, want the warmup failure", warm, err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("warmup requests = %d, want 1", got)
	}
	if _, err := os.Stat(c.warmupFailureFile()); err != nil {
		t.Fatalf("backoff marker missing: %v", err)
	}

	_, warm, err := queued().start(nil, "")
	if err == nil || !strings.Contains(err.Error(), "backing off") || warm {
		t.Errorf("second queued start: warm=%v err=%v, want a backoff refusal", warm, err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("warmup requests after backoff refusal = %d, want still 1 (no retry tax)", got)
	}

	// Explicit start retries immediately despite the marker.
	if _, _, err := c.start(nil, ""); err == nil {
		t.Error("explicit start: err=nil, want the warmup failure again")
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("warmup requests after explicit retry = %d, want 2", got)
	}

	// Expire the marker: a queued start retries.
	raw, err := os.ReadFile(c.warmupFailureFile())
	if err != nil {
		t.Fatal(err)
	}
	var marker compilerDaemonWarmupFailure
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatal(err)
	}
	if marker.Failures != 2 {
		t.Errorf("marker failures = %d, want 2 consecutive", marker.Failures)
	}
	marker.FailedUnix = time.Now().Add(-time.Hour).Unix()
	raw, _ = json.Marshal(marker)
	if err := os.WriteFile(c.warmupFailureFile(), raw, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := queued().start(nil, ""); err == nil || strings.Contains(err.Error(), "backing off") {
		t.Errorf("queued start after expiry: err=%v, want a real warmup attempt", err)
	}
	if got := requests.Load(); got != 3 {
		t.Errorf("warmup requests after expiry retry = %d, want 3", got)
	}
}

// The background-start queue is process-wide: a fresh
// BuildCommand per build must not leak a worker
// goroutine per build, and a retirement claim is separate
// from the per-build start claim.
func TestDaemonStartQueueProcessWideAndRetirementClaim(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc1 := NewBuildCommand(fs, services.NewDiscardingLogger(), nil)
	bc2 := NewBuildCommand(fs, services.NewDiscardingLogger(), nil)
	done := make(chan string, 2)
	bc1.enqueueDaemonStart(func() { done <- "one" })
	queueAfterFirst := daemonStartQueue
	bc2.enqueueDaemonStart(func() { done <- "two" })
	if daemonStartQueue != queueAfterFirst {
		t.Error("second BuildCommand created a second start queue (goroutine leak per build)")
	}
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("queued start never ran")
		}
	}
	if !bc1.claimDaemonStart(daemonToolXtend) || bc1.claimDaemonStart(daemonToolXtend) {
		t.Error("per-build start claim must succeed exactly once")
	}
	if !bc1.claimDaemonRetirementStart(daemonToolXtend) {
		t.Error("retirement claim must succeed even after the start claim")
	}
	if bc1.claimDaemonRetirementStart(daemonToolXtend) {
		t.Error("retirement claim must dedup within the build")
	}
}

// Daemon lifecycle guards (2026-12-15 phone always-cold
// report): idle is long enough to survive a real
// edit-build-fix loop, and the compile/lifetime caps bound
// residency without guaranteeing a cold build every few
// builds. Warmup compiles count toward the cap, so the cap
// must stay well above the warmup count.
func TestDaemonLifecycleGuards(t *testing.T) {
	if daemonIdleSeconds < 1800 {
		t.Errorf("daemonIdleSeconds = %d, want >= 1800 (30m idle)", daemonIdleSeconds)
	}
	if daemonMaxCompiles < 50 {
		t.Errorf("daemonMaxCompiles = %d, want >= 50", daemonMaxCompiles)
	}
	if daemonMaxLifetimeSec < 7200 {
		t.Errorf("daemonMaxLifetimeSec = %d, want >= 7200 (2h)", daemonMaxLifetimeSec)
	}
}
