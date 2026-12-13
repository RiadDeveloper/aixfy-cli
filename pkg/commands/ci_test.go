package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// GitHub Actions workflow generation (gap 21): aixfy's own design —
// Fast publishes no workflow YAML, so the shape is verified here
// against aixfy's decisions, not against Fast.

func TestGenerateWorkflowYAMLParsesAndHasBuildSteps(t *testing.T) {
	out := GenerateWorkflowYAML(21, false)
	var wf map[string]any
	if err := yaml.Unmarshal([]byte(out), &wf); err != nil {
		t.Fatalf("generated workflow does not parse as YAML: %v\n%s", err, out)
	}
	if wf["name"] != "Build extension" {
		t.Fatalf("name = %v, want Build extension", wf["name"])
	}
	jobs, ok := wf["jobs"].(map[string]any)
	if !ok {
		t.Fatalf("jobs is %T, want a map", wf["jobs"])
	}
	build, ok := jobs["build"].(map[string]any)
	if !ok {
		t.Fatalf("jobs.build missing")
	}
	if build["runs-on"] != "ubuntu-latest" {
		t.Fatalf("runs-on = %v, want ubuntu-latest", build["runs-on"])
	}
	steps, ok := build["steps"].([]any)
	if !ok || len(steps) < 5 {
		t.Fatalf("steps = %v, want at least 5", build["steps"])
	}
	var runs []string
	var javaVersion any
	for _, s := range steps {
		step, ok := s.(map[string]any)
		if !ok {
			continue
		}
		if r, ok := step["run"].(string); ok {
			runs = append(runs, r)
		}
		if uses, ok := step["uses"].(string); ok && strings.Contains(uses, "setup-java") {
			if w, ok := step["with"].(map[string]any); ok {
				javaVersion = w["java-version"]
			}
		}
	}
	if javaVersion != 21 {
		t.Fatalf("setup-java java-version = %v, want 21", javaVersion)
	}
	joined := strings.Join(runs, "\n")
	for _, want := range []string{"aixfy sync", "aixfy build"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("no step runs %q; runs are:\n%s", want, joined)
		}
	}
	if !strings.Contains(out, "out/*.aix") {
		t.Fatalf("workflow uploads no out/*.aix artifact")
	}
}

func TestJavaMajorFromVersionOutput(t *testing.T) {
	cases := map[string]int{
		"openjdk version \"21.0.2\" 2024-01-16":  21,
		"openjdk version \"17.0.9\" 2023-10-17":  17,
		"java version \"1.8.0_392\"":             8,
		"openjdk version \"11.0.21\" 2023-10-17": 11,
	}
	for in, want := range cases {
		if got, ok := javaMajorFromVersionOutput(in); !ok || got != want {
			t.Fatalf("javaMajorFromVersionOutput(%q) = %d,%v, want %d,true", in, got, ok, want)
		}
	}
	if _, ok := javaMajorFromVersionOutput("no version here"); ok {
		t.Fatalf("garbage version output parsed as a version")
	}
}

func TestJavaMajorFromPath(t *testing.T) {
	cases := map[string]int{
		"/usr/lib/jvm/java-21-openjdk":       21,
		"/home/u/tools/jdk-17":               17,
		"C:\\Program Files\\Temurin\\jdk-11": 11,
		// Old-style "1.x" paths: the real major is the second
		// number (JDK 8), not 1.
		"/usr/lib/jvm/java-1.8.0-openjdk-amd64": 8,
		"C:\\Program Files\\Java\\jdk1.8.0_392": 8,
	}
	for in, want := range cases {
		if got, ok := javaMajorFromPath(in); !ok || got != want {
			t.Fatalf("javaMajorFromPath(%q) = %d,%v, want %d,true", in, got, ok, want)
		}
	}
	if _, ok := javaMajorFromPath("/opt/jdk"); ok {
		t.Fatalf("version-less path parsed as a version")
	}
}

func TestCIJavaVersionDefaultAndFromJavaHome(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if got, configured, home := ciJavaVersion(fs, config.NewDefaultConfig()); got != DefaultCIJavaVersion || configured != DefaultCIJavaVersion || home != 0 {
		t.Fatalf("no java_home: got JDK %d (configured %d), want default %d", got, configured, DefaultCIJavaVersion)
	}
	cfg := config.NewDefaultConfig()
	cfg.JavaHome = os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if got, configured, home := ciJavaVersion(fs, cfg); got != 17 || configured != 17 || home != 17 {
		t.Fatalf("java_home jdk-17: got JDK %d (configured %d), want 17", got, configured)
	}
}

