package commands

import (
	"testing"
	"time"
)

// profileBreakdown renders the slowest recorded steps as one
// compact line, slowest first — "r8 12.50s · kotlin 2.90s" —
// and leaves out anything under half a second: the summary's
// Slowest line. Nothing slow enough means no line.
func TestProfileBreakdown(t *testing.T) {
	bc := &BuildCommand{}
	bc.profileSteps = []profileStep{
		{name: "sync check", took: 40 * time.Millisecond},
		{name: "fingerprint", took: 120 * time.Millisecond},
		{name: "kotlin", took: 2900 * time.Millisecond},
		{name: "r8 run", took: 12500 * time.Millisecond},
		{name: "dex d8 run", took: 1100 * time.Millisecond},
	}
	if got := bc.profileBreakdown(); got != "r8 12.50s · kotlin 2.90s · dex 1.10s" {
		t.Fatalf("profileBreakdown = %q, want %q", got, "r8 12.50s · kotlin 2.90s · dex 1.10s")
	}

	// Nested steps (measured inside another profiled step)
	// never reach the breakdown: the same seconds must not
	// count twice (kotlin + kotlin (daemon), r8 classpath
	// trim + r8 trim fixpoint).
	nested := &BuildCommand{}
	nested.profileSteps = []profileStep{
		{name: "kotlin (daemon)", took: 2900 * time.Millisecond},
		{name: "r8 trim fixpoint", took: 2500 * time.Millisecond, nested: true},
		{name: "r8 classpath trim", took: 2800 * time.Millisecond},
	}
	if got := nested.profileBreakdown(); got != "kotlin 2.90s · r8 classpath trim 2.80s" {
		t.Fatalf("profileBreakdown with nested step = %q, want no double count", got)
	}

	quiet := &BuildCommand{}
	quiet.profileSteps = []profileStep{
		{name: "sync check", took: 40 * time.Millisecond},
	}
	if got := quiet.profileBreakdown(); got != "" {
		t.Fatalf("profileBreakdown with only fast steps = %q, want empty", got)
	}
}
