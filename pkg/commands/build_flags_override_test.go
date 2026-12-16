package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// --docs=false / --versioned-aix=false must override the yml
// settings for one build; without the flag the yml decides.
func TestEffectiveDocsAndVersionedOverrides(t *testing.T) {
	cfg := &config.Config{GenDocs: true, VersionedAix: true}
	bc := &BuildCommand{}
	if !bc.effectiveDocs(cfg) || !bc.effectiveVersionedAix(cfg) {
		t.Fatal("yml settings should apply when flags are absent")
	}
	bc.docsSet, bc.docs = true, false
	bc.versionedSet, bc.versionedAix = true, false
	if bc.effectiveDocs(cfg) || bc.effectiveVersionedAix(cfg) {
		t.Fatal("explicit =false flags must override the yml")
	}
	cfg = &config.Config{}
	bc.docs, bc.versionedAix = true, true
	if !bc.effectiveDocs(cfg) || !bc.effectiveVersionedAix(cfg) {
		t.Fatal("explicit =true flags must enable the outputs")
	}
	bc.docsSet, bc.versionedSet = false, false
	if !bc.effectiveDocs(cfg) || !bc.effectiveVersionedAix(cfg) {
		t.Fatal("direct bc.docs/bc.versionedAix callers must still force on")
	}
}

// A build that does not generate docs must not leave a stale
// out/documentation.md behind (its block images are removed).
func TestRemoveStaleDocumentation(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0755); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(out, "documentation.md")
	if err := os.WriteFile(doc, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleDocumentation(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(doc); !os.IsNotExist(err) {
		t.Fatal("stale documentation.md was not removed")
	}
	if err := removeStaleDocumentation(dir); err != nil {
		t.Fatalf("missing documentation.md must not error: %v", err)
	}
}

// Deleted side outputs must defeat the fingerprint skip: the
// repeat command asked for those files.
func TestMissingRequestedBuildOutputs(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := &BuildCommand{fs: fs, docs: true}
	cfg := &config.Config{}
	aix := filepath.Join(dir, "out", "x.aix")
	if got := bc.missingRequestedBuildOutputs(cfg, false, false, false, false, aix); got == "" {
		t.Fatal("missing documentation.md not reported")
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(filepath.Join(out, "blocks"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "documentation.md"), []byte("d"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := bc.missingRequestedBuildOutputs(cfg, false, false, false, false, aix); got == "" {
		t.Fatal("empty out/blocks not reported")
	}
	if err := os.WriteFile(filepath.Join(out, "blocks", "b.png"), []byte("p"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := bc.missingRequestedBuildOutputs(cfg, false, false, false, false, aix); got != "" {
		t.Fatalf("all outputs present, got missing %q", got)
	}
	if got := bc.missingRequestedBuildOutputs(cfg, false, true, false, false, aix); got == "" {
		t.Fatal("missing mapping not reported for an R8 build")
	}
	if got := bc.missingRequestedBuildOutputs(cfg, false, false, false, true, aix); got == "" {
		t.Fatal("missing debug intermediates not reported")
	}
}

// A fresh dependency-free project needs no project sync, even
// with no last_sync.json on disk yet.
func TestDoProjectDepsNeedSyncNoDeps(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), realRepoLib(t, dir))
	if dc.doProjectDepsNeedSync(&config.Config{}, nil) {
		t.Fatal("dependency-free project reported as needing a project sync")
	}
	cfg := &config.Config{Dependencies: []string{"com.example:demo:1.0"}}
	if !dc.doProjectDepsNeedSync(cfg, nil) {
		t.Fatal("project with an unsynced dependency reported as synced")
	}
}

func TestProguardOptimizerCrash(t *testing.T) {
	crash := []string{"Unexpected error", "java.lang.NullPointerException: Cannot invoke \"proguard.optimize.info.ClassOptimizationInfo.isSimpleEnum()\""}
	if !proguardOptimizerCrash(crash) {
		t.Fatal("optimizer NPE not detected")
	}
	if proguardOptimizerCrash([]string{"Error: missing class com.example.Foo"}) {
		t.Fatal("ordinary ProGuard error misread as optimizer crash")
	}
}

// -o strips Kotlin metadata files and module-info, but keeps
// the metadata when kotlin-reflect ships.
func TestStripOptimizeEntries(t *testing.T) {
	makeJar := func(t *testing.T, names ...string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "in.jar")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for _, n := range names {
			w, err := zw.Create(n)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return path
	}
	names := func(t *testing.T, path string) map[string]bool {
		t.Helper()
		zr, err := zip.OpenReader(path)
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		out := map[string]bool{}
		for _, f := range zr.File {
			out[f.Name] = true
		}
		return out
	}
	bc := &BuildCommand{lgr: services.NewLogger()}
	jar := makeJar(t, "com/example/Foo.class", "kotlin/kotlin.kotlin_builtins", "META-INF/main.kotlin_module", "module-info.class", "META-INF/versions/9/module-info.class")
	if err := bc.stripOptimizeEntries(jar); err != nil {
		t.Fatal(err)
	}
	got := names(t, jar)
	if len(got) != 1 || !got["com/example/Foo.class"] {
		t.Fatalf("optimize strip left %v", got)
	}
	jar = makeJar(t, "com/example/Foo.class", "kotlin/reflect/jvm/internal/KClassImpl.class", "kotlin/kotlin.kotlin_builtins", "module-info.class")
	if err := bc.stripOptimizeEntries(jar); err != nil {
		t.Fatal(err)
	}
	got = names(t, jar)
	if !got["kotlin/kotlin.kotlin_builtins"] || got["module-info.class"] {
		t.Fatalf("reflect build must keep builtins, drop module-info; left %v", got)
	}
}

// The gen_docs notice appears only when a plain build (no
// --docs) generated docs because aixfy.yml says gen_docs:
// true — never on a --docs build, a --docs=false build, or a
// gen_docs: false project.
func TestGenDocsNotice(t *testing.T) {
	cfg := &config.Config{GenDocs: true}
	bc := &BuildCommand{}
	notice := bc.genDocsNotice(cfg, 500*time.Millisecond)
	if !strings.Contains(notice, "500ms") || !strings.Contains(notice, "gen_docs: true") ||
		!strings.Contains(notice, "gen_docs: false") || !strings.Contains(notice, "--docs") {
		t.Fatalf("plain gen_docs:true notice = %q", notice)
	}
	bc.docsSet, bc.docs = true, true
	if got := bc.genDocsNotice(cfg, time.Second); got != "" {
		t.Fatalf("--docs build notice = %q, want empty", got)
	}
	bc.docs = false
	if got := bc.genDocsNotice(cfg, time.Second); got != "" {
		t.Fatalf("--docs=false build notice = %q, want empty", got)
	}
	bc.docsSet, bc.docs = false, true
	if got := bc.genDocsNotice(cfg, time.Second); got != "" {
		t.Fatalf("direct bc.docs notice = %q, want empty", got)
	}
	bc.docs = false
	if got := bc.genDocsNotice(&config.Config{GenDocs: false}, time.Second); got != "" {
		t.Fatalf("gen_docs:false notice = %q, want empty", got)
	}
	if got := bc.genDocsNotice(nil, time.Second); got != "" {
		t.Fatalf("nil cfg notice = %q, want empty", got)
	}
}
