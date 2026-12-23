package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Cycle-8 round-5 batch B: B8R5-01, B8R5-02.

// B8R5-01: classpathSourcesWithDeps (the VS Code sources map)
// stat'ed a dead sources jar and `continue`d silently, while the
// IntelliJ/Eclipse writers warn once through
// checkEditorSourcesJar. In a --ide vscode-only run nothing warned
// at all. The VS Code writer now routes through the same guard.

// Writer level: a live binary with a dead sources jar is dropped
// from the sources map with one warning in create's wording, for
// provided and extension artifacts alike, while a healthy pair
// still maps.
func TestCycle8R5B_ClasspathSourcesWarnsDeadSourcesJar(t *testing.T) {
	projectDir := t.TempDir()
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()
	liveJar := filepath.Join(projectDir, "live.jar")
	makeTestJar(t, liveJar, "com/example/Live.class")
	deadSrc := filepath.Join(projectDir, "live-sources.jar")
	goodJar := filepath.Join(projectDir, "good.jar")
	goodSrc := filepath.Join(projectDir, "good-sources.jar")
	makeTestJar(t, goodJar, "com/example/Good.class")
	if err := os.WriteFile(goodSrc, []byte("fake sources"), 0644); err != nil {
		t.Fatal(err)
	}
	half := resolver.Artifact{Coordinate: "com.example:half:1.0", Packaging: "jar", ArtifactFile: liveJar, Scope: resolver.ScopeProvided, SourcesJar: deadSrc}
	good := resolver.Artifact{Coordinate: "com.example:good:1.0", Packaging: "jar", ArtifactFile: goodJar, Scope: resolver.ScopeProvided, SourcesJar: goodSrc}

	var warned []string
	srcMap, err := classpathSourcesWithDeps(lib, cfg, []resolver.Artifact{half, good}, func(msg string) { warned = append(warned, msg) })
	if err != nil {
		t.Fatalf("classpathSourcesWithDeps: %v", err)
	}
	if _, ok := srcMap[liveJar]; ok {
		t.Errorf("dead sources jar mapped for the live binary: %v", srcMap)
	}
	if srcMap[goodJar] != goodSrc {
		t.Fatalf("sources = %v, want the good jar's sources mapped", srcMap)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "skipping provided com.example:half:1.0 sources jar") || !strings.Contains(warned[0], deadSrc) {
		t.Fatalf("warnings = %v, want one naming the stale sources jar and dead path", warned)
	}

	// An extension artifact warns with the dependency wording.
	extJar := filepath.Join(projectDir, "ext.jar")
	makeTestJar(t, extJar, "com/example/Ext.class")
	extDeadSrc := filepath.Join(projectDir, "ext-sources.jar")
	ext := resolver.Artifact{Coordinate: "com.example:ext:1.0", Packaging: "jar", ArtifactFile: extJar, Scope: resolver.ScopeCompile, SourcesJar: extDeadSrc}
	warned = nil
	srcMap, err = classpathSourcesWithDeps(lib, cfg, []resolver.Artifact{ext}, func(msg string) { warned = append(warned, msg) })
	if err != nil {
		t.Fatalf("classpathSourcesWithDeps (extension): %v", err)
	}
	if len(srcMap) != 0 {
		t.Fatalf("extension artifact leaked its dead sources jar: %v", srcMap)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "Skipping dependency com.example:ext:1.0 sources jar in editor files") || !strings.Contains(warned[0], extDeadSrc) {
		t.Fatalf("warnings = %v, want one naming the stale extension sources jar and dead path", warned)
	}
}

// End to end: `ide --ide vscode` on a project whose box entry has
// a live binary and a dead sources jar warns exactly once and
// writes no dead path into the VS Code files (the B8R5-01 live
// repro — the full-`ide` run masked this because the IntelliJ
// pass warned first through the shared warnOnce).
func TestCycle8R5B_IdeVscodeWarnsDeadSourcesJarOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	liveJar := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21.jar")
	deadSrc := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21-sources.jar")
	if err := os.WriteFile(liveJar, []byte("fake binary jar"), 0644); err != nil {
		t.Fatalf("write binary jar: %v", err)
	}
	half := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeProvided,
		ArtifactFile: liveJar, Packaging: "jar", SourcesJar: deadSrc,
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(map[string]resolver.Artifact{
		half.Coordinate: half,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	var code int
	captureStdout(t, func() { code = cc.Run("SrcVscode", "com.example", "Tester", "java", 4, false, false) })
	if code != 0 {
		t.Fatalf("create returned %d, want 0", code)
	}
	proj := filepath.Join(dir, "SrcVscode")
	fs2, err := services.NewFileService(proj, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (project): %v", err)
	}
	lib2, err := services.NewLibService(fs2, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService (project): %v", err)
	}
	ic := NewIdeCommand(fs2, services.NewLogger(), lib2)
	ic.editor = editorVSCode
	out := captureStdout(t, func() { code = ic.Run() })
	if code != 0 {
		t.Fatalf("ide returned %d, want 0: %q", code, out)
	}
	if n := strings.Count(out, "skipping provided org.jetbrains.kotlin:kotlin-stdlib:2.4.21 sources jar"); n != 1 {
		t.Fatalf("sources-jar warning printed %d times, want exactly 1: %q", n, out)
	}
	if !strings.Contains(out, deadSrc) {
		t.Fatalf("the warning does not name the dead sources path %s: %q", deadSrc, out)
	}
	for _, f := range []string{
		filepath.Join(proj, ".vscode", "settings.json"),
		filepath.Join(proj, "workspace.json"),
	} {
		data, err := os.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("read %s: %v", f, err)
		}
		if strings.Contains(string(data), deadSrc) {
			t.Errorf("dead sources jar %s leaked into %s", deadSrc, f)
		}
	}
}

