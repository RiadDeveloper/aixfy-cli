package commands

import (
	"testing"
	"time"
)

// profileBreakdown renders the slow recorded steps as one compact
// line in the order they ran — "kotlin 2.9s · r8 run 12.5s" — and
// leaves out anything under half a second: the final banner's
// "where the time went" line. Nothing slow enough means no line.
func TestProfileBreakdown(t *testing.T) {
	bc := &BuildCommand{}
	bc.profileSteps = []profileStep{
		{name: "sync check", took: 40 * time.Millisecond},
		{name: "fingerprint", took: 120 * time.Millisecond},
		{name: "kotlin", took: 2900 * time.Millisecond},
		{name: "r8 run", took: 12500 * time.Millisecond},
		{name: "dex d8 run", took: 1100 * time.Millisecond},
	}
	if got := bc.profileBreakdown(); got != "kotlin 2.9s · r8 run 12.5s · dex d8 run 1.1s" {
		t.Fatalf("profileBreakdown = %q, want %q", got, "kotlin 2.9s · r8 run 12.5s · dex d8 run 1.1s")
	}

	quiet := &BuildCommand{}
	quiet.profileSteps = []profileStep{
		{name: "sync check", took: 40 * time.Millisecond},
	}
	if got := quiet.profileBreakdown(); got != "" {
		t.Fatalf("profileBreakdown with only fast steps = %q, want empty", got)
	}
}