func TestRunCIWritesRefusesAndOverwrites(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: CITest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	ci := NewCICommand(fs, services.NewLogger())
	target := filepath.Join(dir, ".github", "workflows", "build.yml")
	if code := ci.RunCI(false, false); code != 0 {
		t.Fatalf("first RunCI returned %d", code)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("workflow not written: %v", err)
	}
	var wf map[string]any
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("written workflow does not parse: %v", err)
	}
	if code := ci.RunCI(false, false); code == 0 {
		t.Fatalf("second RunCI without --force succeeded, want a refusal to overwrite")
	}
	if code := ci.RunCI(true, false); code != 0 {
		t.Fatalf("RunCI with --force returned %d", code)
	}
}

func TestRunCIOutsideProjectFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if code := NewCICommand(fs, services.NewLogger()).RunCI(false, false); code == 0 {
		t.Fatalf("RunCI outside a project succeeded, want a loud failure naming aixfy.yml")
	}
}

// F5 — the generated workflow must never install a JDK below 17:
// the Gradle 9.9.4 resolver needs JVM 17+ to run, so a project
// pinned to JDK 8/11 used to generate a workflow that failed at the
// sync step. (The javaMajorFromVersionOutput cases for 8 and 11
// above stay as they are: parsing "11.0.21" as 11 is correct — the
// floor happens when the parsed version becomes workflow output.)
func TestGenerateWorkflowYAMLFloorsJDKBelow17(t *testing.T) {
	for _, v := range []int{8, 11, 0, -1} {
		out := GenerateWorkflowYAML(v, false)
		if !strings.Contains(out, "java-version: 17") {
			t.Fatalf("GenerateWorkflowYAML(%d) must floor the JDK at 17:\n%s", v, out)
		}
	}
	if out := GenerateWorkflowYAML(21, false); !strings.Contains(out, "java-version: 21") {
		t.Fatalf("GenerateWorkflowYAML(21) must keep 21:\n%s", out)
	}
}

func TestCIJavaVersionFloorsJDK11(t *testing.T) {
	jdk11 := os.Getenv("HOME") + "/workspace/tools/jdk-11"
	if _, err := os.Stat(jdk11); err != nil {
		t.Skip("no JDK 11 at ~/workspace/tools/jdk-11")
	}
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.JavaHome = jdk11
	if got, configured, home := ciJavaVersion(fs, cfg); got != 17 || configured != 11 || home != 11 {
		t.Fatalf("java_home jdk-11: got JDK %d (configured %d), want floored 17 from configured 11", got, configured)
	}
}

// B-IMP-6: when the floor applies, `aixfy ci` must warn loudly —
// naming the configured version and the version written — instead
// of silently writing 17 for a project pinned to 8/11.
func TestRunCIWarnsWhenJavaVersionFloored(t *testing.T) {
	jdk11 := os.Getenv("HOME") + "/workspace/tools/jdk-11"
	if _, err := os.Stat(jdk11); err != nil {
		t.Skip("no JDK 11 at ~/workspace/tools/jdk-11")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: CITest\njava_home: '"+jdk11+"'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	ci := NewCICommand(fs, services.NewLogger())
	var code int
	out := captureStdout(t, func() {
		code = ci.RunCI(true, false)
	})
	if code != 0 {
		t.Fatalf("RunCI with java_home jdk-11 returned %d", code)
	}
	if !strings.Contains(out, "11") || !strings.Contains(out, "17") {
		t.Fatalf("RunCI floor warning must name both versions, got: %q", out)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "build.yml"))
	if err != nil {
		t.Fatalf("workflow not written: %v", err)
	}
	if !strings.Contains(string(data), "java-version: 17") {
		t.Fatalf("floored workflow must install JDK 17:\n%s", data)
	}
}

// NDK P2-6 — a native project must get the NDK + CMake install steps
// (and ANDROID_NDK_HOME) in its workflow; a plain project must not.
// D4-L9: sdkmanager is invoked by its full SDK path, not as a bare
// command on PATH — the old expectation pinned the bare call, which
// only works when the runner happens to ship it.
func TestGenerateWorkflowYAMLNativeInstallsNDK(t *testing.T) {
	out := GenerateWorkflowYAML(17, true)
	for _, want := range []string{`"$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" "ndk;30.0.16248370" "cmake;3.22.1"`, "ANDROID_NDK_HOME"} {
		if !strings.Contains(out, want) {
			t.Fatalf("native workflow is missing %q:\n%s", want, out)
		}
	}
	var wf map[string]any
	if err := yaml.Unmarshal([]byte(out), &wf); err != nil {
		t.Fatalf("native workflow does not parse as YAML: %v\n%s", err, out)
	}
	if out := GenerateWorkflowYAML(17, false); strings.Contains(out, "ndk;") || strings.Contains(out, "ANDROID_NDK_HOME") {
		t.Fatalf("non-native workflow must not install the NDK:\n%s", out)
	}
}

