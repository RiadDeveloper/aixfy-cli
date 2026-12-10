package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// Desugar content gate (next round, item 2): a sources jar with no
// lambdas and no interface default/static methods must skip the
// desugarer JVM entirely. Fixtures are --release 8 classes
// compiled from Plain / WithLambda / WithDefault / PlainIface.

func readGateFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestClassNeedsDesugar(t *testing.T) {
	if got := classNeedsDesugar(readGateFixture(t, "desugar_gate_plain.class")); got {
		t.Error("plain class needs desugar, want false")
	}
	if got := classNeedsDesugar(readGateFixture(t, "desugar_gate_iface.class")); got {
		t.Error("abstract-only interface needs desugar, want false")
	}
	if got := classNeedsDesugar(readGateFixture(t, "desugar_gate_lambda.class")); !got {
		t.Error("lambda class does not need desugar, want true")
	}
	if got := classNeedsDesugar(readGateFixture(t, "desugar_gate_default.class")); !got {
		t.Error("default-method interface does not need desugar, want true")
	}
	// Unparseable bytes are conservative: run the desugarer.
	if got := classNeedsDesugar([]byte("not a class file")); !got {
		t.Error("garbage bytes do not need desugar, want true (conservative)")
	}
	if got := classNeedsDesugar(nil); !got {
		t.Error("empty bytes do not need desugar, want true (conservative)")
	}
}

func writeGateJar(t *testing.T, entries map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.jar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for name, data := range entries {
		fw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestJarNeedsDesugar(t *testing.T) {
	plain := readGateFixture(t, "desugar_gate_plain.class")
	lambda := readGateFixture(t, "desugar_gate_lambda.class")
	iface := readGateFixture(t, "desugar_gate_iface.class")
	deflt := readGateFixture(t, "desugar_gate_default.class")

	// Only plain classes (plus a non-class entry and a
	// multi-release variant, which the desugarer copies
	// through untouched): no desugar.
	if got := jarNeedsDesugar(writeGateJar(t, map[string][]byte{
		"com/example/Plain.class":       plain,
		"com/example/PlainIface.class":  iface,
		"META-INF/MANIFEST.MF":          []byte("Manifest-Version: 1.0\n"),
		"META-INF/versions/9/Foo.class": lambda, // variant: ignored
	})); got {
		t.Error("plain-only jar needs desugar, want false")
	}
	// One lambda class anywhere: desugar.
	if got := jarNeedsDesugar(writeGateJar(t, map[string][]byte{
		"com/example/Plain.class":      plain,
		"com/example/WithLambda.class": lambda,
	})); !got {
		t.Error("jar with a lambda class does not need desugar, want true")
	}
	// One default-method interface: desugar.
	if got := jarNeedsDesugar(writeGateJar(t, map[string][]byte{
		"com/example/WithDefault.class": deflt,
	})); !got {
		t.Error("jar with a default-method interface does not need desugar, want true")
	}
	// Unreadable jar: conservative, run the desugarer.
	if got := jarNeedsDesugar(filepath.Join(t.TempDir(), "missing.jar")); !got {
		t.Error("missing jar does not need desugar, want true (conservative)")
	}
}
