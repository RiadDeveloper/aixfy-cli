package commands

import (
	"archive/zip"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"

	pkgblocks "aixfy/pkg/blocks"
)

// P2 T2 (commands/UX): `aixfy jetify` said "aixfy.yml is absent"
// for every config-load failure, including a malformed file —
// the user went looking for a missing file that was there all
// along. A parse error now says so.
func TestP2C_JetifyConfigErrorDistinguishesParseError(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	j := NewJetifyCommand(fs, services.NewLogger(), nil)
	_, errOut := captureStdoutStderr(t, func() {
		if code := j.Run(false, false); code != 1 {
			t.Errorf("jetify with no aixfy.yml: exit %d, want 1", code)
		}
	})
	if !strings.Contains(errOut, "absent") {
		t.Fatalf("jetify with no aixfy.yml: %q, want it to say absent", errOut)
	}
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: [unclosed\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out, errOut2 := captureStdoutStderr(t, func() {
		if code := j.Run(false, false); code != 1 {
			t.Errorf("jetify with a broken aixfy.yml: exit %d, want 1", code)
		}
	})
	if strings.Contains(out+errOut2, "absent") || !strings.Contains(errOut2, "Invalid aixfy.yml") {
		t.Fatalf("jetify with a broken aixfy.yml: stdout %q stderr %q, want 'Invalid aixfy.yml', not 'absent'", out, errOut2)
	}
}

// P2 T2 (commands/UX): jetifyOne returned the raw `cmd.Wait`
// error ("exit status 1") with no context — the log never said
// which file the Jetifier failed on.
func TestP2C_JetifyOneWrapsWaitError(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "demo.jar")
	if err := os.WriteFile(f, []byte("PK\x03\x04"), 0644); err != nil {
		t.Fatal(err)
	}
	j := &JetifyCommand{lgr: services.NewLogger()}
	err := j.jetifyOne("jetifier.jar", "/bin/false", f)
	if err == nil {
		t.Fatal("jetifyOne with a failing java: want an error, got none")
	}
	if !strings.Contains(err.Error(), "Jetifier") || !strings.Contains(err.Error(), "demo.jar") {
		t.Fatalf("jetifyOne error = %q, want it to name Jetifier and the file", err.Error())
	}
}

// P2 T2 (commands/UX): jetifying a read-only cached jar left it
// permanently writable — jetifyOne chmodded the original to 0644
// for the rename and never restored the mode (the replacement
// file itself came from CreateTemp at 0600). The original mode
// is now restored after the rename.
func TestP2C_JetifyOneRestoresOriginalMode(t *testing.T) {
	javaExe := testJavaExe(t)
	jetifierJar := filepath.Join(ideRepoRoot(t), "tools", "jetifier.jar")
	if _, err := os.Stat(jetifierJar); err != nil {
		t.Skip("no jetifier.jar in the repo tools/")
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "demo.jar")
	writeTestJar(t, f)
	if err := os.Chmod(f, 0444); err != nil {
		t.Fatal(err)
	}
	j := &JetifyCommand{lgr: services.NewLogger()}
	if err := j.jetifyOne(jetifierJar, javaExe, f); err != nil {
		t.Fatalf("jetifyOne: %v", err)
	}
	info, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0444 {
		t.Fatalf("jetified jar mode = %o, want 0444 (the original read-only mode)", info.Mode().Perm())
	}
}

