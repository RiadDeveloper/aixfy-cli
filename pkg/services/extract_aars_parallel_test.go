package services

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Item 12 (2026-12-10 speed round): AAR extraction runs in
// parallel — each AAR unzips into its own dest dir, so a cold sync
// with dozens of AARs tracks the core count instead of unzipping
// one file at a time.

// Twelve remote AARs (outside deps/, so each extracts next to
// itself) must all extract with their own contents, the count
// must say 12, and a second call must extract nothing — every
// extraction is reused.
func TestExtractAarsParallelExtractsAll(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	var aars []string
	for i := 0; i < 12; i++ {
		aar := filepath.Join(dir, "store", fmt.Sprintf("lib-%02d.aar", i))
		writeTestAar(t, aar, fmt.Sprintf("MARKER-%02d", i))
		aars = append(aars, aar)
	}
	n, err := ls.ExtractAars(aars)
	if err != nil {
		t.Fatalf("ExtractAars: %v", err)
	}
	if n != 12 {
		t.Errorf("ExtractAars count = %d, want 12", n)
	}
	for i, aar := range aars {
		dest := filepath.Join(filepath.Dir(aar), fmt.Sprintf("lib-%02d", i))
		raw, err := os.ReadFile(filepath.Join(dest, "classes.jar"))
		if err != nil {
			t.Errorf("AAR %d: classes.jar missing after extraction: %v", i, err)
			continue
		}
		if string(raw) != fmt.Sprintf("MARKER-%02d", i) {
			t.Errorf("AAR %d: extracted marker %q, want MARKER-%02d", i, raw, i)
		}
	}
	// Warm: every extraction is valid now, so nothing re-extracts.
	n, err = ls.ExtractAars(aars)
	if err != nil {
		t.Fatalf("ExtractAars again: %v", err)
	}
	if n != 0 {
		t.Errorf("warm ExtractAars count = %d, want 0", n)
	}
}

// The same AAR listed twice must extract once, not race two
// workers into the same dest dir.
func TestExtractAarsDuplicateAarExtractsOnce(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	aar := filepath.Join(dir, "store", "dup.aar")
	writeTestAar(t, aar, "MARKER-DUP")
	n, err := ls.ExtractAars([]string{aar, aar, aar})
	if err != nil {
		t.Fatalf("ExtractAars duplicate: %v", err)
	}
	if n != 1 {
		t.Errorf("ExtractAars duplicate count = %d, want 1", n)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(aar), "dup", "classes.jar"))
	if err != nil || string(raw) != "MARKER-DUP" {
		t.Errorf("duplicate extraction contents = %q, err %v, want MARKER-DUP", raw, err)
	}
}

// A corrupt AAR fails the call with the count of extractions
// before it in input order — the same contract the sequential
// loop kept — and a valid AAR before the failure still extracts.
func TestExtractAarsFirstErrorInInputOrder(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	good0 := filepath.Join(dir, "store", "good0.aar")
	writeTestAar(t, good0, "MARKER-GOOD0")
	bad := filepath.Join(dir, "store", "bad.aar")
	if err := os.MkdirAll(filepath.Dir(bad), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("not a zip"), 0644); err != nil {
		t.Fatal(err)
	}
	good1 := filepath.Join(dir, "store", "good1.aar")
	writeTestAar(t, good1, "MARKER-GOOD1")

	n, err := ls.ExtractAars([]string{good0, bad, good1})
	if err == nil {
		t.Fatalf("corrupt AAR: want an error, got nil (count %d)", n)
	}
	if n != 1 {
		t.Errorf("corrupt AAR: count = %d, want 1 (only the extraction before the failure)", n)
	}
	raw, rerr := os.ReadFile(filepath.Join(filepath.Dir(good0), "good0", "classes.jar"))
	if rerr != nil || string(raw) != "MARKER-GOOD0" {
		t.Errorf("valid AAR before the failure did not extract: %q, %v", raw, rerr)
	}
}
