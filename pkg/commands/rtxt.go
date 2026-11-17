package commands

import (
	"strings"
)

// R.txt — the text symbol table aapt writes for a library.
//
// Every row has the shape `int <type> <name> <value>`, e.g.
// `int layout abc_action_bar_title_item 0x7f0d0001`. The hex value is
// a placeholder (App Inventor's aapt assigns the real IDs at app
// build time), so only the type and the name matter here.
//
// This file parses R.txt the way Rush does (split on spaces, keep
// rows with >= 3 parts) and rewrites it with renamed names.

// rtxtRow is one row of R.txt.
type rtxtRow struct {
	typ  string
	name string
}

// parseRTxt returns the (type, name) rows of an R.txt file.
func parseRTxt(data []byte) []rtxtRow {
	var rows []rtxtRow
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.Fields(line)
		if len(parts) >= 3 {
			rows = append(rows, rtxtRow{typ: parts[1], name: parts[2]})
		}
	}
	return rows
}

// rewriteRTxt returns R.txt with every row's name replaced by the
// rename table's entry for it, when one exists. Lines that are not
// rows (comments, blanks) pass through unchanged, and the line
// structure (including the trailing newline) is preserved.
func rewriteRTxt(data []byte, rename func(typ, name string) (string, bool)) []byte {
	var out strings.Builder
	lines := strings.SplitAfter(string(data), "\n")
	for _, line := range lines {
		trimmed := strings.TrimRight(line, "\n")
		parts := strings.Fields(trimmed)
		if len(parts) >= 3 {
			if newName, ok := rename(parts[1], parts[2]); ok {
				parts[2] = newName
				out.WriteString(strings.Join(parts, " "))
				if strings.HasSuffix(line, "\n") {
					out.WriteString("\n")
				}
				continue
			}
		}
		out.WriteString(line)
	}
	return []byte(out.String())
}
