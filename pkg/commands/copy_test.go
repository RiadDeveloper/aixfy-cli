package commands

import (
	"bufio"
	"strings"
	"testing"
)

func TestReadChoiceRetriesInvalidInput(t *testing.T) {
	// FP2-32: a typo re-prompts instead of aborting as "Cancelled";
	// only EOF cancels.
	old := stdinReader
	defer func() { stdinReader = old }()

	stdinReader = bufio.NewReader(strings.NewReader("abc\n99\n\n2\n"))
	n, ok := readChoice(3)
	if !ok || n != 2 {
		t.Fatalf("readChoice after typos = (%d, %v), want (2, true)", n, ok)
	}

	// A final answer with no trailing newline still counts.
	stdinReader = bufio.NewReader(strings.NewReader("1"))
	if n, ok := readChoice(3); !ok || n != 1 {
		t.Fatalf("readChoice without newline = (%d, %v), want (1, true)", n, ok)
	}

	// EOF with nothing to read is a cancellation, not a retry loop.
	stdinReader = bufio.NewReader(strings.NewReader(""))
	if _, ok := readChoice(3); ok {
		t.Fatalf("readChoice on EOF = true, want false")
	}

	// EOF after a bad line: one retry, then EOF ends it.
	stdinReader = bufio.NewReader(strings.NewReader("xx\n"))
	if _, ok := readChoice(3); ok {
		t.Fatalf("readChoice on bad line then EOF = true, want false")
	}
}