// B8R5-02: `create` declared iconName = "icon.png" in all three
// language templates even when the default icon copy failed (no
// AIXFY_HOME/icon.png), so the fresh project's first build failed
// naming the missing icon — the same shape M8R4-02 fixed for
// migrate. When the icon is not there, the scaffolded source must
// not declare it, so the project builds out of the box.
func TestCycle8R5B_CreateOmitsIconNameWhenIconMissing(t *testing.T) {
	for _, lang := range []string{"java", "kotlin", "xtend"} {
		t.Run(lang, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("AIXFY_HOME", home)
			dir := t.TempDir()
			fs, err := services.NewFileService(dir, services.NewLogger())
			if err != nil {
				t.Fatalf("NewFileService: %v", err)
			}
			lib, err := services.NewLibService(fs, services.NewLogger())
			if err != nil {
				t.Fatalf("NewLibService: %v", err)
			}
			cc := NewCreateCommand(fs, services.NewLogger(), lib)
			var code int
			out := captureStdout(t, func() { code = cc.Run("NoIcon", "com.example", "Tester", lang, 4, false, false) })
			if code != 0 {
				t.Fatalf("create returned %d, want 0: %q", code, out)
			}
			// Since the embedded default icon (2026-12-21), a
			// missing AIXFY_HOME/icon.png is no longer a failure:
			// create writes the embedded icon instead.
			if strings.Contains(out, "Could not copy default icon.png") {
				t.Errorf("unexpected icon-copy warning with the embedded fallback: %q", out)
			}
			proj := filepath.Join(dir, "NoIcon")
			ext := map[string]string{"java": "java", "kotlin": "kt", "xtend": "xtend"}[lang]
			srcPath := filepath.Join(proj, "src", "com", "example", "noicon", "NoIcon."+ext)
			src, err := os.ReadFile(srcPath)
			if err != nil {
				t.Fatalf("read %s: %v", srcPath, err)
			}
			if !strings.Contains(string(src), `iconName = "icon.png"`) {
				t.Errorf("scaffolded source lost iconName although the embedded icon ships:\n%s", src)
			}
			if _, err := os.Stat(filepath.Join(proj, "assets", "icon.png")); err != nil {
				t.Errorf("embedded assets/icon.png was not written: %v", err)
			}
		})
	}

	// Positive control: with the default icon present, create
	// still declares iconName and copies the file.
	t.Run("icon present", func(t *testing.T) {
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "icon.png"), []byte("fake png"), 0644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AIXFY_HOME", home)
		dir := t.TempDir()
		fs, err := services.NewFileService(dir, services.NewLogger())
		if err != nil {
			t.Fatalf("NewFileService: %v", err)
		}
		lib, err := services.NewLibService(fs, services.NewLogger())
		if err != nil {
			t.Fatalf("NewLibService: %v", err)
		}
		cc := NewCreateCommand(fs, services.NewLogger(), lib)
		var code int
		out := captureStdout(t, func() { code = cc.Run("WithIcon", "com.example", "Tester", "java", 4, false, false) })
		if code != 0 {
			t.Fatalf("create returned %d, want 0: %q", code, out)
		}
		proj := filepath.Join(dir, "WithIcon")
		src, err := os.ReadFile(filepath.Join(proj, "src", "com", "example", "withicon", "WithIcon.java"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), `iconName = "icon.png"`) {
			t.Errorf("scaffolded source lost its iconName with the icon present:\n%s", src)
		}
		if _, err := os.Stat(filepath.Join(proj, "assets", "icon.png")); err != nil {
			t.Errorf("assets/icon.png was not copied: %v", err)
		}
	})
}
