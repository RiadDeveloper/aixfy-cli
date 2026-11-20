package config

import (
	"os"
	"path/filepath"
	"testing"
)

// B8: a second YAML document must error, not be silently ignored; a
// trailing "---" with no content is still fine.
func TestP2B8_SecondDocumentErrors(t *testing.T) {
	write := func(t *testing.T, yml string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "aixfy.yml")
		if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, err := LoadConfig(write(t, "min_sdk: 7\n---\nmin_sdk: 21\n")); err == nil {
		t.Fatalf("a second YAML document must fail LoadConfig")
	}
	if _, err := LoadConfig(write(t, "min_sdk: 7\n---\n")); err != nil {
		t.Fatalf("a trailing empty document must not fail LoadConfig: %v", err)
	}
	if _, err := LoadConfig(write(t, "min_sdk: 7\n")); err != nil {
		t.Fatalf("a single document must load: %v", err)
	}
}
