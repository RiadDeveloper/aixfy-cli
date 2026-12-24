package commands

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrintLineDiffHunksAndNumbers(t *testing.T) {
	oldText := "one\ntwo\nthree\nfour\nfive\nsix\nseven\n"
	newText := "one\ntwo\nTHREE\nfour\nfive\nsix\nseven\neight\n"
	var out bytes.Buffer
	printLineDiff(&out, oldText, newText)
	got := out.String()
	for _, want := range []string{
		"@@ -1,7 +1,8 @@\n",
		"  1 1 one\n",
		"- 3 three\n",
		"+ 3 THREE\n",
		"  6 6 six\n",
		"+ 8 eight\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diff missing %q:\n%s", want, got)
		}
	}
	// Order: removed line comes before its replacement, context
	// around them, nothing from far away duplicated.
	if strings.Index(got, "- 3 three") > strings.Index(got, "+ 3 THREE") {
		t.Errorf("removed must precede added:\n%s", got)
	}
	if strings.Count(got, "seven") != 1 {
		t.Errorf("context line seven must appear once:\n%s", got)
	}
}

func TestPrintLineDiffNewAndDeletedFile(t *testing.T) {
	var out bytes.Buffer
	printLineDiff(&out, "", "a\nb\n")
	if got := out.String(); !strings.Contains(got, "+ 1 a\n") ||
		!strings.Contains(got, "+ 2 b\n") || strings.Contains(got, "- ") {
		t.Fatalf("new file diff wrong:\n%s", got)
	}
	out.Reset()
	printLineDiff(&out, "a\nb\n", "")
	if got := out.String(); !strings.Contains(got, "- 1 a\n") ||
		!strings.Contains(got, "- 2 b\n") || strings.Contains(got, "+ ") {
		t.Fatalf("deleted file diff wrong:\n%s", got)
	}
	out.Reset()
	printLineDiff(&out, "same\n", "same\n")
	if out.Len() != 0 {
		t.Fatalf("unchanged file must print nothing, got %q", out.String())
	}
}

func TestPrintLineDiffDuplicatesAndBinary(t *testing.T) {
	// Duplicate lines: removing one of three identical lines is
	// one removed line, not zero (the old set-based diff said 0).
	var out bytes.Buffer
	printLineDiff(&out, "x\nx\nx\n", "x\nx\n")
	got := out.String()
	if strings.Count(got, "- ") != 1 || strings.Contains(got, "+ ") {
		t.Fatalf("duplicate diff wrong:\n%s", got)
	}
	out.Reset()
	printLineDiff(&out, "a\x00b", "c")
	if out.String() != "BINARY\n" {
		t.Fatalf("binary diff = %q, want BINARY", out.String())
	}
}

func TestDiffHunksSeparateFarChanges(t *testing.T) {
	var oldLines, newLines []string
	for i := 0; i < 30; i++ {
		oldLines = append(oldLines, "line")
		newLines = append(newLines, "line")
	}
	newLines[1] = "changed-top"
	newLines[28] = "changed-bottom"
	hunks := diffHunks(diffLines(oldLines, newLines))
	if len(hunks) != 2 {
		t.Fatalf("far changes must be 2 hunks, got %d", len(hunks))
	}
}
