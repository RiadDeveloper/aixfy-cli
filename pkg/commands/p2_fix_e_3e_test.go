package commands

// P2 fix-E repro test (2026-11-21, T4 aarrename 3e): the repack log
// reports len(renameTable) as "resources renamed", but the table holds
// two entries per dotted/colon resource (the plain name and its R.txt
// field form) plus the styleable composite fields — so the count is
// inflated. The log must count distinct resources renamed.

import (
	"testing"
)

func TestFixE_RenameTableDistinctCount(t *testing.T) {
	defs := &resourceDefs{
		defined: map[resDef]bool{
			{typ: "style", name: "AlertDialog.AppCompat"}: true,
			{typ: "string", name: "app_name"}:             true,
			{typ: "id", name: "some_id"}:                  true,
		},
		styleables: map[string][]string{},
	}
	const prefix = "com_example_repacked_"
	table, renamed := buildResourceRenameTable(defs, prefix)
	// Distinct resources renamed: the style + the string = 2 (the id
	// is never renamed). The table itself holds 3 entries: the style
	// contributes both "AlertDialog.AppCompat" and its field form
	// "AlertDialog_AppCompat".
	if len(table) != 3 {
		t.Fatalf("setup: expected 3 table entries (plain + field form + string), got %d", len(table))
	}
	if renamed != 2 {
		t.Fatalf("distinct resources renamed must be 2, got %d (table has %d entries)", renamed, len(table))
	}
}
