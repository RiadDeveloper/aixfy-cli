package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeComponentsJSON(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "components.json")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	return path
}

func readNames(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read components.json: %v", err)
	}
	var entries []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("parse components.json: %v", err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name
	}
	return names
}

// TestApplyComponentOrder verifies the aixfy.yml `components:` list:
// listed names come first in that order, unlisted components keep
// their original relative order after them, unknown names warn and
// are ignored, and an empty order leaves the file byte-identical.
func TestApplyComponentOrder(t *testing.T) {
	const input = `[{"name": "AdMobAppOpen", "version": "1"}, {"name": "AdMobBanner", "version": "1"}, {"name": "AdMobConsent", "version": "1"}, {"name": "AdMobSdk", "version": "1"}]`

	t.Run("listed first, unlisted keep order", func(t *testing.T) {
		path := writeComponentsJSON(t, input)
		var warnings []string
		if err := applyComponentOrder(path, []string{"AdMobSdk", "AdMobConsent"}, func(m string) { warnings = append(warnings, m) }); err != nil {
			t.Fatalf("applyComponentOrder: %v", err)
		}
		got := readNames(t, path)
		want := []string{"AdMobSdk", "AdMobConsent", "AdMobAppOpen", "AdMobBanner"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("order = %v, want %v", got, want)
		}
		if len(warnings) != 0 {
			t.Errorf("unexpected warnings: %v", warnings)
		}
	})

	t.Run("unknown name warns and is ignored", func(t *testing.T) {
		path := writeComponentsJSON(t, input)
		var warnings []string
		if err := applyComponentOrder(path, []string{"AdMobSdk", "NoSuchComponent", "AdMobBanner"}, func(m string) { warnings = append(warnings, m) }); err != nil {
			t.Fatalf("applyComponentOrder: %v", err)
		}
		got := readNames(t, path)
		want := []string{"AdMobSdk", "AdMobBanner", "AdMobAppOpen", "AdMobConsent"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("order = %v, want %v", got, want)
		}
		if len(warnings) != 1 || !strings.Contains(warnings[0], "NoSuchComponent") {
			t.Errorf("warnings = %v, want one naming NoSuchComponent", warnings)
		}
	})

	t.Run("duplicate name in order placed once", func(t *testing.T) {
		path := writeComponentsJSON(t, input)
		if err := applyComponentOrder(path, []string{"AdMobBanner", "AdMobBanner"}, nil); err != nil {
			t.Fatalf("applyComponentOrder: %v", err)
		}
		got := readNames(t, path)
		want := []string{"AdMobBanner", "AdMobAppOpen", "AdMobConsent", "AdMobSdk"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("order = %v, want %v", got, want)
		}
	})

	t.Run("empty order leaves file untouched", func(t *testing.T) {
		path := writeComponentsJSON(t, input)
		if err := applyComponentOrder(path, nil, nil); err != nil {
			t.Fatalf("applyComponentOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(data) != input {
			t.Errorf("file changed with empty order:\n got: %s\nwant: %s", data, input)
		}
	})

	t.Run("entry bytes preserved", func(t *testing.T) {
		// An entry carrying extra fields must survive the reorder
		// byte-for-byte; only the order changes.
		const rich = `[{"name": "B", "version": "1", "extra": {"x": [1, 2]}}, {"name": "A", "version": "2"}]`
		path := writeComponentsJSON(t, rich)
		if err := applyComponentOrder(path, []string{"A"}, nil); err != nil {
			t.Fatalf("applyComponentOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if !strings.Contains(string(data), `"extra": {"x": [1, 2]}`) && !strings.Contains(string(data), `"extra":{"x":[1,2]}`) {
			t.Errorf("entry bytes not preserved:\n%s", data)
		}
	})
}
