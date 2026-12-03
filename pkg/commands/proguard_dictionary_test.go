package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProguardClassObfuscationDictionary(t *testing.T) {
	dict := proguardClassObfuscationDictionary()
	// 52 + 52*62 + 52*62*62 names, minus exactly "R".
	want := 52 + 52*62 + 52*62*62 - 1
	if len(dict) != want {
		t.Fatalf("dictionary has %d names, want %d", len(dict), want)
	}
	seen := make(map[string]bool, len(dict))
	for i, name := range dict {
		if name == "R" {
			t.Fatalf("dictionary contains %q at index %d", name, i)
		}
		if seen[name] {
			t.Fatalf("dictionary duplicates %q at index %d", name, i)
		}
		seen[name] = true
		if len(name) < 1 || len(name) > proguardDictionaryMaxLen {
			t.Fatalf("dictionary entry %q has length %d", name, len(name))
		}
		// Valid Java identifier: starts with a letter, rest
		// letters or digits.
		c := name[0]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			t.Fatalf("dictionary entry %q does not start with a letter", name)
		}
		for j := 1; j < len(name); j++ {
			d := name[j]
			if !(d >= 'a' && d <= 'z' || d >= 'A' && d <= 'Z' || d >= '0' && d <= '9') {
				t.Fatalf("dictionary entry %q has invalid char %q", name, d)
			}
		}
	}
	// ProGuard's own order for the 1-char names, with "R" skipped:
	// a..z, A..Q, S..Z — so the class that would have become `R`
	// (the 44th in a package) takes `S` instead, and every earlier
	// class keeps the name it would have had.
	if dict[0] != "a" || dict[25] != "z" || dict[26] != "A" {
		t.Fatalf("1-char names start %q %q %q, want a z A", dict[0], dict[25], dict[26])
	}
	if dict[42] != "Q" || dict[43] != "S" || dict[50] != "Z" {
		t.Fatalf("names around R: %q %q %q, want Q S Z", dict[42], dict[43], dict[50])
	}
	if dict[51] != "aa" {
		t.Fatalf("first 2-char name = %q, want aa", dict[51])
	}
	// Lengths ascend: all 1-char names come before all 2-char ones.
	if len(dict[50]) != 1 || len(dict[51]) != 2 || len(dict[len(dict)-1]) != 3 {
		t.Fatalf("lengths do not ascend: %d %d %d", len(dict[50]), len(dict[51]), len(dict[len(dict)-1]))
	}
	// Deterministic: a second call produces the same list.
	again := proguardClassObfuscationDictionary()
	if len(again) != len(dict) {
		t.Fatalf("second call has %d names, want %d", len(again), len(dict))
	}
	for i := range dict {
		if again[i] != dict[i] {
			t.Fatalf("second call differs at index %d: %q vs %q", i, again[i], dict[i])
		}
	}
}

func TestWriteProguardClassDictionary(t *testing.T) {
	dir := t.TempDir()
	path, err := writeProguardClassDictionary(dir)
	if err != nil {
		t.Fatalf("writeProguardClassDictionary: %v", err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("dictionary path %q is not absolute", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read dictionary: %v", err)
	}
	want := strings.Join(proguardClassObfuscationDictionary(), "\n") + "\n"
	if string(data) != want {
		t.Fatalf("dictionary file content differs from generator output (%d bytes vs %d)", len(data), len(want))
	}
	if !strings.Contains(string(data), "\nS\n") || strings.Contains(string(data), "\nR\n") {
		t.Fatal("dictionary file must contain S as an entry and never R as an entry")
	}
}
