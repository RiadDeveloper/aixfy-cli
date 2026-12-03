package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// B-L6 (review loop 2026-12-03, cycle 1): `repositories:` entries
// are URLs both resolvers take verbatim — the Maven path joins them
// into HTTP requests, the Gradle path renders them into the
// generated build script. A newline in an entry (a YAML block
// scalar, or a pasted multi-line value) used to reach the Gradle
// script raw and fail the sync with a Groovy parse error naming no
// `aixfy.yml` entry, so invalid entries fail at load time here,
// with the entry named.
func TestLoadConfigRepositoriesInvalid(t *testing.T) {
	cases := []struct {
		name string
		yml  string
		want string
	}{
		// The \\n / \\r reach the YAML file as escapes, so the
		// decoded value carries a real newline / CR.
		{"newline in URL", "repositories:\n  - \"https://example.com/ma\\nven2\"\n", "contains a control character"},
		{"carriage return in URL", "repositories:\n  - \"https://example.com/ma\\rven2\"\n", "contains a control character"},
		{"empty entry", "repositories:\n  - ''\n", "an entry is empty"},
		{"no scheme", "repositories:\n  - 'example.com/maven2'\n", "not a valid repository URL"},
		{"hostless http", "repositories:\n  - 'http:///maven2'\n", "needs a host"},
		{"unsupported scheme", "repositories:\n  - 'ftp://example.com/maven2'\n", "not a valid repository URL"},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfig(p)
		if err == nil {
			t.Errorf("%s: LoadConfig should have failed", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q should contain %q", tc.name, err.Error(), tc.want)
		}
	}
}

// B-L6: well-formed http(s) and file:// repository URLs still load.
func TestLoadConfigRepositoriesValid(t *testing.T) {
	cfg := writeCompileSDKYml(t, "repositories:\n  - 'https://jitpack.io'\n  - 'https://example.com/maven2'\n  - 'file:///opt/maven-repo'\n")
	if len(cfg.Repositories) != 3 {
		t.Fatalf("Repositories = %v, want 3 entries", cfg.Repositories)
	}
}
