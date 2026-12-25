package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// B-M1 (review loop 2026-12-03, cycle 1): doProjectDepsNeedSync
// never checked the injected Xtend runtime libs, so after
// `sync --del-remote` an Xtend project skipped its re-sync
// (last_sync.json still matched) and failed in javac with a
// misleading missing-package error. The box check now covers the
// same roots deleteRemoteDeps deletes, Xtend libs included.
func TestCycle1B_DoProjectDepsNeedSyncChecksXtendLibs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), realRepoLib(t, dir))
	if dc.lib.ExtensionDepsBox == nil {
		t.Fatal("test setup: ExtensionDepsBox should be open when aixfy.yml exists")
	}
	cfg := &config.Config{Xtend: true}
	meta := SyncMetadata{XtendEnabled: true}
	if err := os.MkdirAll(filepath.Join(dir, ".AIXFY"), 0755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".AIXFY", "last_sync.json"), data, 0644); err != nil {
		t.Fatal(err)
	}
	// The metadata matches, but the Xtend runtime libs are not in
	// the box (the state `sync --del-remote` leaves behind).
	if !dc.doProjectDepsNeedSync(cfg, nil) {
		t.Fatal("Xtend runtime libs missing from the cache box, but doProjectDepsNeedSync says no sync is needed")
	}
	// Positive control: once the Xtend libs ARE in the box, no sync
	// is needed.
	for _, coord := range services.XtendRuntimeLibCoords() {
		if err := dc.lib.ExtensionDepsBox.Put(coord, resolver.Artifact{Coordinate: coord}); err != nil {
			t.Fatal(err)
		}
	}
	if dc.doProjectDepsNeedSync(cfg, nil) {
		t.Fatal("Xtend runtime libs are in the box and the metadata matches, but doProjectDepsNeedSync still wants a sync")
	}
	// The no-box branch must notice an Xtend-only project the same
	// way: no remote dep in any config list, xtend on.
	dir2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir2, ".AIXFY"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, ".AIXFY", "last_sync.json"), data, 0644); err != nil {
		t.Fatal(err)
	}
	fs2, err := services.NewFileService(dir2, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc2 := NewDepsCommand(fs2, services.NewLogger(), realRepoLib(t, dir2))
	if dc2.lib.ExtensionDepsBox != nil {
		t.Fatal("test setup: ExtensionDepsBox should be nil with no aixfy.yml")
	}
	if !dc2.doProjectDepsNeedSync(cfg, nil) {
		t.Fatal("no-box branch: Xtend project with no other remote deps, but doProjectDepsNeedSync says no sync is needed")
	}
}

