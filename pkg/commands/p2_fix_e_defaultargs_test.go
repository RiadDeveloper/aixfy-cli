package commands

// P2 fix-E repro tests (2026-11-21, T4 default_args HTML + empty
// defaults): applyDefaultArgs wrote components.json with MarshalIndent
// (HTML escaping ON, "<" -> \u003c), and an empty list/dict default
// encoded to "" — which the block renderer splits into one empty
// item/pair instead of an empty collection.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixE_DefaultArgsNoEscapeHTML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "components.json")
	comps := `[{"name":"PropTest","methods":[{"name":"TriggerEvent","params":[{"name":"message","type":"text"}]}]}]`
	if err := os.WriteFile(path, []byte(comps), 0644); err != nil {
		t.Fatal(err)
	}
	defaults := map[string]map[string]interface{}{
		"PropTest.TriggerEvent": {"message": "a < b & c"},
	}
	if err := applyDefaultArgs(path, defaults); err != nil {
		t.Fatalf("applyDefaultArgs: %v", err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `\u003c`) || strings.Contains(string(out), `\u0026`) {
		t.Fatalf("components.json must not HTML-escape defaults (\\u003c/\\u0026):\n%s", out)
	}
	if !strings.Contains(string(out), "a < b & c") {
		t.Fatalf("the default must stay literal:\n%s", out)
	}
}

func TestFixE_DefaultArgsEmptyListRejected(t *testing.T) {
	param := map[string]interface{}{"name": "items", "type": "list"}
	_, _, err := encodeParamDefault("Comp", "M", param, []interface{}{})
	if err == nil {
		t.Fatalf("an empty list default must fail loudly — it encodes as \"\", which the renderer splits into one empty item")
	}
}

func TestFixE_DefaultArgsEmptyDictRejected(t *testing.T) {
	param := map[string]interface{}{"name": "opts", "type": "dictionary"}
	_, _, err := encodeParamDefault("Comp", "M", param, map[string]interface{}{})
	if err == nil {
		t.Fatalf("an empty dictionary default must fail loudly — it encodes as \"\", which the renderer splits into one empty pair")
	}
}