// B-P2-21: an empty `native:` key must NOT trigger the NDK install —
// only a real native payload does (a prebuilt .so in jni_libs, or a
// C/C++ build via cpp/CMakeLists.txt). The old test asserted the
// empty key triggered it, so it was rewritten here, not kept.
func TestCINeedsNative(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	cfg := config.NewDefaultConfig()
	if ciNeedsNative(fs, cfg) {
		t.Fatalf("plain project must not need the NDK")
	}
	// Empty `native:` key: no JniLibs, no cpp tree — still no NDK.
	cfg.Native = &config.NativeConfig{}
	if ciNeedsNative(fs, cfg) {
		t.Fatalf("empty `native:` must not need the NDK")
	}
	// Prebuilt .so listed in jni_libs: NDK (for the strip step).
	cfg.Native = &config.NativeConfig{JniLibs: []string{"jni/arm64-v8a/libfoo.so"}}
	if !ciNeedsNative(fs, cfg) {
		t.Fatalf("jni_libs must trigger the NDK install")
	}
	// C/C++ build: cpp/CMakeLists.txt with a native section present.
	cfg.Native = &config.NativeConfig{}
	if err := os.MkdirAll(filepath.Join(dir, "cpp"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cpp", "CMakeLists.txt"), []byte("cmake_minimum_required(VERSION 3.10)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if !ciNeedsNative(fs, cfg) {
		t.Fatalf("cpp/CMakeLists.txt must trigger the NDK install")
	}
	// compile:false forces it off even with a CMakeLists present.
	compile := false
	cfg.Native.Compile = &compile
	if ciNeedsNative(fs, cfg) {
		t.Fatalf("compile:false must not need the NDK")
	}
}

// P2-14 (audit 2026-11-23 CLI): `ci --dry-run --force` silently
// ignored --force — the dry run returns before the exists/force
// check. Nothing is written either way, but the combination now
// warns instead of swallowing the flag.
func TestRunCIDryRunForceWarns(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: CITest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	ci := NewCICommand(fs, services.NewLogger())
	target := filepath.Join(dir, ".github", "workflows", "build.yml")
	var code int
	out, errOut := captureStdoutStderr(t, func() {
		code = ci.RunCI(true, true)
	})
	if code != 0 {
		t.Fatalf("RunCI(force, dryRun) returned %d, want 0 (dry run still prints)", code)
	}
	// Dry-run stdout is the workflow YAML itself, so the warning
	// goes to stderr and must not pollute the YAML.
	if !strings.Contains(errOut, "--force has no effect here") {
		t.Fatalf("RunCI(force, dryRun) printed no warning about --force; stderr was:\n%s", errOut)
	}
	if strings.Contains(out, "--force has no effect here") {
		t.Fatalf("RunCI(force, dryRun) warning leaked into the YAML on stdout:\n%s", out)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote %s, want nothing written", target)
	}
}

func TestCiNeedsNative(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	// No config at all, no CMakeLists: no NDK.
	if ciNeedsNative(fs, nil) {
		t.Fatal("nil config must not need the NDK")
	}
	// B-P2-21: a bare `native:` key with nothing in it needs no NDK.
	if ciNeedsNative(fs, &config.Config{Native: &config.NativeConfig{}}) {
		t.Fatal("empty native: key must not need the NDK")
	}
	// target_abis / strip / platform / ndk_path alone ship nothing.
	if ciNeedsNative(fs, &config.Config{Native: &config.NativeConfig{TargetABIs: []string{"arm64-v8a"}, Platform: 24, NdkPath: "/opt/ndk"}}) {
		t.Fatal("native: with only target_abis/platform/ndk_path must not need the NDK")
	}
	// Prebuilt .so files need the NDK (llvm-strip).
	if !ciNeedsNative(fs, &config.Config{Native: &config.NativeConfig{JniLibs: []string{"jni/arm64-v8a/libfoo.so"}}}) {
		t.Fatal("native: with jni_libs must need the NDK")
	}
	// compile:true needs the NDK even without a CMakeLists.txt.
	if !ciNeedsNative(fs, &config.Config{Native: &config.NativeConfig{Compile: boolPtr(true)}}) {
		t.Fatal("native.compile:true must need the NDK")
	}
	// compile absent + cpp/CMakeLists.txt present: auto-on, needs NDK.
	if err := os.MkdirAll(filepath.Join(dir, "cpp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cpp", "CMakeLists.txt"), []byte("cmake_minimum_required(VERSION 3.22)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ciNeedsNative(fs, &config.Config{Native: &config.NativeConfig{}}) {
		t.Fatal("native: with cpp/CMakeLists.txt and compile absent must need the NDK")
	}
	// compile:false forces it off even with a CMakeLists.txt.
	if ciNeedsNative(fs, &config.Config{Native: &config.NativeConfig{Compile: boolPtr(false)}}) {
		t.Fatal("native.compile:false must not need the NDK even with cpp/CMakeLists.txt")
	}
	// No native: key at all, but a CMakeLists.txt exists: off (no
	// target_abis, no annotation cross-check for built .so files).
	if ciNeedsNative(fs, &config.Config{}) {
		t.Fatal("no native: key must not need the NDK even with cpp/CMakeLists.txt")
	}
}

// FP2-23: ciJavaVersion must honour java_version — the workflow
// installs max(java_home major, java_version), not java_home alone.
func TestCIJavaVersionUsesJavaVersion(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	// java_version: 21, no java_home — the old code wrote JDK 17,
	// which cannot run `javac --release 21` in CI.
	cfg := config.NewDefaultConfig()
	cfg.JavaVersion = 21
	if got, configured, home := ciJavaVersion(fs, cfg); got != 21 || configured != 21 || home != 0 {
		t.Fatalf("java_version 21: got JDK %d (configured %d, home %d), want 21/21/0", got, configured, home)
	}
	// java_version: 21 with a JDK 17 java_home — the release wins.
	cfg.JavaHome = os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if got, configured, home := ciJavaVersion(fs, cfg); got != 21 || configured != 21 || home != 17 {
		t.Fatalf("java_version 21 + java_home jdk-17: got JDK %d (configured %d, home %d), want 21/21/17", got, configured, home)
	}
	// java_version: 11, no java_home — floored to 17, configured 11.
	cfg = config.NewDefaultConfig()
	cfg.JavaVersion = 11
	if got, configured, home := ciJavaVersion(fs, cfg); got != 17 || configured != 11 || home != 0 {
		t.Fatalf("java_version 11: got JDK %d (configured %d, home %d), want 17/11/0", got, configured, home)
	}
}

// FP2-23 (secondary): an invalid/unresolvable java_home must warn
// loudly instead of silently falling back to 17 while the success
// message still claims the version came from java_home.
func TestRunCIWarnsWhenJavaHomeUnresolvable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: CITest\njava_home: '/opt/no-such-jdk'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	ci := NewCICommand(fs, services.NewLogger())
	var code int
	out := captureStdout(t, func() {
		code = ci.RunCI(true, false)
	})
	if code != 0 {
		t.Fatalf("RunCI with unresolvable java_home returned %d", code)
	}
	// The java_home is cleaned to native separators on load, so
	// on Windows the warning shows backslashes — compare in
	// slash form on every OS.
	slashed := filepath.ToSlash(out)
	if !strings.Contains(slashed, "could not be resolved") || !strings.Contains(slashed, "/opt/no-such-jdk") {
		t.Fatalf("RunCI must warn that the java_home could not be resolved, got: %q", out)
	}
	if strings.Contains(slashed, "from java_home /opt/no-such-jdk") {
		t.Fatalf("RunCI must not claim the JDK came from an unresolvable java_home, got: %q", out)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "build.yml"))
	if err != nil {
		t.Fatalf("workflow not written: %v", err)
	}
	if !strings.Contains(string(data), "java-version: 17") {
		t.Fatalf("unresolvable java_home must fall back to the default JDK 17:\\n%s", data)
	}
}

// TestJavaMajorFromVersionOutputPickedUpLine (R2-N10): the JVM
// may print a `Picked up ...` line first (JAVA_TOOL_OPTIONS),
// and that line can itself carry a quoted number — the old
// whole-output regex took the FIRST quoted number as the version.
func TestJavaMajorFromVersionOutputPickedUpLine(t *testing.T) {
	in := "Picked up JAVA_TOOL_OPTIONS: -Dfoo=\"11\"\njava version \"1.8.0_392\"\nJava(TM) SE Runtime Environment (build 1.8.0_392-b08)\n"
	if got, ok := javaMajorFromVersionOutput(in); !ok || got != 8 {
		t.Fatalf("javaMajorFromVersionOutput(Picked-up + 1.8) = %d,%v, want 8,true", got, ok)
	}
	in2 := "Picked up _JAVA_OPTIONS: -Xmx1g\nopenjdk version \"21.0.2\" 2024-01-16\nOpenJDK Runtime Environment (build 21.0.2+13)\n"
	if got, ok := javaMajorFromVersionOutput(in2); !ok || got != 21 {
		t.Fatalf("javaMajorFromVersionOutput(Picked-up + 21) = %d,%v, want 21,true", got, ok)
	}
}