// P2 T2 (commands/UX): restoreJetified chmodded every restored
// file to 0644 and left it there — a read-only shared-cache jar
// came back writable after a failed run. The recorded original
// mode is now restored after the copy.
func TestP2C_RestoreJetifiedRestoresMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "demo.jar")
	backup := filepath.Join(dir, "demo.jar.bak")
	if err := os.WriteFile(target, []byte("jetified"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	j := &JetifyCommand{lgr: services.NewLogger()}
	j.restoreJetified([]jetifiedEntry{{Path: target, BackedUp: true, BackupPath: backup, Mode: 0444}})
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "original" {
		t.Fatalf("restored content = %q, want \"original\"", string(data))
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0444 {
		t.Fatalf("restored jar mode = %o, want 0444 (the original read-only mode)", info.Mode().Perm())
	}
}

func testJavaExe(t *testing.T) string {
	t.Helper()
	if jh := os.Getenv("JAVA_HOME"); jh != "" {
		if exe := filepath.Join(jh, "bin", "java"); fileExists(exe) {
			return exe
		}
	}
	if exe, err := exec.LookPath("java"); err == nil {
		return exe
	}
	t.Skip("no java available (JAVA_HOME or PATH)")
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// writeTestJar writes a minimal valid jar (just a manifest) for
// Jetifier tests — Jetifier passes it through unchanged.
func writeTestJar(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	mf, err := w.Create("META-INF/MANIFEST.MF")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mf.Write([]byte("Manifest-Version: 1.0\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// P2 T2 (commands/UX): watch mode did one catch-up rebuild when
// files changed during a build — but edits made during THAT second
// rebuild were swallowed (they became the new baseline without
// ever building). The catch-up now loops until a rebuild leaves
// the sources unchanged.
func TestP2C_WatchCatchUpLoopsUntilStable(t *testing.T) {
	state := func(n int64) map[string]fileState {
		return map[string]fileState{"src/Foo.java": {size: n}}
	}
	// Snapshots in order: after rebuild 1 (edit A landed), after
	// rebuild 2 (edit B landed during it), after rebuild 3 (stable).
	snaps := []map[string]fileState{state(2), state(3), state(3)}
	calls := 0
	snapshot := func() map[string]fileState {
		s := snaps[calls]
		calls++
		return s
	}
	rebuilds := 0
	rebuild := func() int {
		rebuilds++
		return 0
	}
	lgr := services.NewLogger()
	got := rebuildUntilStable(state(1), rebuild, snapshot, lgr)
	if rebuilds != 2 {
		t.Fatalf("rebuilds = %d, want 2 (one per batch of edits during a build)", rebuilds)
	}
	if calls != 3 {
		t.Fatalf("snapshots taken = %d, want 3", calls)
	}
	if !snapshotsEqual(got, state(3)) {
		t.Fatalf("final snapshot = %v, want the stable state", got)
	}
	// Stable immediately: no extra rebuild.
	rebuilds2 := 0
	rebuildUntilStable(state(1), func() int { rebuilds2++; return 0 }, func() map[string]fileState { return state(1) }, lgr)
	if rebuilds2 != 0 {
		t.Fatal("stable sources triggered a needless rebuild")
	}
}

// P2 T2 (commands/UX): `aixfy copy --component` only matched
// the short component name — the fully-qualified type from
// components.json (what the Designer shows) was rejected. Both
// now match.
func TestP2C_CopyComponentAcceptsFullyQualifiedType(t *testing.T) {
	c := &CopyCommand{lgr: services.NewLogger()}
	comps := []pkgblocks.ComponentMetadata{
		{Name: "PropTest", Type: "com.example.props.proptest.PropTest"},
		{Name: "Helper", Type: "com.example.props.proptest.Helper"},
	}
	if _, ok := c.pickComponent(comps, "com.example.props.proptest.PropTest"); !ok {
		t.Fatal("pickComponent(fully-qualified type) failed")
	}
	if _, ok := c.pickComponent(comps, "proptest"); !ok {
		t.Fatal("pickComponent(short name, case-insensitive) failed")
	}
	if _, ok := c.pickComponent(comps, "com.example.Nope"); ok {
		t.Fatal("pickComponent(unknown type) succeeded")
	}
}

// P2 T2 (commands/UX): copyToClipboard reported "no clipboard
// tool found" even when a tool existed but failed to run —
// hiding the real error. It now distinguishes the two.
func TestP2C_CopyToClipboardReportsToolFailure(t *testing.T) {
	dir := t.TempDir()
	// A fake clipboard tool that exists but fails: xclip on Linux,
	// pbcopy on macOS (the only darwin candidate), powershell on
	// Windows (the first candidate there — a shell script cannot
	// be executed on Windows, so the fake is the shared test
	// binary). On Windows cmd.exe is off PATH too, so the clip
	// fallback is unavailable and the powershell failure is the
	// error reported.
	toolName := "xclip"
	switch runtime.GOOS {
	case "windows":
		toolName = "powershell"
	case "darwin":
		toolName = "pbcopy"
	}
	writeFakeExe(t, dir, toolName, fakeExeBehavior{ExitCode: 1})
	t.Setenv("PATH", dir)
	err := copyToClipboard("hello")
	if err == nil {
		t.Fatalf("copyToClipboard with a failing %s: want an error, got none", toolName)
	}
	if strings.Contains(err.Error(), "no clipboard tool found") {
		t.Fatalf("copyToClipboard with a failing %s: %q — the tool exists, it failed", toolName, err.Error())
	}
	if !strings.Contains(err.Error(), toolName) {
		t.Fatalf("copyToClipboard error %q does not name the failing tool", err.Error())
	}
	// Positive control: with no tool at all, the message still
	// says so.
	empty := t.TempDir()
	t.Setenv("PATH", empty)
	if err := copyToClipboard("hello"); err == nil || !strings.Contains(err.Error(), "no clipboard tool found") {
		t.Fatalf("copyToClipboard with no tool: %v, want 'no clipboard tool found'", err)
	}
}

// TestP2C_CopyToClipboardTimesOut (B-P2-24): a hung clipboard tool
// (xclip on a dead X server) used to hang the CLI forever — each
// attempt is now bounded by clipboardTimeout.
func TestP2C_CopyToClipboardTimesOut(t *testing.T) {
	dir := t.TempDir()
	// A fake clipboard tool that never finishes (absolute sleep:
	// the test replaces PATH with just this dir). xclip on Linux,
	// pbcopy on macOS (the only darwin candidate), powershell on
	// Windows — the first candidate there.
	toolName := "xclip"
	switch runtime.GOOS {
	case "windows":
		toolName = "powershell"
	case "darwin":
		toolName = "pbcopy"
	}
	writeFakeExe(t, dir, toolName, fakeExeBehavior{Sleep: 60 * time.Second})
	t.Setenv("PATH", dir)
	old := clipboardTimeout
	clipboardTimeout = 100 * time.Millisecond
	defer func() { clipboardTimeout = old }()
	start := time.Now()
	err := copyToClipboard("hello")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("copyToClipboard with a hung %s: want an error, got none", toolName)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("copyToClipboard with a hung %s: %q, want a timeout error", toolName, err.Error())
	}
	if elapsed > 10*time.Second {
		t.Fatalf("copyToClipboard with a hung %s took %v, want it bounded", toolName, elapsed)
	}
}

// P2 T2 (commands/UX, OS P2-6): on Windows `clip` reads the
// OEM/ANSI codepage, so non-ASCII block XML could come out
// mangled. PowerShell Set-Clipboard (UTF-8 from stdin) is now
// tried first, with clip as the fallback.
func TestP2C_WindowsClipboardPrefersPowerShell(t *testing.T) {
	cands := clipboardCandidates("windows")
	if len(cands) < 2 {
		t.Fatalf("windows clipboard candidates = %v, want powershell first, clip second", cands)
	}
	if cands[0].name != "powershell" || !strings.Contains(strings.Join(cands[0].args, " "), "Set-Clipboard") {
		t.Fatalf("first windows clipboard candidate = %+v, want powershell Set-Clipboard", cands[0])
	}
	if cands[1].name != "clip" {
		t.Fatalf("second windows clipboard candidate = %+v, want clip as fallback", cands[1])
	}
}

// P2 T2 (commands/UX): `aixfy clean` ignored a .AIXFY it could
// not read and reported success — nothing was cleaned, but the
// user was told it was. The read failure now fails the command.
func TestP2C_CleanUnreadableDotAIXFYFails(t *testing.T) {
	dir := t.TempDir()
	// .AIXFY as a regular file: Stat succeeds, ReadDir fails.
	if err := os.WriteFile(filepath.Join(dir, ".AIXFY"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := NewCleanCommand(fs, services.NewLogger()).cleanDotAIXFY(); err == nil {
		t.Fatal("cleanDotAIXFY with .AIXFY as a file: want an error, got none (clean would have reported success)")
	}
	// Positive control: a real .AIXFY dir is cleaned, except the
	// build lock file, which the caller holds.
	dir2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir2, ".AIXFY"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, ".AIXFY", "stale.txt"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, ".AIXFY", buildLockFileName), []byte("1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs2, err := services.NewFileService(dir2, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := NewCleanCommand(fs2, services.NewLogger()).cleanDotAIXFY(); err != nil {
		t.Fatalf("cleanDotAIXFY on a good dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, ".AIXFY", "stale.txt")); !os.IsNotExist(err) {
		t.Fatal("stale.txt was not removed")
	}
	if _, err := os.Stat(filepath.Join(dir2, ".AIXFY", buildLockFileName)); err != nil {
		t.Fatal("the build lock file must survive the clean")
	}
	// Missing .AIXFY is fine (nothing to clean).
	dir3 := t.TempDir()
	fs3, err := services.NewFileService(dir3, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := NewCleanCommand(fs3, services.NewLogger()).cleanDotAIXFY(); err != nil {
		t.Fatalf("cleanDotAIXFY with no .AIXFY: %v", err)
	}
}

// P2 T2 (commands/UX): ktClassRe only accepted `open`/`abstract`
// before `class`, so a Kotlin test class declared `public`,
// `internal`, `data`, `sealed`, `final`, `annotation`, `enum` or
// with several modifiers was never discovered by `aixfy test
// --init` — its methods were silently skipped.
func TestP2C_KtClassReMatchesModifiers(t *testing.T) {
	cases := map[string]string{
		"class Foo":                 "Foo",
		"open class Foo":            "Foo",
		"abstract class Foo":        "Foo",
		"public class Foo":          "Foo",
		"internal class Foo":        "Foo",
		"private class Foo":         "Foo",
		"final class Foo":           "Foo",
		"data class Foo":            "Foo",
		"sealed class Foo":          "Foo",
		"annotation class Foo":      "Foo",
		"enum class Foo":            "Foo",
		"public final class Foo":    "Foo",
		"internal data class Foo":   "Foo",
		"public open class Foo":     "Foo",
		"internal sealed class Foo": "Foo",
	}
	for src, want := range cases {
		m := ktClassRe.FindStringSubmatch(src)
		if m == nil || m[1] != want {
			t.Errorf("ktClassRe(%q) = %v, want class %q", src, m, want)
		}
	}
	// Still no false positives on non-class declarations.
	for _, src := range []string{"fun Foo()", "interface Foo", "object Foo", "class foo", "myclass Foo"} {
		if m := ktClassRe.FindStringSubmatch(src); m != nil {
			t.Errorf("ktClassRe(%q) matched %v, want no match", src, m)
		}
	}
}

// P2 T2 (commands/UX): when a Java project had Kotlin tests, the
// Kotlin runtime fetch failure was swallowed silently — the tests
// then failed later with a confusing missing-symbol error and no
// hint why. It now warns loudly up front.
func TestP2C_KotlinTestRuntimeWarnsOnFetchFailure(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	tc := NewTestCommand(fs, services.NewLogger(), realRepoLib(t, dir))
	out := captureStdout(t, func() {
		if jars := tc.kotlinTestRuntimeJars("0.0.0-nope"); len(jars) != 0 {
			t.Errorf("kotlinTestRuntimeJars(bogus version) = %v, want none", jars)
		}
	})
	if !strings.Contains(out, "Could not fetch the Kotlin runtime") {
		t.Fatalf("no warning logged for the failed Kotlin runtime fetch, got: %q", out)
	}
}

// P2 T2 (commands/UX): doProjectDepsNeedSync checked the cache
// box for dependencies:, provided_dependencies: and compile_time:
// but never for shared_deps: — a shared dep missing from the box
// (pruned cache, deleted .AIXFY) was never noticed, so the next
// build went ahead without it instead of re-syncing.
func TestP2C_DoProjectDepsNeedSyncChecksSharedDeps(t *testing.T) {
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
	cfg := &config.Config{SharedDeps: []string{"com.example:demo:1.0"}}
	meta := SyncMetadata{SharedDeps: []string{"com.example:demo:1.0"}}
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
	// The metadata matches, but the shared dep is not in the box.
	if !dc.doProjectDepsNeedSync(cfg, nil) {
		t.Fatal("shared dep missing from the cache box, but doProjectDepsNeedSync says no sync is needed")
	}
	// Positive control: once the shared dep IS in the box, no sync
	// is needed.
	if err := dc.lib.ExtensionDepsBox.Put("com.example:demo:1.0", resolver.Artifact{Coordinate: "com.example:demo:1.0"}); err != nil {
		t.Fatal(err)
	}
	if dc.doProjectDepsNeedSync(cfg, nil) {
		t.Fatal("shared dep is in the box and the metadata matches, but doProjectDepsNeedSync still wants a sync")
	}
	// The no-box branch (no aixfy.yml, so no ExtensionDepsBox) must
	// notice a remote shared dep the same way.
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
		t.Fatal("no-box branch: remote shared dep, but doProjectDepsNeedSync says no sync is needed")
	}
}

// P2 T2 (commands/UX): the last_sync.json write at the end of sync
// ignored its errors — a failed write silently left stale metadata
// behind, so the next run re-synced (or worse, trusted it). The
// write is now a helper that reports its error, and sync warns.
func TestP2C_SaveSyncMetadataReportsErrors(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), realRepoLib(t, dir))
	meta := SyncMetadata{SharedDeps: []string{"com.example:demo:1.0"}}
	if err := dc.saveSyncMetadata(meta); err != nil {
		t.Fatalf("saveSyncMetadata on a good dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".AIXFY", "last_sync.json")); err != nil {
		t.Fatalf("last_sync.json was not written: %v", err)
	}
	// .AIXFY as a regular file: the write must fail loudly, not
	// silently pretend the metadata was recorded.
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, ".AIXFY"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	fs2, err := services.NewFileService(dir2, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc2 := NewDepsCommand(fs2, services.NewLogger(), realRepoLib(t, dir2))
	if err := dc2.saveSyncMetadata(meta); err == nil {
		t.Fatal("saveSyncMetadata with .AIXFY as a file: want an error, got none")
	}
}

// P2 T2 (commands/UX): the Gradle dependencies.txt parser split
// each line on every ">" — a file path containing ">" (legal on
// Linux/macOS) was truncated at the first one, so the artifact
// pointed at a nonexistent file. Only the first ">" separates the
// coordinate from the path.
func TestP2C_ParseGradleDepLine(t *testing.T) {
	coord, path, ext, classifier, ok := parseGradleDepLine("com.example:demo:2.0:jar>/tmp/x/demo-2.0.jar")
	if !ok || coord != "com.example:demo:2.0" || path != "/tmp/x/demo-2.0.jar" || ext != "jar" || classifier != "" {
		t.Fatalf("normal line: got (%q, %q, %q, %q, %v)", coord, path, ext, classifier, ok)
	}
	coord, path, ext, classifier, ok = parseGradleDepLine("com.example:demo:2.0:jar>/tmp/we>ird/demo-2.0.jar")
	if !ok || path != "/tmp/we>ird/demo-2.0.jar" {
		t.Fatalf("path with '>': got path %q, want the full /tmp/we>ird/demo-2.0.jar", path)
	}
	// F6: the classifier column survives the parse, so two classified
	// variants of one artifact no longer collapse to one box entry.
	coord, path, ext, classifier, ok = parseGradleDepLine("com.example:demo:1.0:aar:tests>/tmp/x/demo-1.0-tests.aar")
	if !ok || coord != "com.example:demo:1.0" || ext != "aar" || classifier != "tests" {
		t.Fatalf("classified line: got (%q, %q, %q, %q, %v)", coord, path, ext, classifier, ok)
	}
	if _, _, _, _, ok := parseGradleDepLine("com.example:demo:2.0:jar"); ok {
		t.Fatal("line without '>': want not-ok")
	}
	if _, _, _, _, ok := parseGradleDepLine("com.example:demo>/tmp/x.jar"); ok {
		t.Fatal("short coordinate: want not-ok")
	}
	if _, _, _, _, ok := parseGradleDepLine(""); ok {
		t.Fatal("empty line: want not-ok")
	}
}

// P2 T2 (commands/UX): `aixfy doctor` warned about Git LFS even
// when the Gradle launcher jar was already present and valid —
// the warning only matters when the jar is missing or an LFS
// pointer. The check now takes whether the launcher needs LFS;
// with a good jar present it reports ok ("not needed").
func TestP2C_DoctorGitLFSQuietWhenLauncherPresent(t *testing.T) {
	dir := t.TempDir()
	d := testDoctorCommand(t, dir)
	d.lib = realRepoLib(t, dir)
	if d.gradleLauncherNeedsLFS() {
		t.Fatal("test setup: the real repo lib should have a valid Gradle launcher jar")
	}
	check := d.checkGitLFS(d.gradleLauncherNeedsLFS())
	if check.status != "ok" {
		t.Fatalf("Git LFS check = %q %q with a valid launcher jar present, want ok", check.status, check.detail)
	}
}

// ...and it still warns when the launcher really does need LFS
// (missing jar) and no git-lfs is installed.
func TestP2C_DoctorGitLFSWarnsWhenLauncherMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	d := testDoctorCommand(t, dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	d.lib = lib
	if !d.gradleLauncherNeedsLFS() {
		t.Fatal("test setup: with no tool tree anywhere the launcher jar should be missing")
	}
	check := d.checkGitLFS(d.gradleLauncherNeedsLFS())
	if gitLFSAvailable() {
		if check.status != "ok" {
			t.Fatalf("Git LFS check = %q with git-lfs installed, want ok", check.status)
		}
		return
	}
	if check.status != "warn" {
		t.Fatalf("Git LFS check = %q %q with a missing launcher jar and no git-lfs, want warn", check.status, check.detail)
	}
}

func gitLFSAvailable() bool {
	if _, err := exec.LookPath("git-lfs"); err == nil {
		return true
	}
	return exec.Command("git", "lfs", "version").Run() == nil
}

// P2 T2 (commands/UX): doctor never showed the effective
// compile_sdk level — only "Android runtime jar". It now reports
// the level and the jar it resolves to.
func TestP2C_DoctorShowsCompileSDK(t *testing.T) {
	dir := t.TempDir()
	d := testDoctorCommand(t, dir)
	d.lib = realRepoLib(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	check := d.checkCompileSDK()
	if check.status != "ok" {
		t.Fatalf("compile_sdk check = %q %q, want ok", check.status, check.detail)
	}
	if !strings.Contains(check.detail, "36") || !strings.Contains(check.detail, "android.jar") {
		t.Fatalf("compile_sdk detail = %q, want the bundled level (36) and the jar", check.detail)
	}
	// An explicit bundled level is reported as-is.
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\ncompile_sdk: 36\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if check := d.checkCompileSDK(); check.status != "ok" || !strings.Contains(check.detail, "36") {
		t.Fatalf("compile_sdk 36 check = %q %q, want ok with 36", check.status, check.detail)
	}
	// Android 35 was removed: an explicit 35 fails (the build
	// would fail too), naming 36 as the fix — never the generic
	// "no bundled jar" warn.
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\ncompile_sdk: 35\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if check := d.checkCompileSDK(); check.status != "fail" || !strings.Contains(check.detail, "35") || !strings.Contains(check.detail, "36") {
		t.Fatalf("compile_sdk 35 check = %q %q, want fail naming 35 and 36", check.status, check.detail)
	}
	// An explicit level with no bundled jar warns (doctor never
	// downloads the jar itself — it only reports).
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\ncompile_sdk: 34\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if check := d.checkCompileSDK(); check.status != "warn" || !strings.Contains(check.detail, "34") {
		t.Fatalf("compile_sdk 34 check = %q %q, want warn naming 34", check.status, check.detail)
	}
}

// P2 T2 (commands/UX): doctor's config fix message said "a
// compile_sdk in 1-36" although 0 is valid (it means "default"),
// and config.Validate's own message said the same. Both now say
// 0 = default.
func TestP2C_DoctorConfigMessageAdmitsZeroCompileSDK(t *testing.T) {
	dir := t.TempDir()
	d := testDoctorCommand(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\ncompile_sdk: 99\n"), 0644); err != nil {
		t.Fatal(err)
	}
	check := d.checkConfig()
	if check.status != "fail" {
		t.Fatalf("checkConfig(compile_sdk 99) = %q, want fail", check.status)
	}
	if strings.Contains(check.fix, "a compile_sdk in 1-36") || !strings.Contains(check.fix, "0 (default)") {
		t.Fatalf("checkConfig fix = %q, want it to say compile_sdk 0 (default) is valid", check.fix)
	}
	cfg := &config.Config{MinSDK: 7, CompileSDK: 99}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "0") {
		t.Fatalf("Validate(compile_sdk 99) = %v, want an error mentioning 0 = default", err)
	}
}

// P2 T2 (commands/UX): an empty .idea directory was silently
// reported ok — checkEditorFiles returned early on files == 0
// without noticing .idea existed at all. It now warns.
func TestP2C_DoctorEmptyIdeaWarns(t *testing.T) {
	dir := t.TempDir()
	d := testDoctorCommand(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, ".idea"), 0755); err != nil {
		t.Fatal(err)
	}
	check := d.checkEditorFiles()
	if check.status != "warn" {
		t.Fatalf("checkEditorFiles(empty .idea) = %q %q, want warn", check.status, check.detail)
	}
	if !strings.Contains(check.detail, ".idea") {
		t.Fatalf("checkEditorFiles(empty .idea) detail = %q, want it to name .idea", check.detail)
	}
}

// P2 T2 (commands/UX): the Eclipse .classpath and the VS Code
// java.project.outputPath pointed at ".AIXFY/bin", but the build
// compiles classes to .AIXFY/build/classes (BuildClassesDir,
// the javac/kotlinc -d target). Editor-compiled classes went to a
// directory the build never reads, so the editor's output was dead.
func TestP2C_EditorOutputPathIsBuildClassesDir(t *testing.T) {
	if out := dotClasspath(nil, nil); !strings.Contains(out, `<classpathentry kind="output" path=".AIXFY/build/classes"/>`) {
		t.Fatalf("dotClasspath output path is not .AIXFY/build/classes:\n%s", out)
	}
	if out := dotClasspath(nil, nil); strings.Contains(out, ".AIXFY/bin") {
		t.Fatalf("dotClasspath still references dead .AIXFY/bin:\n%s", out)
	}
	projectDir := t.TempDir()
	if err := updateVSCodeSettings(projectDir, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, filepath.Join(projectDir, ".vscode", "settings.json"))
	if got := settings["java.project.outputPath"]; got != ".AIXFY/build/classes" {
		t.Fatalf("java.project.outputPath = %v, want .AIXFY/build/classes", got)
	}
}

// P2 T2 (commands/UX): updateVSCodeSettings overwrote the user's
// own java.completion.filteredTypes and editor.tabCompletion on
// every `aixfy ide`/sync, even though the function promises to
// preserve user keys. A user who filtered their own packages (or
// turned tab completion off on purpose) lost the setting silently.
// The aixfy defaults are now applied only when the key is absent;
// an existing filteredTypes list keeps the user's entries with
// "java.awt.*" merged in.
func TestP2C_UpdateVSCodeSettingsKeepsUserValues(t *testing.T) {
	projectDir := t.TempDir()
	settingsPath := filepath.Join(projectDir, ".vscode", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		t.Fatal(err)
	}
	userSettings := "{\n" +
		"  \"java.completion.filteredTypes\": [\"com.example.*\"],\n" +
		"  \"editor.tabCompletion\": \"off\"\n" +
		"}\n"
	if err := os.WriteFile(settingsPath, []byte(userSettings), 0644); err != nil {
		t.Fatal(err)
	}
	if err := updateVSCodeSettings(projectDir, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, settingsPath)
	filtered, ok := settings["java.completion.filteredTypes"].([]any)
	if !ok {
		t.Fatalf("filteredTypes lost its list form: %v", settings["java.completion.filteredTypes"])
	}
	var got []string
	for _, v := range filtered {
		s, _ := v.(string)
		got = append(got, s)
	}
	if len(got) != 2 || got[0] != "com.example.*" || got[1] != "java.awt.*" {
		t.Fatalf("filteredTypes = %v, want [com.example.* java.awt.*] (user entry kept, aixfy default merged in)", got)
	}
	if tab := settings["editor.tabCompletion"]; tab != "off" {
		t.Fatalf("editor.tabCompletion = %v, want \"off\" (the user's own setting)", tab)
	}
}

// The aixfy defaults still apply to a fresh settings.json that has
// neither key.
func TestP2C_UpdateVSCodeSettingsDefaultsForFreshProject(t *testing.T) {
	projectDir := t.TempDir()
	if err := updateVSCodeSettings(projectDir, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, filepath.Join(projectDir, ".vscode", "settings.json"))
	filtered, ok := settings["java.completion.filteredTypes"].([]any)
	if !ok || len(filtered) != 1 || filtered[0] != "java.awt.*" {
		t.Fatalf("filteredTypes = %v, want [java.awt.*]", settings["java.completion.filteredTypes"])
	}
	if tab := settings["editor.tabCompletion"]; tab != "on" {
		t.Fatalf("editor.tabCompletion = %v, want \"on\"", tab)
	}
}

// @SimplePropertySetter and @PropertySetter are in NO bundled jar
// (annotations.jar has SimpleProperty and Property only; a setter is
// just @SimpleProperty/@Property on a void method). Typing one
// inserted an annotation that can never compile. The setter
// snippets now trigger on the real annotation with a " setter"
// suffix, so they still pop up after typing @SimpleProperty.
func TestP2C_SnippetSetterPrefixesAreRealAnnotations(t *testing.T) {
	projectDir := t.TempDir()
	if err := updateVSCodeSnippets(projectDir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(projectDir, ".vscode", "aixfy.code-snippets"))
	if err != nil {
		t.Fatal(err)
	}
	var snippets map[string]vscodeSnippet
	if err := json.Unmarshal(data, &snippets); err != nil {
		t.Fatalf("aixfy.code-snippets is not valid JSON: %v", err)
	}
	for _, bad := range []string{"SimplePropertySetter", "PropertySetter"} {
		if strings.Contains(string(data), bad) {
			t.Fatalf("snippets still mention %q, an annotation that does not exist in MIT", bad)
		}
	}
	want := map[string]string{
		"SimpleProperty setter":          "@SimpleProperty setter",
		"Property setter":                "@Property setter",
		"SimpleProperty setter (Kotlin)": "@SimpleProperty setter",
		"Property setter (Kotlin)":       "@Property setter",
	}
	for name, prefix := range want {
		s, ok := snippets[name]
		if !ok {
			t.Fatalf("snippet %q missing", name)
		}
		if s.Prefix != prefix {
			t.Errorf("snippet %q prefix = %q, want %q", name, s.Prefix, prefix)
		}
	}
	// The setter bodies still use the real annotations.
	for name, ann := range map[string]string{
		"SimpleProperty setter":          "@SimpleProperty(",
		"Property setter":                "@Property(",
		"SimpleProperty setter (Kotlin)": "@SimpleProperty(",
		"Property setter (Kotlin)":       "@Property(",
	} {
		if !strings.Contains(strings.Join(snippets[name].Body, "\n"), ann) {
			t.Errorf("snippet %q body lost its %q annotation", name, ann)
		}
	}
}

// P2 T2 (commands/UX): the @DesignerComponent/@Component snippets
// and the class skeletons defaulted iconName to
// "images/extension.png" — a path that never exists in a scaffolded
// project (`aixfy create` writes assets/icon.png and
// iconName = "icon.png"; the build resolves the name relative to
// assets/). A user accepting the snippet got a build warning about
// a missing icon. The default is now "icon.png".
func TestP2C_SnippetIconDefaultMatchesScaffold(t *testing.T) {
	projectDir := t.TempDir()
	if err := updateVSCodeSnippets(projectDir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(projectDir, ".vscode", "aixfy.code-snippets"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "images/extension.png") {
		t.Fatal("snippets still default iconName to images/extension.png, which never exists in a scaffolded project")
	}
	var snippets map[string]vscodeSnippet
	if err := json.Unmarshal(data, &snippets); err != nil {
		t.Fatalf("aixfy.code-snippets is not valid JSON: %v", err)
	}
	for _, name := range []string{
		"DesignerComponent annotation",
		"Component annotation",
		"Component class skeleton",
		"Component class skeleton (Kotlin)",
	} {
		body := strings.Join(snippets[name].Body, "\n")
		if !strings.Contains(body, "icon.png") {
			t.Errorf("snippet %q lost its iconName default:\n%s", name, body)
		}
		if strings.Contains(body, "images/extension.png") {
			t.Errorf("snippet %q still uses images/extension.png", name)
		}
	}
}
