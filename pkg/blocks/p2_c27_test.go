package blocks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// C-P2-27: block generation on a case-insensitive filesystem — two
// components/blocks whose names differ only by case write the same
// per-name file.

func writeP2C27Comps(t *testing.T, dir, json string) string {
	t.Helper()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(raw, "components.json")
	if err := os.WriteFile(p, []byte(json), 0644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestP2C27_ComponentNamesDifferingOnlyByCase(t *testing.T) {
	dir := t.TempDir()
	j := `[{"name":"Foo","type":"com.x.Foo","iconName":"","events":[],"methods":[],"blockProperties":[],"properties":[]},` +
		`{"name":"foo","type":"com.x.foo","iconName":"","events":[],"methods":[],"blockProperties":[],"properties":[]}]`
	err := GenerateBlocksImages(writeP2C27Comps(t, dir, j), dir, false)
	if err == nil {
		t.Fatal("components Foo vs foo must fail loudly, got no error")
	}
	if !strings.Contains(err.Error(), `"Foo"`) || !strings.Contains(err.Error(), `"foo"`) {
		t.Fatalf("error must name both components, got: %v", err)
	}
}

func TestP2C27_MethodNamesDifferingOnlyByCase(t *testing.T) {
	dir := t.TempDir()
	j := `[{"name":"Comp","type":"com.x.Comp","iconName":"","events":[],"methods":[{"name":"Foo"},{"name":"foo"}],"blockProperties":[],"properties":[]}]`
	err := GenerateBlocksImages(writeP2C27Comps(t, dir, j), dir, false)
	if err == nil {
		t.Fatal("methods Foo vs foo must fail loudly, got no error")
	}
	if !strings.Contains(err.Error(), `"Foo"`) || !strings.Contains(err.Error(), `"foo"`) {
		t.Fatalf("error must name both methods, got: %v", err)
	}
}

func TestP2C27_DesignerPropertyNamesDifferingOnlyByCase(t *testing.T) {
	dir := t.TempDir()
	j := `[{"name":"Comp","type":"com.x.Comp","iconName":"","events":[],"methods":[],"blockProperties":[],"properties":[{"name":"Foo","editorType":"text","defaultValue":""},{"name":"foo","editorType":"text","defaultValue":""}]}]`
	err := GenerateBlocksImages(writeP2C27Comps(t, dir, j), dir, false)
	if err == nil {
		t.Fatal("designer properties Foo vs foo must fail loudly, got no error")
	}
	if !strings.Contains(err.Error(), `"Foo"`) || !strings.Contains(err.Error(), `"foo"`) {
		t.Fatalf("error must name both properties, got: %v", err)
	}
}

func TestP2C27_HelperTagsDifferingOnlyByCase(t *testing.T) {
	dir := t.TempDir()
	j := `[{"name":"Comp","type":"com.x.Comp","iconName":"","events":[],"methods":[{"name":"M","params":[` +
		`{"name":"a","type":"text","helper":{"type":"OPTION_LIST","data":{"tag":"Tag","defaultOpt":"A"}}},` +
		`{"name":"b","type":"text","helper":{"type":"OPTION_LIST","data":{"tag":"tag","defaultOpt":"A"}}}` +
		`]}],"blockProperties":[],"properties":[]}]`
	err := GenerateBlocksImages(writeP2C27Comps(t, dir, j), dir, false)
	if err == nil {
		t.Fatal("helper tags Tag vs tag must fail loudly, got no error")
	}
	if !strings.Contains(err.Error(), `"Tag"`) || !strings.Contains(err.Error(), `"tag"`) {
		t.Fatalf("error must name both tags, got: %v", err)
	}
}

func TestP2C27_DistinctNamesStillGenerate(t *testing.T) {
	dir := t.TempDir()
	j := `[{"name":"Foo","type":"com.x.Foo","iconName":"","events":[{"name":"Started","description":"x","params":[]}],"methods":[{"name":"DoThing"}],"blockProperties":[],"properties":[]},` +
		`{"name":"Bar","type":"com.x.Bar","iconName":"","events":[],"methods":[],"blockProperties":[],"properties":[]}]`
	if err := GenerateBlocksImages(writeP2C27Comps(t, dir, j), dir, false); err != nil {
		t.Fatalf("distinct names must still generate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "blocks", "appinventor", "Foo", "Method", "DoThing.png")); err != nil {
		t.Fatalf("DoThing.png missing: %v", err)
	}
}

// Exact duplicates are NOT this check's business: the same property
// twice (read-only + read-write) and the same helper tag twice with
// the same default are deduped downstream and must still generate.
func TestP2C27_ExactDuplicatesStillGenerate(t *testing.T) {
	dir := t.TempDir()
	j := `[{"name":"Comp","type":"com.x.Comp","iconName":"","events":[],"methods":[{"name":"M","params":[` +
		`{"name":"a","type":"text","helper":{"type":"OPTION_LIST","data":{"tag":"Mode","defaultOpt":"A"}}},` +
		`{"name":"b","type":"text","helper":{"type":"OPTION_LIST","data":{"tag":"Mode","defaultOpt":"A"}}}` +
		`]}],"blockProperties":[{"name":"Text","type":"text","rw":"read-only"},{"name":"Text","type":"text","rw":"read-write"}],"properties":[]}]`
	if err := GenerateBlocksImages(writeP2C27Comps(t, dir, j), dir, false); err != nil {
		t.Fatalf("exact duplicates must still generate: %v", err)
	}
}