// B-L2: the menu summary's Language row must name Xtend, and both
// languages when both are on — an Xtend-only project used to read
// "Java".
func TestCycle1B_MenuLanguageLabel(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{"java", &config.Config{}, "Java"},
		{"kotlin", &config.Config{Kotlin: config.KotlinConfig{Enabled: true, CompilerVersion: "2.4.21"}}, "Kotlin (2.4.21)"},
		{"xtend", &config.Config{Xtend: true}, "Xtend"},
		{"kotlin+xtend", &config.Config{Kotlin: config.KotlinConfig{Enabled: true, CompilerVersion: "2.4.21"}, Xtend: true}, "Kotlin (2.4.21) + Xtend"},
		// B2-L9: Kotlin enabled with no version pin is still Kotlin
		// (the build compiles it with the default version) — it
		// used to read "Java" here.
		{"kotlin enabled but no version", &config.Config{Kotlin: config.KotlinConfig{Enabled: true}}, "Kotlin"},
	}
	for _, tc := range cases {
		if got := menuLanguageLabel(tc.cfg); got != tc.want {
			t.Errorf("%s: menuLanguageLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// B-L3: the menu summary's Obfuscation row must count R8 — a
// project with `R8: true` used to read "Disabled".
func TestCycle1B_MenuObfuscationLabel(t *testing.T) {
	yes := true
	cases := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{"disabled", &config.Config{}, "Disabled"},
		{"r8", &config.Config{R8: true}, "Enabled (R8)"},
		{"proguard", &config.Config{Proguard: &yes}, "Enabled (ProGuard)"},
		{"both", &config.Config{R8: true, Proguard: &yes}, "Enabled (R8 + ProGuard)"},
	}
	for _, tc := range cases {
		if got := menuObfuscationLabel(tc.cfg); got != tc.want {
			t.Errorf("%s: menuObfuscationLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// B-L5: `sync --dev-deps --force` syncs the project deps too, so it
// must also validate them — a bad `override:` used to sail through
// the dev-only run and surface only at build time, while
// last_sync.json was saved as a full sync.
func TestCycle1B_SyncDevDepsForceValidatesOverrides(t *testing.T) {
	dir := t.TempDir()
	// A file override naming no declared library: the replacement
	// file exists (so resolution succeeds offline), but no
	// dependencies:/shared_deps:/provided_dependencies:/compile_time:
	// entry is called replacement.jar, so ValidateOverrides fails.
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depsDir, "replacement.jar"), []byte("PK\x03\x04"), 0644); err != nil {
		t.Fatal(err)
	}
	yml := "author: Test\nversion: '1.0'\nresolver: maven\noverride:\n  - 'replacement.jar'\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), realRepoLib(t, dir))
	if code := dc.RunSyncWithOptions(true, false, true, false, false, SyncOptions{}); code == 0 {
		t.Fatal("sync --dev-deps --force succeeded with a bad override: the force run must validate project deps, not skip the check")
	}
}

// B-L5: the same --dev-deps --force run must also refresh the IDE
// files it used to skip — a project with no IDE files yet gets
// them, the way a plain `aixfy sync` writes them.
func TestCycle1B_SyncDevDepsForceRefreshesIDEFiles(t *testing.T) {
	dir := t.TempDir()
	yml := "author: Test\nversion: '1.0'\nresolver: maven\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), realRepoLib(t, dir))
	if code := dc.RunSyncWithOptions(true, false, true, false, false, SyncOptions{}); code != 0 {
		t.Fatalf("sync --dev-deps --force on a clean project failed with code %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, ".classpath")); err != nil {
		t.Fatalf("sync --dev-deps --force did not refresh the IDE files (.classpath missing: %v)", err)
	}
}

// B-L6: a newline/CR in a repository URL must not reach the
// generated Gradle script raw — Groovy double-quoted strings
// cannot span lines. The value is escaped here (and rejected at
// config load); the script must stay one line per entry.
func TestCycle1B_GroovyDoubleQuotedControlChars(t *testing.T) {
	block := gradleRepositoriesBlock([]string{"https://example.com/ma\nven2", "https://example.com/a\rb", "https://example.com/x\ty"}, nil, "")
	for i, line := range strings.Split(strings.TrimRight(block, "\n"), "\n") {
		if strings.Contains(line, "example.com/ma") && !strings.Contains(line, `ma\nven2`) {
			t.Fatalf("newline in repo URL was not escaped, line %d: %q", i, line)
		}
		if strings.Contains(line, "example.com/a") && !strings.Contains(line, `a\rb`) {
			t.Fatalf("CR in repo URL was not escaped, line %d: %q", i, line)
		}
		if strings.Contains(line, "example.com/x") && !strings.Contains(line, `x\ty`) {
			t.Fatalf("tab in repo URL was not escaped, line %d: %q", i, line)
		}
	}
	// 3 custom lines + the default repositories (the mirror and
	// Central each carry a multi-line content-exclusion block
	// since the Google-Maven-only groups fix), and no raw newline
	// leaked out of any entry: each escaped \n is two characters,
	// not a line break.
	if n := strings.Count(block, "\n"); n != 24 {
		t.Fatalf("repositories block has %d raw newlines, want 7 (one per line):\n%s", n, block)
	}
}

// B-L6: gradleExcludeRules must escape "$" the way
// groovyDoubleQuoted does — Go %q does not, and Groovy would
// interpolate it as a GString expression.
func TestCycle1B_GradleExcludeRulesDollarEscaped(t *testing.T) {
	rules, err := gradleExcludeRules([]string{"com.example:lib-$ver", "com.$group"})
	if err != nil {
		t.Fatalf("gradleExcludeRules = error %v", err)
	}
	// Every "$" must be escaped: the escaped form `\$ver` still
	// contains "$ver" as a substring, so check the char before
	// each "$" instead of the bare substring.
	for i := 0; i < len(rules); i++ {
		if rules[i] == '$' && (i == 0 || rules[i-1] != '\\') {
			t.Fatalf("unescaped $ at offset %d in exclude rules:\n%s", i, rules)
		}
	}
	if !strings.Contains(rules, `exclude group: "com.example", module: "lib-\$ver"`) {
		t.Fatalf("group+module exclusion with $ must render escaped, got:\n%s", rules)
	}
	if !strings.Contains(rules, `exclude group: "com.\$group"`) {
		t.Fatalf("group-only exclusion with $ must render escaped, got:\n%s", rules)
	}
}

// B-L8: the exhausted-lock error says what actually happened to
// the stale lock and always names the remedy — the lock file to
// delete by hand.
func TestCycle1B_LockAcquireExhaustedError(t *testing.T) {
	path := "/proj/.AIXFY/build.lock"
	cases := []struct {
		name       string
		removed    bool
		removeErr  error
		wantSubstr []string
		notSubstr  string
	}{
		{"removal failed", false, fmt.Errorf("permission denied"),
			[]string{"could not remove the stale lock file", "permission denied", "delete " + path + " by hand"}, ""},
		{"removed but still held", true, nil,
			[]string{"still held after removing a stale lock", "delete " + path + " by hand"}, "could not remove"},
		{"never removed", false, nil,
			[]string{"still held after 3 attempts", "kept changing", "delete " + path + " by hand"}, "after removing a stale lock"},
	}
	for _, tc := range cases {
		err := lockAcquireExhaustedError("build lock", "aixfy build", path, 3, tc.removed, tc.removeErr)
		for _, want := range tc.wantSubstr {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q should contain %q", tc.name, err.Error(), want)
			}
		}
		if tc.notSubstr != "" && strings.Contains(err.Error(), tc.notSubstr) {
			t.Errorf("%s: error %q must not claim %q", tc.name, err.Error(), tc.notSubstr)
		}
	}
}

// B-L8: when the stale lock cannot be removed at all, acquiring
// reports the removal failure instead of claiming a removal
// happened. A non-empty directory as the lock file makes Remove
// fail deterministically (an empty one would succeed).
func TestCycle1B_BuildLockUnremovableStaleLock(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	lockDir := filepath.Join(dir, buildLockFileName)
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		t.Fatalf("mkdir lock dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "keep"), []byte("x"), 0644); err != nil {
		t.Fatalf("write lock dir contents: %v", err)
	}
	_, err := acquireBuildLock(fs)
	if err == nil {
		t.Fatal("acquired over an unremovable stale lock")
	}
	if !strings.Contains(err.Error(), "could not remove the stale lock file") {
		t.Fatalf("error %q should report the failed removal", err.Error())
	}
	if !strings.Contains(err.Error(), lockDir) {
		t.Fatalf("error %q should name the lock file to delete by hand", err.Error())
	}
}

// B-L8, upgrade side: the same unremovable-lock shape reports the
// removal failure for the upgrade lock too.
func TestCycle1B_UpgradeLockUnremovableStaleLock(t *testing.T) {
	dir := t.TempDir()
	lockDir := filepath.Join(dir, upgradeLockFileName)
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		t.Fatalf("mkdir lock dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "keep"), []byte("x"), 0644); err != nil {
		t.Fatalf("write lock dir contents: %v", err)
	}
	_, err := acquirePidLock(lockDir, "upgrade")
	if err == nil {
		t.Fatal("acquired over an unremovable stale upgrade lock")
	}
	if !strings.Contains(err.Error(), "could not remove the stale lock file") {
		t.Fatalf("error %q should report the failed removal", err.Error())
	}
	if !strings.Contains(err.Error(), lockDir) {
		t.Fatalf("error %q should name the lock file to delete by hand", err.Error())
	}
}
