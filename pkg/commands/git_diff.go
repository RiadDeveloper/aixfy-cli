package commands

// A real line diff for `aixfy git diff`: hunks with three context
// lines, in file order, every line carrying its old/new line
// numbers so the app can render the VS Code style view (green
// added, red removed, number gutter). Protocol per file:
//
//	DIFFFILE <path>
//	@@ -<oldStart>,<oldCount> +<newStart>,<newCount> @@
//	  <oldNo> <newNo> <context text>
//	- <oldNo> <removed text>
//	+ <newNo> <added text>
//
// A binary file prints BINARY instead of hunks.

import (
	"fmt"
	"io"
	"strings"
)

type diffLine struct {
	kind  byte // ' ', '-', '+'
	oldNo int  // 0 for added lines
	newNo int  // 0 for removed lines
	text  string
}

const (
	diffContextLines = 3
	diffMaxShown     = 600
	// Above this middle size the LCS table is not worth building;
	// the changed middle is shown as remove-all + add-all, which
	// is still a truthful diff.
	diffMaxLCSProduct = 2_000_000
)

func printLineDiff(w io.Writer, oldText, newText string) {
	if strings.ContainsRune(oldText, '\x00') || strings.ContainsRune(newText, '\x00') {
		fmt.Fprintln(w, "BINARY")
		return
	}
	lines := diffLines(splitDiffLines(oldText), splitDiffLines(newText))
	shown := 0
	for _, hunk := range diffHunks(lines) {
		if shown >= diffMaxShown {
			break
		}
		oldStart, oldCount, newStart, newCount := 0, 0, 0, 0
		for _, l := range hunk {
			if l.kind != '+' {
				if oldStart == 0 {
					oldStart = l.oldNo
				}
				oldCount++
			}
			if l.kind != '-' {
				if newStart == 0 {
					newStart = l.newNo
				}
				newCount++
			}
		}
		fmt.Fprintf(w, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
		for _, l := range hunk {
			if shown >= diffMaxShown {
				break
			}
			switch l.kind {
			case '-':
				fmt.Fprintf(w, "- %d %s\n", l.oldNo, l.text)
			case '+':
				fmt.Fprintf(w, "+ %d %s\n", l.newNo, l.text)
			default:
				fmt.Fprintf(w, "  %d %d %s\n", l.oldNo, l.newNo, l.text)
			}
			shown++
		}
	}
	total := 0
	for _, hunk := range diffHunks(lines) {
		total += len(hunk)
	}
	if total > shown {
		fmt.Fprintf(w, "... %d more diff lines\n", total-shown)
	}
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// diffLines computes the full edit script (context, removed,
// added) in file order. Common prefix/suffix are trimmed first,
// so a small change in a huge file stays cheap.
func diffLines(oldLines, newLines []string) []diffLine {
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) &&
		oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	oldMid := oldLines[prefix : len(oldLines)-suffix]
	newMid := newLines[prefix : len(newLines)-suffix]

	var out []diffLine
	for i := 0; i < prefix; i++ {
		out = append(out, diffLine{' ', i + 1, i + 1, oldLines[i]})
	}
	out = append(out, diffMiddle(oldMid, newMid, prefix)...)
	for i := 0; i < suffix; i++ {
		oldIdx := len(oldLines) - suffix + i
		newIdx := len(newLines) - suffix + i
		out = append(out, diffLine{' ', oldIdx + 1, newIdx + 1, oldLines[oldIdx]})
	}
	return out
}

// diffMiddle diffs the changed middle; offset is the number of
// common prefix lines before it (for line numbers).
func diffMiddle(oldMid, newMid []string, offset int) []diffLine {
	if len(oldMid)*len(newMid) > diffMaxLCSProduct {
		var out []diffLine
		for i, l := range oldMid {
			out = append(out, diffLine{'-', offset + i + 1, 0, l})
		}
		for i, l := range newMid {
			out = append(out, diffLine{'+', 0, offset + i + 1, l})
		}
		return out
	}
	// LCS lengths, built bottom-up.
	lcs := make([][]int, len(oldMid)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(newMid)+1)
	}
	for i := len(oldMid) - 1; i >= 0; i-- {
		for j := len(newMid) - 1; j >= 0; j-- {
			if oldMid[i] == newMid[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []diffLine
	i, j := 0, 0
	for i < len(oldMid) && j < len(newMid) {
		switch {
		case oldMid[i] == newMid[j]:
			out = append(out, diffLine{' ', offset + i + 1, offset + j + 1, oldMid[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, diffLine{'-', offset + i + 1, 0, oldMid[i]})
			i++
		default:
			out = append(out, diffLine{'+', 0, offset + j + 1, newMid[j]})
			j++
		}
	}
	for ; i < len(oldMid); i++ {
		out = append(out, diffLine{'-', offset + i + 1, 0, oldMid[i]})
	}
	for ; j < len(newMid); j++ {
		out = append(out, diffLine{'+', 0, offset + j + 1, newMid[j]})
	}
	return out
}

// diffHunks groups the edit script into hunks: changed lines with
// up to diffContextLines of context around them; nearby changes
// merge into one hunk.
func diffHunks(lines []diffLine) [][]diffLine {
	var hunks [][]diffLine
	i := 0
	for i < len(lines) {
		if lines[i].kind == ' ' {
			i++
			continue
		}
		start := max(0, i-diffContextLines)
		end := i
		lastChange := i
		for end < len(lines) {
			if lines[end].kind != ' ' {
				lastChange = end
			}
			if end-lastChange > 2*diffContextLines {
				break
			}
			end++
		}
		hunkEnd := min(len(lines), lastChange+diffContextLines+1)
		hunks = append(hunks, lines[start:hunkEnd])
		i = hunkEnd
	}
	return hunks
}
