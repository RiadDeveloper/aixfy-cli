package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func writeComponentsJSON(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "components.json")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	return path
}

func readBlockNames(t *testing.T, path string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read components.json: %v", err)
	}
	var comps []struct {
		Name    string `json:"name"`
		Methods []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"methods"`
		Events []struct {
			Name string `json:"name"`
		} `json:"events"`
		BlockProperties []struct {
			Name string `json:"name"`
			RW   string `json:"rw"`
		} `json:"blockProperties"`
		Properties []struct {
			Name string `json:"name"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &comps); err != nil {
		t.Fatalf("parse components.json: %v", err)
	}
	if len(comps) != 1 {
		t.Fatalf("want 1 component, got %d", len(comps))
	}
	names := map[string][]string{}
	for _, m := range comps[0].Methods {
		names["methods"] = append(names["methods"], m.Name)
	}
	for _, e := range comps[0].Events {
		names["events"] = append(names["events"], e.Name)
	}
	for _, p := range comps[0].BlockProperties {
		names["blockProperties"] = append(names["blockProperties"], p.Name)
	}
	for _, p := range comps[0].Properties {
		names["properties"] = append(names["properties"], p.Name)
	}
	return names
}

// TestApplyAlphabeticalBlockOrder verifies -a/--alphabetical: each
// kind sorts A–Z on its own (kinds are never mixed), sorting is
// case-insensitive and stable, a getter+setter pair stays one
// entry, the Designer `properties` list is left alone, and an
// already-sorted file is left byte-identical.
func TestApplyAlphabeticalBlockOrder(t *testing.T) {
	const input = `[{"name": "Comp", "type": "com.x.Comp", ` +
		`"methods": [{"name": "Zebra"}, {"name": "Apple"}, {"name": "banana"}, {"name": "cherry"}], ` +
		`"events": [{"name": "Zulu"}, {"name": "Apple"}], ` +
		`"blockProperties": [{"name": "Text", "type": "text", "rw": "read-write"}, {"name": "Align", "type": "text", "rw": "read-write"}], ` +
		`"properties": [{"name": "Zulu"}, {"name": "Alpha"}]}]`

	t.Run("each kind sorts A-Z, kinds not mixed", func(t *testing.T) {
		path := writeComponentsJSON(t, input)
		if err := applyAlphabeticalBlockOrder(path); err != nil {
			t.Fatalf("applyAlphabeticalBlockOrder: %v", err)
		}
		got := readBlockNames(t, path)
		want := map[string][]string{
			"methods":         {"Apple", "banana", "cherry", "Zebra"},
			"events":          {"Apple", "Zulu"},
			"blockProperties": {"Align", "Text"},
			// Designer properties are not blocks: untouched.
			"properties": {"Zulu", "Alpha"},
		}
		for kind, w := range want {
			if strings.Join(got[kind], ",") != strings.Join(w, ",") {
				t.Errorf("%s = %v, want %v", kind, got[kind], w)
			}
		}
	})

	t.Run("getter+setter pair stays one entry", func(t *testing.T) {
		path := writeComponentsJSON(t, input)
		if err := applyAlphabeticalBlockOrder(path); err != nil {
			t.Fatalf("applyAlphabeticalBlockOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var comps []struct {
			BlockProperties []struct {
				Name string `json:"name"`
				RW   string `json:"rw"`
			} `json:"blockProperties"`
		}
		if err := json.Unmarshal(data, &comps); err != nil {
			t.Fatalf("parse: %v", err)
		}
		props := comps[0].BlockProperties
		if len(props) != 2 {
			t.Fatalf("blockProperties = %d entries, want 2 (one per property)", len(props))
		}
		for _, p := range props {
			if p.RW != "read-write" {
				t.Errorf("property %q rw = %q, want read-write (getter+setter merged entry)", p.Name, p.RW)
			}
		}
	})

	t.Run("stable for equal names, case-insensitive", func(t *testing.T) {
		const dup = `[{"name": "Comp", ` +
			`"methods": [{"name": "add", "description": "lower first"}, {"name": "Add", "description": "upper second"}, {"name": "Apple"}, {"name": "banana"}], ` +
			`"events": [], "blockProperties": [], "properties": []}]`
		path := writeComponentsJSON(t, dup)
		if err := applyAlphabeticalBlockOrder(path); err != nil {
			t.Fatalf("applyAlphabeticalBlockOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var comps []struct {
			Methods []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"methods"`
		}
		if err := json.Unmarshal(data, &comps); err != nil {
			t.Fatalf("parse: %v", err)
		}
		var got []string
		for _, m := range comps[0].Methods {
			got = append(got, m.Name+":"+m.Description)
		}
		// "add" and "Add" compare equal case-insensitively, so
		// they keep their original relative order.
		want := []string{"add:lower first", "Add:upper second", "Apple:", "banana:"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("methods = %v, want %v", got, want)
		}
	})

	t.Run("already sorted file left byte-identical", func(t *testing.T) {
		const sorted = `[{"name": "Comp", "methods": [{"name": "Apple"}, {"name": "Zebra"}], "events": [], "blockProperties": [], "properties": []}]`
		path := writeComponentsJSON(t, sorted)
		if err := applyAlphabeticalBlockOrder(path); err != nil {
			t.Fatalf("applyAlphabeticalBlockOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(data) != sorted {
			t.Errorf("already-sorted file changed:\n got: %s\nwant: %s", data, sorted)
		}
	})

	t.Run("pretty-printed file keeps its bytes except order", func(t *testing.T) {
		const pretty = "[\n  {\n    \"name\": \"Comp\",\n    \"type\": \"com.x.Comp\",\n    \"properties\": [],\n    \"blockProperties\": [\n      {\n        \"name\": \"Zulu\",\n        \"type\": \"text\",\n        \"rw\": \"read-write\"\n      },\n      {\n        \"name\": \"Alpha\",\n        \"type\": \"text\",\n        \"rw\": \"read-write\"\n      }\n    ],\n    \"events\": [],\n    \"methods\": []\n  }\n]\n"
		const want = "[\n  {\n    \"name\": \"Comp\",\n    \"type\": \"com.x.Comp\",\n    \"properties\": [],\n    \"blockProperties\": [\n      {\n        \"name\": \"Alpha\",\n        \"type\": \"text\",\n        \"rw\": \"read-write\"\n      },\n      {\n        \"name\": \"Zulu\",\n        \"type\": \"text\",\n        \"rw\": \"read-write\"\n      }\n    ],\n    \"events\": [],\n    \"methods\": []\n  }\n]\n"
		path := writeComponentsJSON(t, pretty)
		if err := applyAlphabeticalBlockOrder(path); err != nil {
			t.Fatalf("applyAlphabeticalBlockOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(data) != want {
			t.Errorf("pretty file mismatch:\n got: %s\nwant: %s", data, want)
		}
	})

	t.Run("missing keys and empty arrays untouched", func(t *testing.T) {
		const bare = `[{"name": "Comp"}]`
		path := writeComponentsJSON(t, bare)
		if err := applyAlphabeticalBlockOrder(path); err != nil {
			t.Fatalf("applyAlphabeticalBlockOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(data) != bare {
			t.Errorf("bare file changed:\n got: %s\nwant: %s", data, bare)
		}
	})

	t.Run("invalid JSON errors", func(t *testing.T) {
		path := writeComponentsJSON(t, `[{"name": "Comp",]`)
		if err := applyAlphabeticalBlockOrder(path); err == nil {
			t.Fatal("want an error for invalid JSON, got none")
		}
		path = writeComponentsJSON(t, `{"name": "Comp"}`)
		if err := applyAlphabeticalBlockOrder(path); err == nil {
			t.Fatal("want an error for a non-array top level, got none")
		}
	})
}

// TestBuildHasAlphabeticalFlag verifies both `aixfy build` and
// `aixfy sync build` expose --alphabetical with the -a shorthand:
// -a is free on both commands (build uses d/r/s/o/x/b/m/w, sync
// build d/r/s/o/x/b/m/f), and the root's persistent -v/-c do not
// collide with it. The help-collision test only runs --help; this
// one checks the flag itself exists.
func TestBuildHasAlphabeticalFlag(t *testing.T) {
	root := &cobra.Command{Use: "aixfy"}
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "Pass to manually specify project directory.")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "Turns on verbose logging.")
	root.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "Whether output should be colorized or not (false forces plain output).")
	registerSubcommands(root)

	for _, path := range [][]string{{"build"}, {"sync", "build"}} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("Find(%v): %v", path, err)
		}
		f := cmd.Flags().Lookup("alphabetical")
		if f == nil {
			t.Fatalf("aixfy %v has no --alphabetical flag", path)
		}
		if f.Shorthand != "a" {
			t.Fatalf("aixfy %v --alphabetical shorthand = %q, want \"a\"", path, f.Shorthand)
		}
		if f.DefValue != "false" {
			t.Fatalf("aixfy %v --alphabetical default = %q, want \"false\" (off unless passed)", path, f.DefValue)
		}
	}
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

	t.Run("B-P2-19 leading indent preserved", func(t *testing.T) {
		// The old RawMessage re-join claimed "bytes preserved
		// exactly" but dropped the indent before every entry,
		// so a pretty-printed file came back flattened.
		const pretty = "[\n  {\n    \"name\": \"B\",\n    \"version\": \"1\"\n  },\n  {\n    \"name\": \"A\",\n    \"version\": \"2\"\n  }\n]\n"
		const want = "[\n  {\n    \"name\": \"A\",\n    \"version\": \"2\"\n  },\n  {\n    \"name\": \"B\",\n    \"version\": \"1\"\n  }\n]\n"
		path := writeComponentsJSON(t, pretty)
		if err := applyComponentOrder(path, []string{"A"}, nil); err != nil {
			t.Fatalf("applyComponentOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(data) != want {
			t.Errorf("reordered file differs:\n got: %q\nwant: %q", data, want)
		}
	})

	t.Run("B-P2-19 already ordered leaves file untouched", func(t *testing.T) {
		const pretty = "[\n  {\n    \"name\": \"A\",\n    \"version\": \"1\"\n  },\n  {\n    \"name\": \"B\",\n    \"version\": \"2\"\n  }\n]\n"
		path := writeComponentsJSON(t, pretty)
		if err := applyComponentOrder(path, []string{"A", "B"}, nil); err != nil {
			t.Fatalf("applyComponentOrder: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(data) != pretty {
			t.Errorf("file changed although already ordered:\n got: %q\nwant: %q", data, pretty)
		}
	})
}
