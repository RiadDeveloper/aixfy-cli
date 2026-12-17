package commands

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

// DoctorCommand checks the machine and the Aixfy install for everything a
// build needs, and tells the developer exactly what is broken and how to
// fix it — the same idea as `flutter doctor` or `brew doctor`.
type DoctorCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
}

func NewDoctorCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *DoctorCommand {
	return &DoctorCommand{fs: fs, lgr: lgr, lib: lib}
}

type doctorCheck struct {
	name   string
	status string // "ok", "warn", "fail"
	detail string
	fix    string
}

func (d *DoctorCommand) Run() int {
	d.lgr.Log("")
	d.lgr.Log(color.CyanString("🩺 AIXFY Doctor — checking your setup"))
	d.lgr.Log("")

	// Each check prints its result as it completes (see
	// reportCheck): doctor used to run all ~9s of checks silently
	// and dump the results at the end, so the whole run showed
	// nothing but the header while it worked. The lines, their
	// order and the summary are unchanged — only the timing.
	fails, warns := 0, 0
	report := func(c doctorCheck) { d.reportCheck(c, &fails, &warns) }
	reportMany := func(cs ...doctorCheck) {
		for _, c := range cs {
			report(c)
		}
	}

	if runtime.GOOS == "android" {
		// On Android there is no system JDK to check: Java runs
		// through the bundled OpenJDK + jvm-runner, so the JDK
		// check is the bundled-JDK check below (and `git lfs`
		// is never relevant — the tool tree arrives in the app
		// bundle, never via a git checkout).
		report(d.checkAndroid())
	} else {
		report(d.checkJava())
	}
	if runTermuxJDKCheck() {
		// Termux ships no JDK: `aixfy doctor` on a phone must say
		// so in Termux terms (`pkg install openjdk-17`), not point
		// at a desktop Temurin download the user cannot use. The
		// generic JDK check above still runs — this one only adds
		// the Termux-specific diagnosis and fix.
		report(d.checkTermux())
	}
	if termuxLikeEnv() {
		// The app's Termux-like shell (AIXFY_TERMUX_ENV=1) or
		// Termux itself with a real java: Gradle and native
		// builds can run in this environment, so doctor checks
		// the tools they need — a third branch alongside
		// checkAndroid (bundled JDK + bridge) and checkTermux
		// (the Termux JDK).
		report(d.checkTermuxEnv())
	}
	reportMany(d.checkToolJars()...)
	if mc := d.checkToolsManifest(); mc != nil {
		report(*mc)
	}
	reportMany(d.checkToolJarVersions()...)
	report(d.checkConfig())
	report(d.checkCompileSDK())
	report(d.checkNDK())
	report(d.checkBuildTools())
	report(d.checkEditorFiles())
	if runtime.GOOS != "android" {
		report(d.checkGitLFS(d.gradleLauncherNeedsLFS()))
	}
	report(d.checkNetwork())
	report(d.checkWritable())

	d.lgr.Log("")
	if fails == 0 && warns == 0 {
		d.lgr.Log(color.GreenString("  All checks passed — you're good to build. 🎉"))
		return 0
	}
	if fails > 0 {
		d.lgr.Log(fmt.Sprintf("  %d problem(s) found. Fix them above, then run `aixfy doctor` again.", fails))
		return 1
	}
	d.lgr.Log(fmt.Sprintf("  %d warning(s) — builds may still work, but check the notes above.", warns))
	return 0
}

// reportCheck prints one check's result (and counts it): the
// per-check line doctor prints as each check completes, so a run
// narrates itself instead of dumping every result at the end.
func (d *DoctorCommand) reportCheck(c doctorCheck, fails, warns *int) {
	switch c.status {
	case "ok":
		d.lgr.Log("  " + color.GreenString("✓ ") + c.name + detailSuffix(c.detail))
	case "warn":
		*warns++
		d.lgr.Log("  " + color.YellowString("⚠ ") + c.name + detailSuffix(c.detail))
		if c.fix != "" {
			d.lgr.Log("      " + color.New(color.FgHiBlack).Sprint("Fix: ") + c.fix)
		}
	case "fail":
		*fails++
		d.lgr.Log("  " + color.RedString("✗ ") + c.name + detailSuffix(c.detail))
		if c.fix != "" {
			d.lgr.Log("      " + color.New(color.FgHiBlack).Sprint("Fix: ") + c.fix)
		}
	}
}

func detailSuffix(detail string) string {
	if detail == "" {
		return ""
	}
	return " — " + detail
}

// javacVersionRe matches both modern ("javac 17.0.9") and legacy
// ("javac 1.8.0_391") version output: for the 1.x form the major
// version is the second component.
var javacVersionRe = regexp.MustCompile(`javac (\d+)(?:\.(\d+))?`)

// checkJava requires javac (JDK 11+; 17+ recommended) from the JDK the
// build actually uses: a project's `java_home` wins, then the JAVA_HOME
// environment variable, then PATH — the same order JavacExe() uses —
// so doctor checks that JDK's javac when one is configured instead of
// passing on PATH while the build fails (or vice versa). JDK 11–16 is
// Java-only: a Kotlin project on it fails, because the Kotlin daemon
// needs JDK 17+ (see ci.go), so that combination is a failure, not a
// warning.
//
// (There is no Go check: building an extension never invokes Go — the
// old "Go >= 1.26" requirement failed users who only ever run the
// prebuilt binary.)
func (d *DoctorCommand) checkJava() doctorCheck {
	name := "JDK (javac)"
	javacPath := ""
	// The project config, when one loads: its java_home picks the
	// JDK, and its kotlin flag decides whether 11–16 is a warning
	// (Java-only) or a failure (Kotlin needs 17+).
	var cfg *config.Config
	if cfgFile := d.fs.ConfigFile(); cfgFile != "" {
		if c, err := config.LoadConfig(cfgFile); err == nil {
			cfg = c
		}
	}
	kotlinProject := cfg != nil && cfg.Kotlin.Enabled
	if cfg != nil && cfg.JavaHome != "" {
		d.fs.SetJavaHome(cfg.JavaHome)
		jh, err := d.fs.JavaHomeDir()
		if err != nil {
			return doctorCheck{"JDK (java_home)", "fail", err.Error(), "Point java_home at a real JDK directory, or remove it to use the system JDK."}
		}
		name = "JDK (java_home)"
		javacPath = filepath.Join(jh, "bin", "javac")
		if runtime.GOOS == "windows" {
			javacPath += ".exe"
		}
	}
	// JAVA_HOME is the next JDK the build uses (JavacExe prefers it
	// over PATH), so doctor must check it too: with JAVA_HOME set to
	// a valid JDK and javac off PATH, doctor used to fail "not found
	// on PATH" while builds worked fine — and with a stale JAVA_HOME
	// it blamed PATH instead of naming JAVA_HOME (final CLI audit
	// 2026-11-23). JavaHomeDir validates JAVA_HOME the same way it
	// validates java_home, so a bad value fails here with its reason.
	if javacPath == "" && strings.TrimSpace(os.Getenv("JAVA_HOME")) != "" {
		jh, err := d.fs.JavaHomeDir()
		if err != nil {
			return doctorCheck{"JDK (JAVA_HOME)", "fail", err.Error(), "Point JAVA_HOME at a real JDK directory, or unset it to use the system JDK."}
		}
		name = "JDK (JAVA_HOME)"
		javacPath = filepath.Join(jh, "bin", "javac")
		if runtime.GOOS == "windows" {
			javacPath += ".exe"
		}
	}
	if javacPath == "" {
		path, err := exec.LookPath("javac")
		if err != nil {
			return doctorCheck{name, "fail", "not found on PATH", "Install a JDK 17+ (Temurin: https://adoptium.net/) and make sure `javac` is on PATH."}
		}
		javacPath = path
	}
	// javac prints its version to stderr. Bounded (FP2-25):
	// a hung javac used to hang `aixfy doctor` indefinitely —
	// the same 10 s bound the `java -version` probe below uses.
	probeCtx, probeCancel := context.WithTimeout(context.Background(), javaVersionProbeTimeout)
	out, err := exec.CommandContext(probeCtx, javacPath, "-version").CombinedOutput()
	probeCancel()
	if err != nil {
		return doctorCheck{name, "fail", "could not run `" + javacPath + " -version`", "Reinstall a JDK 17+."}
	}
	m := javacVersionRe.FindStringSubmatch(string(out))
	if m == nil {
		return doctorCheck{name, "warn", "could not parse version: " + strings.TrimSpace(string(out)), ""}
	}
	major, _ := strconv.Atoi(m[1])
	if major == 1 && m[2] != "" {
		// "javac 1.8.0" is JDK 8, not JDK 1.
		major, _ = strconv.Atoi(m[2])
	}
	ver := "javac " + strconv.Itoa(major)
	if major < 11 {
		return doctorCheck{name, "fail", ver + " (need JDK 11 or newer)", "Install a JDK 17+ (Temurin: https://adoptium.net/)."}
	}
	// FP2-24: the build compiles with `--release <java_version>`,
	// so a JDK older than the project's java_version cannot build
	// it even though javac itself is fine — doctor used to report
	// "ok, javac 17" for a java_version: 21 project and the build
	// then failed at `javac --release 21`. This sits above the
	// 11–16 warning so a Java project on JDK 11 with
	// java_version: 17 fails here instead of merely warning.
	if cfg != nil && cfg.JavaVersion != 0 && cfg.JavaRelease() > major {
		need := strconv.Itoa(cfg.JavaRelease())
		return doctorCheck{name, "fail", ver + " but the project needs --release " + need + " (java_version: " + need + ")", "Install a JDK " + need + "+ (Temurin: https://adoptium.net/), or lower java_version in aixfy.yml."}
	}
	if major < 17 {
		if kotlinProject {
			return doctorCheck{name, "fail", ver + " (Kotlin projects need JDK 17+)", "Install a JDK 17+ (Temurin: https://adoptium.net/) — the Kotlin daemon needs JDK 17+."}
		}
		return doctorCheck{name, "warn", ver + " (17+ recommended; JDK 11–16 is Java-only — Kotlin projects need 17+)", "JDK 17+ is recommended — Kotlin projects need it."}
	}
	// Resolve symlinks first: on many systems javac is a symlink
	// (e.g. /usr/bin/javac -> /etc/alternatives/javac -> the real
	// JDK), and Dir(Dir(symlink)) points at /usr, not the JDK home.
	resolvedJavac := javacPath
	if real, err := filepath.EvalSymlinks(javacPath); err == nil {
		resolvedJavac = real
	}
	javaExe := filepath.Join(filepath.Dir(filepath.Dir(resolvedJavac)), "bin", "java")
	if runtime.GOOS == "windows" {
		javaExe += ".exe"
	}
	if _, err := os.Stat(javaExe); err != nil {
		return doctorCheck{name, "warn", ver + " but `java` is missing", "Your JDK install looks incomplete — reinstall it."}
	}
	// javac existing is not enough: the build also runs `java`
	// (R8, ProGuard, the processor jar), so a JDK whose `java`
	// is broken, or a different major than javac, used to pass
	// doctor and then fail the build. Probe it the same way
	// javac is probed — with a short timeout, so a hung runtime
	// cannot hang doctor (a `java` that never answers is itself
	// a broken JDK).
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	javaOut, err := exec.CommandContext(ctx, javaExe, "-version").CombinedOutput()
	if err != nil {
		return doctorCheck{name, "warn", ver + " but `java -version` failed: " + strings.TrimSpace(string(javaOut)), "Your JDK install looks incomplete — reinstall it."}
	}
	javaMajor, ok := javaMajorFromVersionOutput(string(javaOut))
	if !ok {
		return doctorCheck{name, "warn", ver + " but the `java` version could not be parsed: " + strings.TrimSpace(string(javaOut)), ""}
	}
	if javaMajor < 11 {
		return doctorCheck{name, "fail", ver + " but `java` is " + strconv.Itoa(javaMajor) + " (need JDK 11 or newer)", "Install a JDK 17+ (Temurin: https://adoptium.net/)."}
	}
	if javaMajor != major {
		return doctorCheck{name, "warn", ver + " but `java` is " + strconv.Itoa(javaMajor) + " — javac and java come from different JDKs", "Make sure `java` and `javac` come from the same JDK 17+ install."}
	}
	return doctorCheck{name, "ok", ver, ""}
}

// checkAndroid runs only on Android (GOOS=android, the Flutter
// app): it verifies the two things a build needs that no system
// provides on a phone — the bundled OpenJDK (jdk/ under the tool
// tree, with libjvm.so the runner dlopens) and the jvm-runner
// binary itself. A missing JDK or runner is a failure; a JDK
// whose release file cannot be read only warns (the version is
// informational here — the build probes it through the runner).
func (d *DoctorCommand) checkAndroid() doctorCheck {
	name := "Bundled OpenJDK + JVM bridge"
	jdk := d.fs.BundledJDKHome()
	if jdk == "" {
		return doctorCheck{name, "fail", "no bundled OpenJDK found (looked for jdk/ under the tool tree, AIXFY_JDK_HOME)", "Reopen the app so setup re-extracts the CLI bundle (it retries on every launch, and every CLI command ensures the bundle first); if it keeps failing, free some storage and reinstall the app."}
	}
	if _, err := os.Stat(filepath.Join(jdk, "lib", "server", "libjvm.so")); err != nil {
		return doctorCheck{name, "fail", "bundled OpenJDK at " + jdk + " has no lib/server/libjvm.so", "Reopen the app so setup re-extracts the CLI bundle; if it keeps failing, free some storage and reinstall the app."}
	}
	runner := d.fs.JavaExe()
	if _, err := os.Stat(runner); err != nil {
		// The runner may be a bare name on PATH (the jvmRunnerExe
		// fallback) — a bare name never stats, so resolve it
		// before failing, or doctor false-fails on a working
		// bridge.
		if p, lerr := exec.LookPath(runner); lerr == nil {
			runner = p
		} else {
			return doctorCheck{name, "fail", "jvm-runner not found at " + runner, "Reinstall the app — the Android bundle must contain the jvm-runner (AIXFY_JVM_RUNNER, or tools/aixfy-jvm-runner in the tool tree)."}
		}
	}
	ver := ""
	if data, err := os.ReadFile(filepath.Join(jdk, "release")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "JAVA_VERSION=") {
				ver = strings.Trim(strings.TrimPrefix(line, "JAVA_VERSION="), "\"")
				break
			}
		}
	}
	detail := "OpenJDK"
	if ver != "" {
		detail += " " + ver
	}
	detail += " (" + jdk + "), jvm-runner present"
	// Actually run the bridge once: a present-but-broken runner
	// (bad libjvm, missing JDK) used to pass this check and fail
	// only at build time. A failed probe is a warning, not a
	// failure — the static checks above already passed — and it
	// is capped at a minute so a hung runner cannot stall doctor.
	pr := &utils.ProcessRunner{Timeout: time.Minute}
	if _, err := pr.RunOutput(runner, []string{"-version"}, nil); err != nil {
		return doctorCheck{name, "warn", detail + ", jvm-runner -version probe failed: " + err.Error(), "The bridge is present but would not start — builds may fail; reinstall the app if they do."}
	}
	return doctorCheck{name, "ok", detail, ""}
}

// isTermux reports whether Aixfy is running inside Termux (Android):
// Termux sets TERMUX_VERSION, and its $PREFIX is
// /data/data/com.termux/files/usr. Either signal is enough — a user
// who cleared one env var still has the other.
func isTermux() bool {
	if strings.TrimSpace(os.Getenv("TERMUX_VERSION")) != "" {
		return true
	}
	return strings.Contains(os.Getenv("PREFIX"), "com.termux")
}

// runTermuxJDKCheck reports whether the Termux JDK check applies
// in this environment: plain Termux yes; the app no. The app never
// has a PATH JDK by design — the bundle java is never symlinked
// onto PATH, and openjdk-17 is deliberately not apt-installed
// (the bundle already ships OpenJDK 17, and there is no apt on
// the phone at all: prefix exec is blocked). Running the check
// there false-fails every time with `pkg install openjdk-17` advice
// the phone must never follow; the bundled JDK is already covered
// by checkAndroid. Plain Termux (no marker) keeps the check: there
// the install advice is correct.
func runTermuxJDKCheck() bool {
	return isTermux() && !isAppTermuxEnv()
}

// isAppTermuxEnv reports whether Aixfy runs inside the app's
// Termux-like shell: the app sets AIXFY_TERMUX_ENV=1 (see
// TermuxSetup.env). Plain Termux never sets it, so this is the
// one signal that separates "the app" from "a user in Termux".
func isAppTermuxEnv() bool {
	return strings.TrimSpace(os.Getenv("AIXFY_TERMUX_ENV")) == "1"
}

// termuxLikeEnv reports whether Aixfy runs in a Termux-like
// environment on Android: the app's own shell sets
// AIXFY_TERMUX_ENV=1, and plain Termux counts when it has a real
// `java` on PATH (the JDK the Gradle daemon and the JVM bridge
// need). The Gradle gate (deps.go), the native Termux-clang mode
// (native_cpp.go) and the doctor branch below all share this one
// test, so "Termux-like" never drifts between them. On desktop
// it is false unless the marker is set explicitly — a plain
// desktop machine has neither Termux signal.
func termuxLikeEnv() bool {
	if strings.TrimSpace(os.Getenv("AIXFY_TERMUX_ENV")) == "1" {
		return true
	}
	if !isTermux() {
		return false
	}
	_, err := exec.LookPath("java")
	return err == nil
}

// termuxEnvJavaPath resolves the java binary checkTermuxEnv
// probes: on Android the JVM bridge (the runner path passed in —
// PATH java does not exist in the app since the bundle java is
// never symlinked onto PATH, and probing it always failed in the
// app with a fix — `pkg install openjdk-17` — the phone must never
// follow), elsewhere the java on PATH. goos is a parameter, and the
// bridge path is passed in, so the Android branch is unit-testable
// on desktop: FileService.JavaExe is itself GOOS-gated and returns
// the desktop java in tests, never the runner.
func termuxEnvJavaPath(goos, bridge string) (string, error) {
	if goos == "android" {
		if bridge == "" {
			return "", fmt.Errorf("no JVM bridge (jvm-runner) found — the bundled OpenJDK cannot run")
		}
		return bridge, nil
	}
	return exec.LookPath("java")
}

// checkTermuxEnv runs only in a Termux-like environment (see
// Run): alongside checkAndroid (the bundled JDK + bridge) and
// checkTermux (the Termux JDK), it verifies the two things
// Gradle and native builds need that neither of those checks
// covers — a `java` that actually runs, and the native tools
// (clang, cmake) on PATH. A missing java fails (Gradle cannot run
// without it); missing native tools only warn (Java-only builds
// still work). On Android the java probed is the JVM bridge, not
// PATH java (see termuxEnvJavaPath): the app has no java on PATH,
// and Gradle runs embedded in the bridge JVM — the probe confirms
// the bridge (and therefore embedded Gradle) can start.
func (d *DoctorCommand) checkTermuxEnv() doctorCheck {
	return d.checkTermuxEnvFor(runtime.GOOS)
}

func (d *DoctorCommand) checkTermuxEnvFor(goos string) doctorCheck {
	name := "Termux environment (Gradle + native tools)"
	javaPath, err := termuxEnvJavaPath(goos, d.fs.JavaExe())
	if err != nil {
		if goos == "android" {
			return doctorCheck{name, "fail", err.Error(), "Reinstall the app — the Android bundle must contain the jvm-runner (AIXFY_JVM_RUNNER, or tools/aixfy-jvm-runner in the tool tree)."}
		}
		return doctorCheck{name, "fail", "no `java` on PATH — Gradle and the JVM bridge cannot run in this environment", "Install OpenJDK 17 in Termux: `pkg install openjdk-17`, then run `aixfy doctor` again."}
	}
	// Bounded, like checkTermux's javac probe: a hung java must
	// not hang doctor. The version is informational here — the
	// check is that java runs at all.
	ctx, cancel := context.WithTimeout(context.Background(), javaVersionProbeTimeout)
	out, err := exec.CommandContext(ctx, javaPath, "-version").CombinedOutput()
	cancel()
	if err != nil {
		if goos == "android" {
			return doctorCheck{name, "fail", "could not run the JVM bridge (`jvm-runner -version`)", "The bridge is present but would not start — builds may fail; reinstall the app if they do."}
		}
		return doctorCheck{name, "fail", "could not run `java -version`", "Reinstall the JDK in Termux: `pkg install openjdk-17`."}
	}
	detail := "java runs"
	if major, ok := javaMajorFromVersionOutput(string(out)); ok {
		detail = "java " + strconv.Itoa(major)
	}
	var missing []string
	for _, tool := range []string{"clang", "cmake"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	if len(missing) > 0 {
		return doctorCheck{name, "warn", detail + " but native tool(s) missing from PATH: " + strings.Join(missing, ", "), "Install them in Termux: `pkg install clang cmake` — native C/C++ builds need them (Java-only builds work without them)."}
	}
	return doctorCheck{name, "ok", detail + ", clang + cmake on PATH", ""}
}

// checkTermux runs only under Termux (see Run): a phone has no JDK
// until the user installs one, and the desktop JDK advice from
// checkJava does not apply there. A missing JDK is a fail with the
// Termux install command; a present JDK is an ok with its version —
// unless it is below the same JDK floor checkJava applies (< 11
// fails, < 17 warns: FIMP-28 — on Termux this is the only javac
// check, since checkJava does not run on Android, so JDK 8 used to
// pass doctor and fail only at build time). Like checkJava it also
// compares the project's java_version (FP2-24) and warns when the
// version string cannot be parsed at all, instead of reading an
// unparseable `javac -version` as ok.
func (d *DoctorCommand) checkTermux() doctorCheck {
	name := "Termux (Android)"
	var cfg *config.Config
	if cfgFile := d.fs.ConfigFile(); cfgFile != "" {
		if c, err := config.LoadConfig(cfgFile); err == nil {
			cfg = c
		}
	}
	javacPath, err := exec.LookPath("javac")
	if err != nil {
		return doctorCheck{name, "fail", "no JDK installed", "Install OpenJDK 17 in Termux: `pkg install openjdk-17`, then run `aixfy doctor` again."}
	}
	// Bounded (FP2-25): same 10 s bound as checkJava's probes —
	// a hung javac must not hang doctor.
	ctx, cancel := context.WithTimeout(context.Background(), javaVersionProbeTimeout)
	out, err := exec.CommandContext(ctx, javacPath, "-version").CombinedOutput()
	cancel()
	if err != nil {
		return doctorCheck{name, "fail", "could not run `javac -version`", "Reinstall the JDK in Termux: `pkg install openjdk-17`."}
	}
	m := javacVersionRe.FindStringSubmatch(string(out))
	if m == nil {
		return doctorCheck{name, "warn", "could not parse version: " + strings.TrimSpace(string(out)), "Reinstall the JDK in Termux: `pkg install openjdk-17`."}
	}
	major, _ := strconv.Atoi(m[1])
	if major == 1 && m[2] != "" {
		major, _ = strconv.Atoi(m[2])
	}
	ver := "javac " + strconv.Itoa(major)
	// Same JDK floor as checkJava: < 11 fails, < 17 warns.
	if major < 11 {
		return doctorCheck{name, "fail", ver + " (need JDK 11 or newer)", "Install OpenJDK 17 in Termux: `pkg install openjdk-17`, then run `aixfy doctor` again."}
	}
	// FP2-24, Termux form: the build compiles with
	// `--release <java_version>`, so a JDK older than the
	// project's java_version cannot build it even though javac
	// itself is fine — doctor used to report "ok, javac 17"
	// for a java_version: 21 project and the build then failed
	// at `javac --release 21`. This sits above the 11–16
	// warning, like checkJava.
	if cfg != nil && cfg.JavaVersion != 0 && cfg.JavaRelease() > major {
		need := strconv.Itoa(cfg.JavaRelease())
		return doctorCheck{name, "fail", ver + " but the project needs --release " + need + " (java_version: " + need + ")", "Install OpenJDK " + need + " in Termux: `pkg install openjdk-" + need + "`, or lower java_version in aixfy.yml."}
	}
	if major < 17 {
		// Same Kotlin distinction as checkJava (D4-L8): a
		// Kotlin project on JDK 11–16 fails — the Kotlin
		// daemon needs JDK 17+ — instead of merely warning.
		// On Termux this is the only javac check, so a warn
		// here used to let the build fail later instead.
		if cfg != nil && cfg.Kotlin.Enabled {
			return doctorCheck{name, "fail", ver + " (Kotlin projects need JDK 17+)", "Install OpenJDK 17 in Termux: `pkg install openjdk-17` — the Kotlin daemon needs JDK 17+."}
		}
		return doctorCheck{name, "warn", ver + " (17+ recommended; JDK 11–16 is Java-only — Kotlin projects need 17+)", "JDK 17+ is recommended — install it in Termux: `pkg install openjdk-17`."}
	}
	return doctorCheck{name, "ok", "JDK found (" + ver + ")", ""}
}

// checkToolJars verifies every bundled jar the build pipeline needs: it
// must exist and be a real jar (not a Git LFS pointer or a broken file).
// checkToolsManifest reports the signed tools manifest as its own
// check. The jar resolvers only warn-and-proceed (a bare log line)
// when the manifest is missing, unsigned, or does not list a jar,
// so without this the doctor could print that warning and still
// end with "All checks passed" — the summary counts only
// doctorCheck statuses. A missing/unsigned manifest is a warn,
// not a fail: builds still work, but the own jars run without the
// hash check. Returns nil when the manifest cannot be probed at
// all (no install root, or the processor jar itself is missing —
// checkToolJars already fails that case, so a second line would
// only be noise).
func (d *DoctorCommand) checkToolsManifest() *doctorCheck {
	if d.lib == nil {
		return nil
	}
	root, ok := d.fs.ResolveLibPath()
	if !ok {
		return nil
	}
	proc, err := d.lib.ProcessorJar()
	if err != nil {
		return nil
	}
	err = jarsecurity.VerifyJar(root, proc)
	if err == nil {
		// Only the processor jar was hash-checked by this check —
		// say so, not "own jars" (B-R3): the other jars are
		// checked by their own resolvers and by checkToolJars.
		return &doctorCheck{"Signed tools manifest", "ok", "signature valid, processor jar hash-checked", ""}
	}
	if errors.Is(err, jarsecurity.ErrNoManifest) || errors.Is(err, jarsecurity.ErrNoManifestSignature) || errors.Is(err, jarsecurity.ErrNoManifestEntry) {
		return &doctorCheck{"Signed tools manifest", "warn", err.Error() + " — own jars run without the hash check", "Regenerate it: ./scripts/regenerate-tools-manifest.sh (from the tool repo)."}
	}
	return &doctorCheck{"Signed tools manifest", "fail", err.Error(), "Restore the tool tree from git."}
}

func (d *DoctorCommand) checkToolJars() []doctorCheck {
	type jarCheck struct {
		name    string
		resolve func() (string, error)
		fix     string
	}
	jars := []jarCheck{
		{"Annotation processor jar", d.lib.ProcessorJar, "Rebuild it: ./package.sh (or restore tools/aixfy-processor.jar from git)."},
		{"Category-check jar", d.lib.CategoryCheckJar, "Rebuild it: ./scripts/rebuild-category-check-jar.sh (or restore tools/aixfy-category-check.jar from git)."},
		{"Desugar jar", d.lib.DesugarJar, "Rebuild it: ./package.sh (or restore tools/aixfy-desugar.jar from git)."},
		{"Relocator jar", d.lib.RelocatorJar, "Rebuild it: cd aixfy-relocator && ./gradlew copyRelocatorJar (or restore tools/aixfy-relocator.jar from git)."},
		{"R8/D8 jar", d.lib.R8Jar, "Restore optimizers/r8/d8.jar from git."},
		{"Jetifier jar", d.lib.JetifierJar, "Restore tools/jetifier.jar from git."},
		// ASM + rt.jar (C8R10-01): the last two jars doctor never
		// deep-checked — a PK-header garbage body in either
		// installed with exit 0 and doctor reported a clean bill
		// of health. asm is live on every --r8 build (the strip
		// step puts it on the JVM classpath); rt is dormant on
		// JDK 17 but breaks desugar on a legacy JDK. Both are
		// validity-checked like the other own jars, so the R-22
		// invalid-jar filter refuses a corrupt one.
		{"ASM jar", d.lib.AsmJar, "Restore tools/asm-9.11.1.jar from git."},
		{"rt.jar", d.lib.RtJar, "Restore tools/rt.jar from git."},
		{"AixfyC Kotlin compiler jar", d.lib.AixfycJar, "Rebuild it: ./package.sh (or restore compilers/kotlin-compiler/ from git)."},
		{"Android runtime jar", d.lib.AndroidJarPath, "Restore the tool tree from git."},
	}

	// Resolve every jar first, then deep-validate the resolved
	// ones in parallel (deepValidJarFiles): each validation
	// decompresses the whole jar, and sequential it cost doctor
	// ~8s. The checks are emitted in list order afterwards, so
	// the output is identical to the sequential version.
	var checks []doctorCheck
	pending := make([]doctorCheck, len(jars))
	var toValidate []string
	var validateIdx []int
	for i, j := range jars {
		path, err := j.resolve()
		if err != nil {
			pending[i] = doctorCheck{j.name, "fail", jarResolveDetail(err), j.fix}
			continue
		}
		toValidate = append(toValidate, path)
		validateIdx = append(validateIdx, i)
	}
	valid := deepValidJarFiles(toValidate)
	for k, i := range validateIdx {
		pending[i] = d.checkJarFileValid(jars[i].name, toValidate[k], jars[i].fix, valid[k])
	}
	checks = append(checks, pending...)

	// Xtend compiler jar (B-R3): one of the seven own jars, but
	// doctor never checked it — a tampered driver passed
	// silently. A missing bundled jar only warns: the build falls
	// back to the sync-box Xtend jars (see checkXtendCompiler),
	// so a missing driver must not fail doctor the way a missing
	// processor jar does. A jar that IS present but fails
	// verification (AixfyXtendJar refuses it) fails, like the
	// other own jars.
	if xtendJar, err := d.lib.AixfyXtendJar(); err != nil {
		if d.xtendDriverPresent() {
			checks = append(checks, doctorCheck{"Xtend compiler jar", "fail", err.Error(), "Restore compilers/xtend-compiler/ from git."})
		} else {
			checks = append(checks, doctorCheck{"Xtend compiler jar", "warn", "not found: " + err.Error(), "Restore compilers/xtend-compiler/ from git, or run `aixfy sync` for the sync-box Xtend compiler."})
		}
	} else {
		checks = append(checks, d.checkJarFile("Xtend compiler jar", xtendJar, "Restore compilers/xtend-compiler/ from git."))
	}

	// ProGuard ships as several jars in optimizers/proguard/.
	// D-06: PgJars fails verification (an unlisted jar, or a
	// hash mismatch) when jars ARE present but refused — that
	// must not report "none found", which hides the security
	// event. "none found" stays for the genuinely-empty case
	// (no jars on disk, or the cache fallback missing).
	if pgJars, err := d.lib.PgJars(); err != nil || len(pgJars) == 0 {
		if err != nil && isJarVerificationFailure(err) {
			checks = append(checks, doctorCheck{"ProGuard jars", "fail", "present but failed verification: " + err.Error(), "Restore optimizers/proguard/ from git."})
		} else {
			checks = append(checks, doctorCheck{"ProGuard jars", "fail", "none found", "Restore optimizers/proguard/ from git."})
		}
	} else {
		bad := false
		valid := deepValidJarFiles(pgJars)
		for i, p := range pgJars {
			if !valid[i] {
				checks = append(checks, doctorCheck{"ProGuard jars", "fail", filepath.Base(p) + " is not a valid jar", "Restore optimizers/proguard/ from git."})
				bad = true
				break
			}
		}
		if !bad {
			checks = append(checks, doctorCheck{"ProGuard jars", "ok", fmt.Sprintf("%d jar(s)", len(pgJars)), ""})
		}
	}

	// Runtime jars (C8R9-01): the ~80 MIT jars under runtime/ are
	// bundled into every .aix and dexed into APKs, but doctor
	// never validity-checked any of them — and the --from-dir
	// gate only reads their 2-byte "PK" prefix. A header-intact
	// but body-corrupt runtime jar therefore installed with exit
	// 0 and doctor reported a clean bill of health. Check every
	// jar the directory holds, aggregated into one line like the
	// ProGuard jars: a missing/empty runtime/ fails (every build
	// needs these jars), and a present-but-invalid jar fails
	// naming it, so the R-22 invalid-jar filter refuses the
	// install.
	if runtimeDir, err := d.fs.ResolveFilePath("runtime"); err != nil {
		checks = append(checks, doctorCheck{"Runtime jars", "fail", "missing: runtime/ directory not found", "Restore runtime/ from git."})
	} else if entries, err := os.ReadDir(runtimeDir); err != nil {
		checks = append(checks, doctorCheck{"Runtime jars", "fail", "missing: cannot list runtime/: " + err.Error(), "Restore runtime/ from git."})
	} else {
		var jars []string
		for _, e := range entries {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".jar") {
				continue
			}
			jars = append(jars, filepath.Join(runtimeDir, e.Name()))
		}
		if len(jars) == 0 {
			checks = append(checks, doctorCheck{"Runtime jars", "fail", "none found", "Restore runtime/ from git."})
		} else {
			bad := ""
			valid := deepValidJarFiles(jars)
			for i, p := range jars {
				if isLFSpointerFile(p) {
					bad = filepath.Base(p) + " is a Git LFS pointer, not the real jar"
					break
				}
				if !valid[i] {
					bad = filepath.Base(p) + " is not a valid jar file"
					break
				}
			}
			if bad != "" {
				checks = append(checks, doctorCheck{"Runtime jars", "fail", bad, "Restore runtime/ from git."})
			} else {
				checks = append(checks, doctorCheck{"Runtime jars", "ok", fmt.Sprintf("%d jar(s)", len(jars)), ""})
			}
		}
	}

	// Bundled AARs (C8R9-02): the six AARs under tools/apk-aars/
	// are exploded by `aixfy apk`, but neither the --from-dir
	// gate nor doctor ever looked at them — a corrupt bundled
	// AAR installed with exit 0 and failed only later, loudly,
	// at apk time. Validity-check every AAR the directory
	// holds, aggregated into one line: a present-but-invalid
	// AAR fails naming it, so the R-22 invalid-jar filter
	// refuses the install. A missing/empty apk-aars/ only warns
	// — extension builds never touch these files, so a missing
	// AAR must not fail doctor the way a missing runtime jar
	// does (the --from-dir gate still refuses a dist without
	// one).
	if aarDir, err := d.fs.ResolveFilePath("tools", "apk-aars"); err != nil {
		checks = append(checks, doctorCheck{"Bundled AARs", "warn", "not found: tools/apk-aars/ directory is missing", "Restore tools/apk-aars/ from git."})
	} else if entries, err := os.ReadDir(aarDir); err != nil {
		checks = append(checks, doctorCheck{"Bundled AARs", "warn", "not found: cannot list tools/apk-aars/: " + err.Error(), "Restore tools/apk-aars/ from git."})
	} else {
		var aars []string
		for _, e := range entries {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".aar") {
				continue
			}
			aars = append(aars, filepath.Join(aarDir, e.Name()))
		}
		if len(aars) == 0 {
			checks = append(checks, doctorCheck{"Bundled AARs", "warn", "none found", "Restore tools/apk-aars/ from git."})
		} else {
			bad := ""
			valid := deepValidJarFiles(aars)
			for i, p := range aars {
				if isLFSpointerFile(p) {
					bad = filepath.Base(p) + " is a Git LFS pointer, not the real AAR"
					break
				}
				if !valid[i] {
					bad = filepath.Base(p) + " is not a valid jar file"
					break
				}
			}
			if bad != "" {
				checks = append(checks, doctorCheck{"Bundled AARs", "fail", bad, "Restore tools/apk-aars/ from git."})
			} else {
				checks = append(checks, doctorCheck{"Bundled AARs", "ok", fmt.Sprintf("%d AAR(s)", len(aars)), ""})
			}
		}
	}

	// Gradle launcher jar: the one file that is a Git LFS pointer in a
	// fresh clone. Maven covers sync without it, so this is a
	// warning, not a failure.
	if gradleJar, err := d.fs.ResolveFilePath("tools", services.GradleLauncherJar); err != nil {
		checks = append(checks, doctorCheck{"Gradle launcher jar", "warn", "not found", "Run `git lfs pull` to download it, or keep using Maven (the default fallback)."})
	} else if isLFSpointerFile(gradleJar) {
		checks = append(checks, doctorCheck{"Gradle launcher jar", "warn", "is a Git LFS pointer, not the real jar", "Run `git lfs pull` to download it, or keep using Maven (the default fallback)."})
	} else if !isDeepValidJarFile(gradleJar) {
		checks = append(checks, doctorCheck{"Gradle launcher jar", "warn", "is not a valid jar file", "Run `git lfs pull` to re-download it."})
	} else if info, err := os.Stat(gradleJar); err == nil {
		// B-R3: a valid zip is not a verified jar — hash-check
		// the launcher against the signed manifest like the
		// other own jars, so a tampered launcher no longer
		// passes doctor. A mismatch only warns (Maven covers
		// sync without Gradle); a missing/unsigned manifest or
		// an unlisted jar stays silent here — the manifest
		// check above already reports those.
		verified := true
		if root, ok := d.fs.ResolveLibPath(); ok {
			if verr := jarsecurity.VerifyJar(root, gradleJar); verr != nil && !errors.Is(verr, jarsecurity.ErrNoManifest) && !errors.Is(verr, jarsecurity.ErrNoManifestSignature) && !errors.Is(verr, jarsecurity.ErrNoManifestEntry) {
				checks = append(checks, doctorCheck{"Gradle launcher jar", "warn", "failed the signed-manifest hash check: " + verr.Error(), "Restore the tool tree from git."})
				verified = false
			}
		}
		if verified {
			checks = append(checks, doctorCheck{"Gradle launcher jar", "ok", fmt.Sprintf("%.1f MB launcher present", float64(info.Size())/1024/1024), ""})
		}
	} else {
		checks = append(checks, doctorCheck{"Gradle launcher jar", "ok", "launcher present", ""})
	}

	return checks
}

// xtendDriverPresent reports whether either bundled Xtend driver
// jar (versioned or unversioned) exists on disk, regardless of
// whether it verifies: it lets checkToolJars tell a missing
// driver (warn — the sync-box fallback covers it) from a
// present-but-refused one (fail).
func (d *DoctorCommand) xtendDriverPresent() bool {
	for _, name := range []string{"aixfy-xtend-compiler-" + services.XtendVersion + ".jar", "aixfy-xtend-compiler.jar"} {
		if _, err := d.fs.ResolveFilePath("compilers", "xtend-compiler", name); err == nil {
			return true
		}
	}
	return false
}

// isJarVerificationFailure reports whether err is a signed-manifest
// verification failure rather than a jar that is simply absent:
// a hash mismatch, a bad manifest signature (tampered manifest or
// a key the binary does not know), a malformed manifest, or a jar
// the manifest does not list (a planted/unlisted jar refused by
// the strict check). The no-manifest sentinels never reach here
// as errors — the resolvers warn-and-proceed on those — so they
// are deliberately not matched: a jar with no manifest to check
// against is not a verification failure.
func isJarVerificationFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, jarsecurity.ErrNoManifestEntry) {
		return true
	}
	msg := err.Error()
	for _, sub := range []string{
		"failed manifest hash check",
		"signature is INVALID",
		"manifest signature is",
		"manifest key_id",
		"is not listed in the signed tools manifest",
		"tools manifest is not valid JSON",
		"tools manifest lists no files",
	} {
		if strings.Contains(msg, sub) {
			return true
		}
	}
	return false
}

// jarResolveDetail labels a failed jar resolution honestly (C-R8):
// a jar that exists on disk but fails the signed-manifest check
// is "failed verification", not "missing" — the old blanket
// "missing: " prefix sent the user to restore a file that was
// present, when the real problem is that the file was tampered
// with or replaced. That covers a hash mismatch AND a bad
// manifest signature (D-05): a bad .sig fails in
// loadVerifiedManifest with "signature is INVALID", which the old
// hash-check-only special case missed. Anything else (not found,
// unreadable) is still "missing".
func jarResolveDetail(err error) string {
	if isJarVerificationFailure(err) {
		return "failed verification: " + err.Error()
	}
	return "missing: " + err.Error()
}

func (d *DoctorCommand) checkJarFile(name, path, fix string) doctorCheck {
	return d.checkJarFileValid(name, path, fix, isDeepValidJarFile(path))
}

// checkJarFileValid is checkJarFile with the deep validation
// already done: checkToolJars validates all its jars in parallel
// (deepValidJarFiles) and then emits the per-jar checks in order
// through this, so the output order never changes.
func (d *DoctorCommand) checkJarFileValid(name, path, fix string, valid bool) doctorCheck {
	if isLFSpointerFile(path) {
		return doctorCheck{name, "fail", filepath.Base(path) + " is a Git LFS pointer, not the real jar", "Run `git lfs pull` to download it."}
	}
	// C8R11-01: the deep check (every entry decompressed, CRC
	// verified), not the header+bounds check — a jar whose entry
	// bytes were corrupted in place passes the shallow check and
	// must fail here, so the R-22 invalid-jar filter refuses it.
	if !valid {
		return doctorCheck{name, "fail", filepath.Base(path) + " is not a valid jar file", fix}
	}
	info, err := os.Stat(path)
	size := ""
	if err == nil {
		size = fmt.Sprintf(" (%.1f KB)", float64(info.Size())/1024)
	}
	return doctorCheck{name, "ok", filepath.Base(path) + size, ""}
}

// deepValidJarFiles deep-validates every path in parallel and
// returns one bool per path, in input order. Doctor deep-checks
// ~100 jars (tool jars, 82 runtime jars, ProGuard jars, bundled
// AARs); sequential, the CRC/decompression passes cost ~8s of
// single-core time, while the checks are independent and
// read-only — parallel they track the core count (the phone has
// 8). Workers are capped at 8 so a many-core machine does not
// open a hundred jars at once. Callers scan the results in input
// order, so the first bad jar named is the same one as before.
func deepValidJarFiles(paths []string) []bool {
	out := make([]bool, len(paths))
	if len(paths) == 0 {
		return out
	}
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	if workers > len(paths) {
		workers = len(paths)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				out[i] = isDeepValidJarFile(paths[i])
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return out
}

// checkToolJarVersions probes what existence/zip-validity cannot: the
// bundled R8's real version (`R8 --version`, the same call
// checkJavaVersionR8 makes), and the presence of the desugar JDK-libs
// jar + config and — for Xtend projects — the Xtend compiler jars.
// A probe that cannot run only warns: the jar-existence checks above
// already fail on a missing jar, so an un-runnable probe must not
// double-report. The Xtend check only runs for `xtend: true`
// projects: the compiler jars arrive with `aixfy sync`, so a project
// that never uses Xtend must not fail for lacking them. No network is
// involved anywhere here — every probe runs against jars already on
// disk.
func (d *DoctorCommand) checkToolJarVersions() []doctorCheck {
	var checks []doctorCheck
	if c := d.checkR8Version(); c != nil {
		checks = append(checks, *c)
	}
	checks = append(checks, d.checkDesugarLibs()...)
	if c := d.checkXtendCompiler(); c != nil {
		checks = append(checks, *c)
	}
	return checks
}

// parseR8VersionOutput extracts the R8 version from `R8 --version`
// output: the version string and its major number, from the line
// starting with "R8 ". It scans lines instead of anchoring on the
// first line (R2-N10): the JVM may print a `Picked up ...` line
// first (JAVA_TOOL_OPTIONS), which the old prefix check on the
// whole output rejected as unexpected output even though the very
// next line was the version.
func parseR8VersionOutput(out string) (version string, major int, err error) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "R8 ") {
			continue
		}
		rest := strings.TrimPrefix(line, "R8 ")
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return "", 0, fmt.Errorf("could not parse a version from %q", strings.TrimSpace(out))
		}
		major, err := strconv.Atoi(strings.SplitN(rest, ".", 2)[0])
		if err != nil {
			return "", 0, fmt.Errorf("could not parse a version from %q", strings.TrimSpace(out))
		}
		return fields[0], major, nil
	}
	return "", 0, fmt.Errorf("unexpected `R8 --version` output: %s", strings.TrimSpace(out))
}

// checkR8Version runs the bundled d8.jar's `R8 --version` and reports
// the version it prints. A stale R8 is a warning, not a failure: it
// only breaks `java_version: 21` builds (which need R8 8.x+), while
// 11/17 builds still dex. Returns nil when the jar itself is missing
// — checkToolJars already fails on that.
func (d *DoctorCommand) checkR8Version() *doctorCheck {
	r8Jar, err := d.lib.R8Jar()
	if err != nil {
		return nil
	}
	// The probe goes through ProcessRunner's capture form, not
	// exec.Command directly: on Android `java` is the jvm-runner,
	// and the runner's argv handling lives behind that funnel.
	// Bounded (FP2-25): the default ProcessRunner timeout is 30
	// minutes, so a hung `java` used to stall doctor that long —
	// the same 10 s bound as the other version probes.
	pr := &utils.ProcessRunner{Timeout: javaVersionProbeTimeout}
	outStr, err := pr.RunOutput(d.fs.JavaExe(), []string{"-cp", r8Jar, "com.android.tools.r8.R8", "--version"}, nil)
	if err != nil {
		return &doctorCheck{"R8 version", "warn", "could not run `R8 --version`", "Make sure `java` runs — the bundled R8 version could not be verified."}
	}
	version, major, err := parseR8VersionOutput(outStr)
	if err != nil {
		return &doctorCheck{"R8 version", "warn", err.Error(), ""}
	}
	if major < 8 {
		return &doctorCheck{"R8 version", "warn", "R8 " + version + " — too old for java_version: 21 (needs R8 8.x+)", "Restore optimizers/r8/d8.jar from git (the bundled R8 9.5.33)."}
	}
	return &doctorCheck{"R8 version", "ok", "R8 " + version, ""}
}

// desugarLibsRequiredForGOOS reports whether the desugar JDK-libs
// jars are part of the install for the given GOOS: the Android
// bundle deliberately omits them (the build runs D8 with no
// --desugared-lib and nothing on the phone reads them), every
// other install ships them.
func desugarLibsRequiredForGOOS(goos string) bool {
	return goos != "android"
}

// checkDesugarLibs verifies the two files a desugar build needs: the
// desugared JDK library implementations jar and its configuration
// jar. Both ship bundled in tools/ like d8.jar; the jar also has
// a build-libs-box fallback (the same one the build uses), and the
// config jar is looked up there too — without extracting anything,
// so doctor stays read-only. A missing pair is a failure: the jars
// are part of the install, not something sync downloads per project.
func (d *DoctorCommand) checkDesugarLibs() []doctorCheck {
	if !desugarLibsRequiredForGOOS(runtime.GOOS) {
		// The Android bundle omits these jars on purpose
		// (bundle prune, 2026-12-07): nothing on the phone
		// reads them, so their absence is not a failure there.
		return []doctorCheck{{"Desugar JDK-libs jar", "ok", "not shipped in the Android bundle — desugar runs without it on-device", ""}}
	}
	name := "Desugar JDK-libs jar"
	jar, err := d.lib.DesugarJdkLibsJar()
	if err != nil {
		return []doctorCheck{{name, "fail", jarResolveDetail(err), "Restore tools/desugar_jdk_libs-2.1.5.jar from git, or run `aixfy sync`."}}
	}
	checks := []doctorCheck{d.checkJarFile(name, jar, "Restore tools/desugar_jdk_libs-2.1.5.jar from git.")}

	configName := "Desugar JDK-libs config"
	configJar, err := d.fs.ResolveFilePath("tools", "desugar_jdk_libs_configuration-2.1.5.jar")
	// D-07: the config jar is the one bundled jar doctor used to
	// check only as a valid zip — the build path hash-checks it
	// against the signed manifest (DesugarJdkLibsConfig), so a
	// tampered config jar passed doctor and was refused only at
	// build time. Verify the bundled jar here too, the same way
	// the Gradle launcher jar is verified above. Only the
	// bundled path is verified: the build-libs-box fallback is
	// Maven checksum-verified instead, outside the manifest.
	bundled := err == nil
	if err != nil {
		// Bundled jar absent: the build-libs box may still hold
		// the configuration artifact (installed without the
		// bundled jar). Scan it read-only — DesugarJdkLibsConfig
		// would extract the JSON into the build dir, and doctor
		// must not write project files.
		arts, aerr := d.lib.BuildLibArtifacts()
		if aerr == nil {
			for _, art := range arts {
				if art.Coordinate == services.DesugarJdkLibsConfigCoord {
					if j, jerr := art.ClassesJar(); jerr == nil {
						configJar = j
					}
					break
				}
			}
		}
		if configJar == "" {
			checks = append(checks, doctorCheck{configName, "fail", "missing: desugar_jdk_libs_configuration jar not found", "Restore tools/desugar_jdk_libs_configuration-2.1.5.jar from git, or run `aixfy sync`."})
			return checks
		}
	}
	configCheck := d.checkJarFile(configName, configJar, "Restore tools/desugar_jdk_libs_configuration-2.1.5.jar from git.")
	if configCheck.status == "ok" && bundled {
		// A valid zip is not a verified jar — hash-check it
		// against the signed manifest. A mismatch or a bad
		// signature fails, like the other own jars; a missing /
		// unsigned manifest or an unlisted jar stays silent
		// here — the manifest check above already reports
		// those, and the build only warns on them.
		if root, ok := d.fs.ResolveLibPath(); ok {
			if verr := jarsecurity.VerifyJar(root, configJar); verr != nil && !errors.Is(verr, jarsecurity.ErrNoManifest) && !errors.Is(verr, jarsecurity.ErrNoManifestSignature) && !errors.Is(verr, jarsecurity.ErrNoManifestEntry) {
				configCheck = doctorCheck{configName, "fail", "failed verification: " + verr.Error(), "Restore tools/desugar_jdk_libs_configuration-2.1.5.jar from git."}
			}
		}
	}
	checks = append(checks, configCheck)
	return checks
}

// checkXtendCompiler verifies the Xtend compiler for a project
// that sets `xtend: true`. The bundled AixfyXtend driver jar counts
// first; without it the jars resolve through the build-libs box
// that `aixfy sync` fills, so a missing set means sync has not run
// (or failed). Returns nil for any other project.
func (d *DoctorCommand) checkXtendCompiler() *doctorCheck {
	cfg, err := config.LoadConfig(d.fs.ConfigFile())
	if err != nil || cfg == nil || !cfg.Xtend {
		return nil
	}
	if jar, err := d.lib.AixfyXtendJar(); err == nil && jar != "" {
		return &doctorCheck{"Xtend compiler", "ok", "bundled AixfyXtend driver jar", ""}
	}
	jars, err := d.lib.XtendCompilerJars()
	if err != nil || len(jars) == 0 {
		return &doctorCheck{"Xtend compiler jars", "fail", "missing — the Xtend compiler jars are not resolved yet", "Run `aixfy sync` in this project to download them."}
	}
	return &doctorCheck{"Xtend compiler jars", "ok", fmt.Sprintf("%d jar(s)", len(jars)), ""}
}

// checkCompileSDK shows the effective compile_sdk level and the
// android.jar the build would compile against, so a project that
// pins a level (or the default) can see what it actually gets.
// An explicit level with no bundled jar only warns: the build
// would try to download that jar, but doctor never downloads
// anything itself.
func (d *DoctorCommand) checkCompileSDK() doctorCheck {
	name := "compile_sdk"
	var cfg *config.Config
	if c, err := config.LoadConfig(d.fs.ConfigFile()); err == nil {
		cfg = c
	}
	if cfg != nil && cfg.CompileSDK != 0 {
		// Android 35 was removed from the install: unlike any
		// other unbundled level, the build does NOT try to
		// download it — it fails loudly telling the author to
		// set 36. Doctor must say the same, not the generic
		// "no bundled jar (the build would download it)" warn.
		if cfg.CompileSDK == 35 {
			return doctorCheck{name, "fail", "API 35 configured, but Android 35 was removed from this install — API 36 is the cumulative superset of API 35 and the only bundled level. Set compile_sdk: 36 in aixfy.yml (or remove the compile_sdk line).", ""}
		}
		bundled := false
		for _, l := range d.lib.BundledAndroidLevels() {
			if l == int(cfg.CompileSDK) {
				bundled = true
				break
			}
		}
		if !bundled {
			return doctorCheck{name, "warn", fmt.Sprintf("API %d configured, no bundled android.jar (the build would download it)", cfg.CompileSDK), "Copy that platform's android.jar to platform/android-" + strconv.Itoa(int(cfg.CompileSDK)) + "/android.jar, or pick a bundled level."}
		}
	}
	level, jar, err := d.lib.ResolveCompileSDK(cfg)
	if err != nil {
		return doctorCheck{name, "fail", err.Error(), "Restore the tool tree from git."}
	}
	detail := fmt.Sprintf("API %d", level)
	if jar != "" {
		detail += " (" + jar + ")"
	}
	return doctorCheck{name, "ok", detail, ""}
}

// ndkNotInstalledCheck is the warn for a machine with no NDK.
// goos is a parameter (same pattern as ndkDiscoverySourceForGOOS)
// so the Android wording is unit-testable on desktop: on Android
// no NDK ships in the app and none can be installed there, but
// C/C++ compiles on-device with the bundled clang/lld toolchain
// (2026-12-17), so this warn only fires when that bundle was not
// found either -- and prebuilt .so files always pack regardless.
// The desktop sdkmanager advice cannot work on the phone, so it
// must never appear in the Android text.
func ndkNotInstalledCheck(goos string) doctorCheck {
	name := "NDK (native libraries)"
	if goos == "android" {
		return doctorCheck{name, "warn", "not installed — the bundled on-device clang/lld toolchain was not found either; prebuilt .so files still pack", "Reinstall/update the app (C/C++ compiles on-device with its bundled compiler), ship prebuilt .so files via `native.jni_libs`, or build C/C++ on desktop — do not install an NDK on the phone."}
	}
	return doctorCheck{name, "warn", "not installed — native libraries still pack, but .so files ship unstripped and C/C++ cannot compile", "Install the NDK with `sdkmanager \"ndk;30.0.16248370\"` (or Android Studio's SDK Manager) and set ANDROID_NDK_HOME to the NDK directory."}
}

// buildToolsMissingCheck is the warn for a missing aapt2. goos is
// a parameter for the same reason: on Android the find error
// already says what was checked on the phone (AIXFY_AAPT2, bundled
// build-tools, PATH) and names the honest limitation, so it is
// reused verbatim instead of the desktop sdkmanager advice, which
// cannot work on Android at all.
func buildToolsMissingCheck(goos string, err error) doctorCheck {
	name := "Android build-tools (aapt2, for aixfy apk)"
	if goos == "android" {
		return doctorCheck{name, "warn", err.Error(), "Reinstall the app — aapt2 ships inside the APK (native library + closure), so a missing one means the install is corrupt or the app is an older build."}
	}
	return doctorCheck{name, "warn", "not found — `aixfy apk` cannot run without the Android SDK build-tools (aapt2 was not found in ANDROID_HOME/ANDROID_SDK_ROOT, aixfy's bundled-SDK location (~/workspace/tools/android-sdk), ~/Android/Sdk, the Windows/macOS default SDK root, PATH, or a bundled build-tools/)", "Install them with `sdkmanager \"build-tools;36.0.0\"` (or Android Studio's SDK Manager) and set ANDROID_HOME to the SDK root, or put `aapt2` on PATH."}
}

// checkNDK reports the Android NDK, if one is found — detection
// only, never an install. The NDK is optional: only native-library
// work needs it (stripping staged .so files, and compiling C/C++
// with CMake in phase 2), so a missing NDK is a warning, not a
// failure. Discovery order is findNDKWithPath's (explicit
// ndk_path:, ANDROID_NDK_HOME, ANDROID_HOME/ANDROID_SDK_ROOT +
// ndk/<highest>, aixfy's bundled-SDK location,
// ~/.aixfy/ndk, ~/Android/Sdk/ndk/<highest>). The detail names
// the version, the directory it was found in, and whether
// llvm-strip and cmake are present in that NDK, so a directory
// containing junk never reports as a working NDK. ndk-build is
// deliberately NOT reported: aixfy builds C/C++ with CMake only
// (see native_cpp.go) and never invokes ndk-build.
func (d *DoctorCommand) checkNDK() doctorCheck {
	name := "NDK (native libraries)"
	// On-device the bundled clang/lld toolchain replaces the
	// NDK: report it instead of warning that no NDK exists.
	if tc, present, err := appNativeToolchain(); err != nil {
		return doctorCheck{"Native C/C++ compiler (bundled)", "fail", err.Error(), "Reinstall the app so the bundled clang/lld toolchain is complete."}
	} else if present {
		return doctorCheck{"Native C/C++ compiler (bundled)", "ok",
			"bundled clang/lld + sysroot at " + tc.root + " — C/C++ compiles on-device, no NDK needed", ""}
	}
	var cfg *config.Config
	if c, err := config.LoadConfig(d.fs.ConfigFile()); err == nil {
		cfg = c
	}
	// FP2-26: the project's explicit ndk_path is the first source
	// the build consults — doctor must consult it too. An explicit
	// path that is not a real NDK fails loudly here (the build
	// fails on it in compileCppNative), instead of silently
	// reporting an unrelated environment NDK as ok; and when the
	// only NDK on the machine is the configured one, doctor must
	// report it instead of warning "not installed".
	if cfg != nil && cfg.Native != nil {
		if ndkPath := strings.TrimSpace(cfg.Native.NdkPath); ndkPath != "" {
			if v, ok := ndkVersion(ndkPath); ok {
				return d.ndkCheckResult(ndkPath, v, "native.ndk_path")
			}
			return doctorCheck{name, "fail", fmt.Sprintf("native.ndk_path \"%s\" is not a usable NDK (no source.properties with Pkg.Revision) — the build fails on it", ndkPath), "Point native.ndk_path at a real NDK directory, or remove it to use the environment NDK."}
		}
	}
	dir, version := findNDK()
	if dir == "" {
		return ndkNotInstalledCheck(runtime.GOOS)
	}
	return d.ndkCheckResult(dir, version, ndkDiscoverySource(dir))
}

// ndkCheckResult is the shared tail of checkNDK: the detail names
// the version, the directory, which source it came from, and
// whether llvm-strip and cmake are present in that NDK.
func (d *DoctorCommand) ndkCheckResult(dir, version, source string) doctorCheck {
	name := "NDK (native libraries)"
	detail := fmt.Sprintf("%s (%s, from %s)", ndkReleaseName(dir, version), dir, source)
	var missing []string
	stripFound := false
	stripFromPath := false
	for _, host := range ndkHostPrebuiltDirs() {
		if fi, err := os.Stat(filepath.Join(dir, "toolchains", "llvm", "prebuilt", host, "bin", stripExeName())); err == nil && !fi.IsDir() {
			stripFound = true
			break
		}
	}
	// R2-N7: on Android and arm64 Linux there is no NDK host
	// prebuilt dir at all, so the loop above can never find a
	// strip tool — yet findStripTool falls back to a PATH strip
	// tool and the build strips fine with it. Accept a PATH
	// strip tool here too, with exactly the candidate list
	// findStripTool uses (stripPathCandidatesFor) — the plain
	// `strip` fallback is Linux/Windows-only, never macOS,
	// where Apple's Mach-O-only strip can never strip an ELF
	// .so — instead of reporting llvm-strip missing on a
	// machine where stripping works.
	if !stripFound {
		for _, name := range stripPathCandidatesFor(runtime.GOOS) {
			if _, err := exec.LookPath(name); err == nil {
				stripFound = true
				stripFromPath = true
				break
			}
		}
	}
	if !stripFound {
		missing = append(missing, "llvm-strip")
	}
	// cmake ships as its own SDK package (<sdk>/cmake/<version>/),
	// not inside the NDK directory — check the SDK next to the
	// NDK, and when the NDK is standalone (not under any SDK
	// root) the known SDK roots (see findSDKCmake).
	if findSDKCmake(dir) == "" {
		missing = append(missing, "cmake")
	}
	if len(missing) > 0 {
		return doctorCheck{name, "warn", detail + " — present but missing: " + strings.Join(missing, ", "), "Reinstall the NDK (a pruned copy may be missing tools) or install cmake with `sdkmanager \"cmake;3.22.1\"`."}
	}
	if stripFromPath {
		return doctorCheck{name, "ok", detail + " — llvm-strip (from PATH) and cmake present", ""}
	}
	return doctorCheck{name, "ok", detail + " — llvm-strip and cmake present", ""}
}

// checkBuildTools reports the Android SDK build-tools (M8R4-01):
// `aixfy apk` needs aapt2/zipalign/apksigner from them, and doctor
// used to pass fully while `apk` could not run at all — the
// build-tools lookup never probed the default SDK roots, so a
// stock Studio install's tools were invisible. The lookup is the
// same one `apk` uses (findBuildToolsBinary: ANDROID_HOME /
// ANDROID_SDK_ROOT, then aixfy's bundled-SDK location, then
// ~/Android/Sdk, then the Windows/macOS default SDK roots, then
// PATH, then a bundled build-tools/), so doctor can never pass
// this check while `apk` cannot find aapt2.
// Build-tools are optional — only `apk` (and .aidl builds, via
// the same roots) need them — so a missing toolset warns, like a
// missing NDK, instead of failing. On Android the lookup checks
// the app's bundled build-tools + PATH, the only sources that can
// ever exist on a phone.
func (d *DoctorCommand) checkBuildTools() doctorCheck {
	name := "Android build-tools (aapt2, for aixfy apk)"
	aapt2, err := findBuildToolsBinary(d.fs, "aapt2", runtime.GOOS)
	if err != nil {
		return buildToolsMissingCheck(runtime.GOOS, err)
	}
	detail := aapt2
	if v := buildToolsVersionOf(aapt2); v != "" {
		detail = fmt.Sprintf("aapt2 %s (%s)", v, aapt2)
	}
	return doctorCheck{name, "ok", detail, ""}
}

// buildToolsVersionOf returns the build-tools version directory
// (e.g. "36.0.0") a tool path sits under, or "" when the tool was
// not resolved from a <sdk>/build-tools/<version>/ tree (a PATH
// tool, or a bundled copy without a versioned parent).
func buildToolsVersionOf(tool string) string {
	if filepath.Base(filepath.Dir(filepath.Dir(tool))) != "build-tools" {
		return ""
	}
	return filepath.Base(filepath.Dir(tool))
}

// ndkDiscoverySource names where an environment-discovered NDK came
// from, in findNDK discovery order. It only labels — discovery
// itself stays in findNDKWithPathForGOOS, so a label can never
// change which NDK is found.
func ndkDiscoverySource(dir string) string {
	return ndkDiscoverySourceForGOOS(dir, runtime.GOOS)
}

// ndkDiscoverySourceForGOOS is ndkDiscoverySource parameterised by
// GOOS (same pattern as findSDKCmakeForGOOS): the Windows and
// macOS default-SDK branches only run for their GOOS, and tests
// can exercise them on Linux by passing the GOOS explicitly.
func ndkDiscoverySourceForGOOS(dir, goos string) string {
	if v := strings.TrimSpace(os.Getenv("ANDROID_NDK_HOME")); v != "" && sameDirPath(v, dir) {
		return "ANDROID_NDK_HOME"
	}
	for _, envName := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if sdkRoot := strings.TrimSpace(os.Getenv(envName)); sdkRoot != "" && isWithinDir(dir, filepath.Join(sdkRoot, "ndk")) {
			return envName + " ndk/"
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if isWithinDir(dir, filepath.Join(home, "workspace", "tools", "android-sdk", "ndk")) {
			return "aixfy's bundled SDK"
		}
		if sameDirPath(filepath.Join(home, ".aixfy", "ndk"), dir) {
			return "~/.aixfy/ndk"
		}
		if isWithinDir(dir, filepath.Join(home, "Android", "Sdk", "ndk")) {
			return "~/Android/Sdk ndk/"
		}
	}
	if goos == "windows" {
		if sdkRoot := defaultWindowsSDKRoot(); sdkRoot != "" && isWithinDir(dir, filepath.Join(sdkRoot, "ndk")) {
			return "%LOCALAPPDATA%\\Android\\Sdk ndk/"
		}
	}
	if goos == "darwin" {
		if sdkRoot := defaultDarwinSDKRoot(); sdkRoot != "" && isWithinDir(dir, filepath.Join(sdkRoot, "ndk")) {
			return "~/Library/Android/sdk ndk/"
		}
	}
	return "environment"
}

// sameDirPath reports whether two paths name the same directory
// (cleaned, so a trailing slash or `.` cannot defeat the match).
// On a case-insensitive filesystem (Windows, macOS) the
// comparison folds case, so a spelling that differs only by case
// still matches — otherwise doctor mislabels the NDK's source as
// generic "environment" instead of the SDK ndk/ dir it came from.
func sameDirPath(a, b string) bool {
	return sameDirPathFold(a, b, runtime.GOOS == "windows" || runtime.GOOS == "darwin")
}

// sameDirPathFold is sameDirPath with the fold decided by the
// caller, so the case-insensitive shape is testable on Linux.
func sameDirPathFold(a, b string, fold bool) bool {
	if fold {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// isWithinDir reports whether dir sits under parent (or is parent
// itself): a string-prefix check would mistake /sdk/ndk2 for a
// child of /sdk/ndk, so the parent is matched with its separator.
// On a case-insensitive filesystem the comparison folds case,
// like pathInsideDirFold does.
func isWithinDir(dir, parent string) bool {
	return isWithinDirFold(dir, parent, runtime.GOOS == "windows" || runtime.GOOS == "darwin")
}

// isWithinDirFold is isWithinDir with the fold decided by the
// caller, so the case-insensitive shape is testable on Linux.
func isWithinDirFold(dir, parent string, fold bool) bool {
	return pathInsideDirFold(parent, dir, fold)
}

// ndkReleaseName reads the human NDK release name (e.g. "r28c")
// from source.properties (Pkg.ReleaseName), falling back to the
// numeric revision when the release name is absent.
func ndkReleaseName(dir, version string) string {
	data, err := os.ReadFile(filepath.Join(dir, "source.properties"))
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "Pkg.ReleaseName") {
				if _, v, ok := strings.Cut(line, "="); ok {
					if v = strings.TrimSpace(v); v != "" {
						return v
					}
				}
			}
		}
	}
	return version
}

// findSDKCmake looks for a cmake binary in the SDK's cmake/
// directory next to an NDK install (<sdk>/cmake/<version>/bin/),
// highest version first. The cmake tool is per-OS named "cmake"
// on Unix and "cmake.exe" on Windows.
//
// B-P2-9 (decision): the SDK root used to be derived as
// Dir(Dir(ndkDir)) — correct only when the NDK sits at
// <sdk>/ndk/<version>. A standalone NDK (~/.aixfy/ndk, or a bare
// ANDROID_NDK_HOME) is not under any SDK root, so that derivation
// searched a wrong directory and cmake was reported missing even
// though the SDK next door ships it. The fix searches the known
// SDK roots when the NDK's own SDK has no cmake package — the
// same roots NDK discovery itself probes (see knownSDKRoots) —
// with the NDK's own SDK still first, so an SDK-bundled NDK
// keeps using its own SDK's cmake, never another SDK's. The NDK
// discovery order itself is NOT changed (reviewer B's note).
// The alternative — looking for cmake bundled next to the NDK —
// was rejected: no standard layout ships one there (a standalone
// NDK zip contains only the NDK; sdkmanager installs cmake as a
// sibling package under the SDK root), so probing
// <parent-of-ndk>/cmake would invent a layout nobody ships.
func findSDKCmake(ndkDir string) string {
	return findSDKCmakeForGOOS(ndkDir, runtime.GOOS)
}

// findSDKCmakeForGOOS is findSDKCmake parameterised by GOOS (same
// pattern as findNDKWithPathForGOOS): the Windows default-SDK
// probe only runs when goos is "windows", and tests can exercise
// it on Linux by passing "windows".
func findSDKCmakeForGOOS(ndkDir, goos string) string {
	seen := make(map[string]bool)
	// 1. The SDK the NDK itself sits under (<sdk>/ndk/<version>
	// -> <sdk>/cmake) — the common case, and it wins over any
	// other SDK on the machine.
	if root := filepath.Dir(filepath.Dir(ndkDir)); !seen[root] {
		seen[root] = true
		if cmake := findSDKCmakeIn(root); cmake != "" {
			return cmake
		}
	}
	// 2. The known SDK roots, in NDK-discovery order. A
	// standalone NDK's cmake lives in one of these.
	for _, root := range knownSDKRoots(goos) {
		if seen[root] {
			continue
		}
		seen[root] = true
		if cmake := findSDKCmakeIn(root); cmake != "" {
			return cmake
		}
	}
	return ""
}

// findSDKCmakeIn looks for a cmake binary in one SDK root's
// cmake/ directory (<root>/cmake/<version>/bin/), highest
// version first. "" when the root has no cmake package.
func findSDKCmakeIn(sdkRoot string) string {
	cmakeRoot := filepath.Join(sdkRoot, "cmake")
	entries, err := os.ReadDir(cmakeRoot)
	if err != nil {
		return ""
	}
	var versions []string
	for _, e := range entries {
		// R2-N6: a symlinked version directory counts too —
		// e.IsDir() is false for a symlink-to-dir (see
		// isDirOrSymlinkToDir).
		if isDirOrSymlinkToDir(filepath.Join(cmakeRoot, e.Name()), e) {
			versions = append(versions, e.Name())
		}
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareBuildToolsVersion(versions[i], versions[j]) > 0
	})
	for _, v := range versions {
		candidate := filepath.Join(cmakeRoot, v, "bin", exeNameFor("cmake"))
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	return ""
}

// knownSDKRoots lists the SDK roots NDK discovery itself probes
// (findNDKWithPathForGOOS), in the same order: ANDROID_HOME /
// ANDROID_SDK_ROOT, aixfy's bundled-SDK location, the Android
// Studio default, and on Windows only %LOCALAPPDATA%\Android\Sdk
// and on macOS only ~/Library/Android/sdk.
// The NDK-only locations are deliberately absent: ~/.aixfy/ndk is
// a bare NDK directory, not an SDK root — it has no cmake/
// sibling to find.
func knownSDKRoots(goos string) []string {
	var roots []string
	for _, envName := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if sdkRoot := strings.TrimSpace(os.Getenv(envName)); sdkRoot != "" {
			roots = append(roots, sdkRoot)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(home, "workspace", "tools", "android-sdk"))
		roots = append(roots, filepath.Join(home, "Android", "Sdk"))
	}
	if goos == "windows" {
		if sdkRoot := defaultWindowsSDKRoot(); sdkRoot != "" {
			roots = append(roots, sdkRoot)
		}
	}
	if goos == "darwin" {
		if sdkRoot := defaultDarwinSDKRoot(); sdkRoot != "" {
			roots = append(roots, sdkRoot)
		}
	}
	return roots
}

// checkConfig validates the project config when run inside a project.
func (d *DoctorCommand) checkConfig() doctorCheck {
	cfgFile := d.fs.ConfigFile()
	if _, err := os.Stat(cfgFile); os.IsNotExist(err) {
		return doctorCheck{"Project config (aixfy.yml)", "ok", "no aixfy.yml here — toolchain checks only", ""}
	}
	// LoadConfig is strict now: unknown keys, a bad min_sdk or an
	// unknown resolver all fail here instead of being silently
	// accepted and reported as "valid".
	cfg, err := config.LoadConfig(cfgFile)
	if err != nil {
		return doctorCheck{"Project config (aixfy.yml)", "fail", "invalid: " + err.Error(), "Fix aixfy.yml — check for typos in key names, a min_sdk in 1-37, a compile_sdk of 0 (default) or in 1-37 and at least min_sdk, and resolver gradle or maven."}
	}
	detail := "valid"
	if cfg.Version != "" {
		detail = "valid (version " + cfg.Version + ")"
	}
	return doctorCheck{"Project config (aixfy.yml)", "ok", detail, ""}
}

// checkEditorFiles verifies the editor files in the current project dir
// still point at jars that exist on disk, and that the editor file sets
// are complete. Outside a project it stays quiet (ok) — there is
// nothing to check and no editor files to generate — but the detail
// says so plainly instead of printing a bare tick. Inside a project,
// zero editor files is a warning, not a pass: the check examined
// nothing, so a green tick would claim files that do not exist were
// verified (C-R9). A set that is only partly present (e.g. .idea
// without misc.xml, or .vscode without the snippets file) is a
// warning: the missing files mean an editor import is incomplete
// or stale. No network, no builds, no dependency resolution.
func (d *DoctorCommand) checkEditorFiles() doctorCheck {
	name := "Editor files (.idea, .classpath, .vscode)"

	files := 0
	var problems []string

	// VS Code set: settings, extensions, snippets, workspace.json.
	vscodeDir := filepath.Join(d.fs.Cwd, ".vscode")
	settingsPath := filepath.Join(vscodeDir, "settings.json")
	snippetsPath := filepath.Join(vscodeDir, "aixfy.code-snippets")
	extensionsPath := filepath.Join(vscodeDir, "extensions.json")
	workspacePath := filepath.Join(d.fs.Cwd, "workspace.json")
	vscodePresent := false
	for _, p := range []string{settingsPath, snippetsPath, extensionsPath, workspacePath} {
		if _, err := os.Stat(p); err == nil {
			files++
			vscodePresent = true
		}
	}
	if vscodePresent {
		if _, err := os.Stat(settingsPath); err != nil {
			problems = append(problems, "missing .vscode/settings.json (other VS Code files present)")
		} else if data, err := os.ReadFile(settingsPath); err == nil {
			// R2-N11: settings.json is JSONC in VS Code (comments
			// and trailing commas are accepted), so validate the
			// stripped form — a commented file used to be flagged
			// "not valid JSON" although VS Code reads it fine.
			stripped := stripJSONC(data)
			if !json.Valid(stripped) {
				problems = append(problems, ".vscode/settings.json is not valid JSON (comments and trailing commas are allowed)")
			} else {
				problems = append(problems, d.missingVSCodeLibs(stripped)...)
			}
		}
		if _, err := os.Stat(snippetsPath); err != nil {
			problems = append(problems, "missing .vscode/aixfy.code-snippets (other VS Code files present)")
		}
		if _, err := os.Stat(extensionsPath); err != nil {
			problems = append(problems, "missing .vscode/extensions.json (other VS Code files present)")
		}
		if _, err := os.Stat(workspacePath); err != nil {
			problems = append(problems, "missing workspace.json (other VS Code files present)")
		} else if data, err := os.ReadFile(workspacePath); err == nil {
			problems = append(problems, d.missingKotlinWorkspace(data)...)
		}
	}

	// Eclipse set: .project + .classpath.
	classpathPath := filepath.Join(d.fs.Cwd, ".classpath")
	projectPath := filepath.Join(d.fs.Cwd, ".project")
	eclipsePresent := false
	for _, p := range []string{classpathPath, projectPath} {
		if _, err := os.Stat(p); err == nil {
			files++
			eclipsePresent = true
		}
	}
	if eclipsePresent {
		if _, err := os.Stat(classpathPath); err != nil {
			problems = append(problems, "missing .classpath (other Eclipse files present)")
		} else {
			problems = append(problems, d.missingEclipseLibs(classpathPath)...)
		}
		if _, err := os.Stat(projectPath); err != nil {
			problems = append(problems, "missing .project (other Eclipse files present)")
		}
	}

	// IntelliJ set: .idea/misc.xml, modules.xml, *.iml,
	// libraries/local-deps.xml, libraries/provided-deps.xml and the
	// per-dependency library files.
	ideaDir := filepath.Join(d.fs.Cwd, ".idea")
	ideaPresent := false
	if _, err := os.Stat(ideaDir); err == nil {
		ideaPresent = true
		libsDir := filepath.Join(ideaDir, "libraries")
		libFiles, _ := filepath.Glob(filepath.Join(libsDir, "*.xml"))
		files += len(libFiles)
		for _, p := range []string{
			filepath.Join(ideaDir, "misc.xml"),
			filepath.Join(ideaDir, "modules.xml"),
			filepath.Join(libsDir, "local-deps.xml"),
			filepath.Join(libsDir, "provided-deps.xml"),
		} {
			if _, err := os.Stat(p); err == nil {
				files++
			} else {
				problems = append(problems, "missing "+filepath.ToSlash(mustRel(d.fs.Cwd, p))+" (.idea present)")
			}
		}
		imlFiles, _ := filepath.Glob(filepath.Join(ideaDir, "*.iml"))
		files += len(imlFiles)
		if len(imlFiles) == 0 {
			problems = append(problems, "missing .idea/*.iml (.idea present)")
		}
		for _, f := range libFiles {
			problems = append(problems, d.missingIdeaLibs(f)...)
		}
	}

	// Annotation-processing wiring (B-R4): the .factorypath +
	// APT prefs and the Aixfy profile in .idea/compiler.xml are
	// the files that actually point the editors at the
	// category-check jar, and nothing above looks at them.
	problems = append(problems, d.checkAptWiring(&files)...)

	if files == 0 {
		if ideaPresent {
			// .idea exists but holds no editor files at all: the
			// set is incomplete, not fine — the old code returned
			// ok here and hid the empty directory.
			return doctorCheck{name, "warn", "empty .idea directory (no editor files inside)", "Run `aixfy ide` to regenerate the editor files."}
		}
		// C-R9: zero files checked must not report a pass
		// identical to a real one. In a project the missing set
		// is worth flagging (editor files are generated, not
		// optional, once a project exists); outside a project
		// there is nothing to generate, so the check stays ok —
		// but the detail says nothing was checked.
		if _, err := os.Stat(d.fs.ConfigFile()); err == nil {
			return doctorCheck{name, "warn", "no editor files in this project — nothing was checked", "Run `aixfy ide` to generate them."}
		}
		return doctorCheck{name, "ok", "no editor files in this directory — nothing to check", ""}
	}

	if len(problems) == 0 {
		return doctorCheck{name, "ok", fmt.Sprintf("%d file(s) checked, all paths exist", files), ""}
	}
	shown := problems
	if len(shown) > 3 {
		shown = shown[:3]
	}
	detail := fmt.Sprintf("%d problem(s): %s", len(problems), strings.Join(shown, ", "))
	if len(problems) > 3 {
		detail += fmt.Sprintf(" (+%d more)", len(problems)-3)
	}
	return doctorCheck{name, "warn", detail, "Run `aixfy ide` to regenerate the editor files."}
}

// checkAptWiring inspects the annotation-processing wiring that
// points the editors at the category-check jar: .factorypath +
// APT prefs (Eclipse, and VS Code through JDT LS) and the Aixfy
// profile in .idea/compiler.xml (IntelliJ). A wiring file that
// points at a jar that no longer exists, or is malformed, means
// the editor silently stops flagging wrong categories (or keeps
// running a refused jar) — and nothing else in doctor looks at
// these files. It returns problem strings; files counts the
// wiring files actually present, so the "N file(s) checked" line
// stays honest. A missing wiring file is only a problem when the
// rest of that editor's set is present: the files are written
// whenever the check jar resolves, so an Eclipse project without
// a .factorypath lost it, and an .idea without compiler.xml lost
// that — while a project with no editor files at all stays quiet.
func (d *DoctorCommand) checkAptWiring(files *int) []string {
	var problems []string

	// Eclipse side: .factorypath + APT prefs. A leftover
	// .factorypath is checked even without .classpath/.project
	// (a VS Code-only project can carry one — see B-R1), but a
	// missing one only matters when the Eclipse set is present.
	fpPath := filepath.Join(d.fs.Cwd, ".factorypath")
	prefsPath := filepath.Join(d.fs.Cwd, ".settings", "org.eclipse.jdt.apt.core.prefs")
	_, cpErr := os.Stat(filepath.Join(d.fs.Cwd, ".classpath"))
	_, projErr := os.Stat(filepath.Join(d.fs.Cwd, ".project"))
	eclipsePresent := cpErr == nil || projErr == nil
	if _, err := os.Stat(fpPath); err == nil {
		*files++
		problems = append(problems, d.checkFactorypathEntries(fpPath)...)
		// The APT prefs enable the processing .factorypath
		// lists: without them Eclipse never runs the check.
		if _, err := os.Stat(prefsPath); err == nil {
			*files++
			problems = append(problems, d.checkAptPrefs(prefsPath)...)
		} else {
			problems = append(problems, "missing .settings/org.eclipse.jdt.apt.core.prefs (.factorypath present)")
		}
	} else if eclipsePresent {
		problems = append(problems, "missing .factorypath (other Eclipse files present)")
	}

	// IntelliJ side: .idea/compiler.xml, Aixfy profile.
	ideaDir := filepath.Join(d.fs.Cwd, ".idea")
	if _, err := os.Stat(ideaDir); err != nil {
		return problems
	}
	cxPath := filepath.Join(ideaDir, "compiler.xml")
	if _, err := os.Stat(cxPath); err == nil {
		*files++
		problems = append(problems, d.checkCompilerXmlEntries(cxPath)...)
	} else {
		problems = append(problems, "missing .idea/compiler.xml (.idea present)")
	}
	return problems
}

// checkFactorypathEntries validates a .factorypath that exists:
// it must be well-formed XML with a <factorypath> root, and every
// category-check entry in it must point at a jar that is still on
// disk. Other processors' entries are the author's business and
// are not checked. The match here is by file name, not the
// tools/ suffix the merge uses: this check is not deciding
// ownership, it is reporting broken paths, and a same-named jar
// pointing nowhere is broken wiring whoever owns it.
func (d *DoctorCommand) checkFactorypathEntries(fpPath string) []string {
	data, err := os.ReadFile(fpPath)
	if err != nil {
		return []string{".factorypath could not be read: " + err.Error()}
	}
	root, err := parseXMLTree(data)
	if err != nil {
		return []string{".factorypath is not well-formed XML: " + err.Error()}
	}
	if root.name != "factorypath" {
		return []string{".factorypath root element is <" + root.name + ">, not <factorypath>"}
	}
	var problems []string
	for _, c := range root.children {
		if c.name != "factorypathentry" || filepath.Base(c.attr("id")) != "aixfy-category-check.jar" {
			continue
		}
		if !d.aptEntryExists(c.attr("id")) {
			problems = append(problems, ".factorypath points at a missing category-check jar "+c.attr("id"))
		}
	}
	return problems
}

// checkAptPrefs validates the APT prefs that exist: annotation
// processing must actually be on, or the .factorypath wiring
// above never runs. Only the switch is checked — the other owned
// keys (generated-source dir, reconcile) are merge details, and
// a hand-changed dir is the author's choice.
func (d *DoctorCommand) checkAptPrefs(prefsPath string) []string {
	data, err := os.ReadFile(prefsPath)
	if err != nil {
		return []string{".settings/org.eclipse.jdt.apt.core.prefs could not be read: " + err.Error()}
	}
	for _, line := range strings.Split(string(data), "\n") {
		if eq := strings.Index(line, "="); eq > 0 {
			if strings.TrimSpace(line[:eq]) == "org.eclipse.jdt.apt.aptEnabled" {
				if strings.TrimSpace(line[eq+1:]) != "true" {
					return []string{"annotation processing is off in .settings/org.eclipse.jdt.apt.core.prefs (org.eclipse.jdt.apt.aptEnabled is not true)"}
				}
				return nil
			}
		}
	}
	return []string{"annotation processing is off in .settings/org.eclipse.jdt.apt.core.prefs (org.eclipse.jdt.apt.aptEnabled is not set)"}
}

// checkCompilerXmlEntries validates an existing
// .idea/compiler.xml's Aixfy profile: the profile must exist, and
// its category-check entry must point at a jar that is still on
// disk. Other profiles and processors are IntelliJ's and the
// author's business and are not checked. Like
// checkFactorypathEntries this matches the check jar by file
// name: a same-named entry pointing nowhere is broken wiring
// whoever owns it.
func (d *DoctorCommand) checkCompilerXmlEntries(cxPath string) []string {
	data, err := os.ReadFile(cxPath)
	if err != nil {
		return []string{".idea/compiler.xml could not be read: " + err.Error()}
	}
	root, err := parseXMLTree(data)
	if err != nil {
		return []string{".idea/compiler.xml is not well-formed XML: " + err.Error()}
	}
	if root.name != "project" {
		return []string{".idea/compiler.xml root element is <" + root.name + ">, not <project>"}
	}
	comp := root.findChild("component", "name", "CompilerConfiguration")
	if comp == nil {
		return []string{".idea/compiler.xml has no CompilerConfiguration component (the Aixfy annotation-processing profile is missing)"}
	}
	ap := comp.findChild("annotationProcessing", "", "")
	if ap == nil {
		return []string{".idea/compiler.xml has no annotationProcessing section (the Aixfy annotation-processing profile is missing)"}
	}
	prof := ap.findChild("profile", "name", aptProfileName)
	if prof == nil {
		return []string{".idea/compiler.xml has no Aixfy annotation-processing profile"}
	}
	pp := prof.findChild("processorPath", "", "")
	if pp == nil {
		return []string{".idea/compiler.xml Aixfy profile has no processor path"}
	}
	var problems []string
	found := false
	for _, c := range pp.children {
		if c.name != "entry" || filepath.Base(c.attr("name")) != "aixfy-category-check.jar" {
			continue
		}
		found = true
		if !d.aptEntryExists(c.attr("name")) {
			problems = append(problems, ".idea/compiler.xml Aixfy profile points at a missing category-check jar "+c.attr("name"))
		}
	}
	if !found {
		problems = append(problems, ".idea/compiler.xml Aixfy profile points at no category-check jar")
	}
	return problems
}

// aptEntryExists reports whether an editor-file entry path points
// at a file on disk. Entries are absolute as the tool writes
// them; a relative one resolves against the project directory.
func (d *DoctorCommand) aptEntryExists(path string) bool {
	if path == "" {
		return false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(d.fs.Cwd, path)
	}
	_, err := os.Stat(path)
	return err == nil
}

// mustRel returns path relative to base, or path itself when that fails.
func mustRel(base, path string) string {
	if rel, err := filepath.Rel(base, path); err == nil {
		return rel
	}
	return path
}

// stripJSONC removes the JSONC extras VS Code allows in
// settings.json — // and /* */ comments and trailing commas — so
// doctor validates the file the way VS Code reads it (R2-N11).
// String literals are left untouched: a "//" inside a string is
// content, not a comment. Two passes, both string-aware: first
// the comments, then a comma that is followed (past whitespace)
// only by } or ]. A file that is not even valid JSONC still fails
// json.Valid / json.Unmarshal afterwards instead of passing.
func stripJSONC(data []byte) []byte {
	// Pass 1: strip comments.
	out := make([]byte, 0, len(data))
	inString := false
	escaped := false
	for i := 0; i < len(data); {
		c := data[i]
		if inString {
			out = append(out, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			i++
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			i++
			continue
		}
		if c == '/' && i+1 < len(data) && data[i+1] == '/' {
			for i < len(data) && data[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(data) && data[i+1] == '*' {
			i += 2
			for i+1 < len(data) && !(data[i] == '*' && data[i+1] == '/') {
				i++
			}
			if i+1 < len(data) {
				i += 2
			} else {
				i = len(data)
			}
			continue
		}
		out = append(out, c)
		i++
	}
	// Pass 2: drop trailing commas.
	out2 := make([]byte, 0, len(out))
	inString = false
	escaped = false
	for i := 0; i < len(out); i++ {
		c := out[i]
		if inString {
			out2 = append(out2, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out2 = append(out2, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\n' || out[j] == '\r') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		out2 = append(out2, c)
	}
	return out2
}

// missingVSCodeLibs returns the entries in
// java.project.referencedLibraries.include, the sources-map values,
// and the java.configuration.runtimes paths in settings.json that do
// not exist on disk. Glob entries count as missing when they match
// nothing. Unparseable settings are reported by the caller (they are
// not silently skipped here — a nil return means "nothing missing",
// which the caller only uses after a json.Valid check).
func (d *DoctorCommand) missingVSCodeLibs(data []byte) []string {
	var settings map[string]any
	if err := json.Unmarshal(stripJSONC(data), &settings); err != nil {
		return []string{".vscode/settings.json is not valid JSON (comments and trailing commas are allowed)"}
	}
	var missing []string
	resolve := func(p string) string {
		p = strings.ReplaceAll(p, "${workspaceFolder}", d.fs.Cwd)
		if !filepath.IsAbs(p) {
			p = filepath.Join(d.fs.Cwd, p)
		}
		return p
	}
	check := func(p string) {
		if p == "" {
			return
		}
		if strings.ContainsAny(p, "*?[") {
			matches, _ := filepath.Glob(resolve(p))
			if len(matches) == 0 {
				missing = append(missing, p)
			}
			return
		}
		if _, err := os.Stat(resolve(p)); err != nil {
			missing = append(missing, p)
		}
	}
	switch libs := settings["java.project.referencedLibraries"].(type) {
	case map[string]any:
		if includes, ok := libs["include"].([]any); ok {
			for _, inc := range includes {
				if p, ok := inc.(string); ok {
					check(p)
				}
			}
		}
		// Sources jars are attached, not listed — but a stale
		// sources-map value still breaks hover/Javadoc, so check it.
		if sources, ok := libs["sources"].(map[string]any); ok {
			for _, src := range sources {
				if p, ok := src.(string); ok {
					check(p)
				}
			}
		}
	case []any:
		for _, inc := range libs {
			if p, ok := inc.(string); ok {
				check(p)
			}
		}
	}
	// The runtimes path must be a real JDK directory, or JDT LS
	// starts with no runtime and completion silently degrades.
	if runtimes, ok := settings["java.configuration.runtimes"].([]any); ok {
		for _, rt := range runtimes {
			if m, ok := rt.(map[string]any); ok {
				if p, ok := m["path"].(string); ok {
					check(p)
				}
			}
		}
	}
	return missing
}

// missingKotlinWorkspace returns the library roots, content roots and
// SDK home paths in workspace.json that do not exist on disk, plus a
// report when the file is not valid JSON or not the expected shape.
func (d *DoctorCommand) missingKotlinWorkspace(data []byte) []string {
	var ws map[string]any
	if err := json.Unmarshal(data, &ws); err != nil {
		return []string{"workspace.json is not valid JSON"}
	}
	var missing []string
	resolve := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(d.fs.Cwd, p)
		}
		return p
	}
	check := func(p string) {
		if p == "" {
			return
		}
		if _, err := os.Stat(resolve(p)); err != nil {
			missing = append(missing, p)
		}
	}
	if libs, ok := ws["libraries"].([]any); ok {
		for _, l := range libs {
			lm, ok := l.(map[string]any)
			if !ok {
				continue
			}
			if roots, ok := lm["roots"].([]any); ok {
				for _, r := range roots {
					if rm, ok := r.(map[string]any); ok {
						if p, ok := rm["path"].(string); ok {
							check(p)
						}
					}
				}
			}
		}
	}
	if mods, ok := ws["modules"].([]any); ok {
		for _, m := range mods {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			if crs, ok := mm["contentRoots"].([]any); ok {
				for _, cr := range crs {
					if crm, ok := cr.(map[string]any); ok {
						if p, ok := crm["path"].(string); ok {
							check(p)
						}
						if srs, ok := crm["sourceRoots"].([]any); ok {
							for _, sr := range srs {
								if srm, ok := sr.(map[string]any); ok {
									if p, ok := srm["path"].(string); ok {
										check(p)
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if sdks, ok := ws["sdks"].([]any); ok {
		for _, s := range sdks {
			if sm, ok := s.(map[string]any); ok {
				if p, ok := sm["homePath"].(string); ok {
					check(p)
				}
			}
		}
	}
	return missing
}

// missingEclipseLibs returns the kind="lib" paths — and their
// sourcepath attributes — in .classpath that do not exist on disk. A
// missing .classpath is not an error — the project simply has no
// Eclipse files.
func (d *DoctorCommand) missingEclipseLibs(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var missing []string
	dec := xml.NewDecoder(f)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "classpathentry" {
			continue
		}
		kind, p, src := "", "", ""
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "kind":
				kind = a.Value
			case "path":
				p = a.Value
			case "sourcepath":
				src = a.Value
			}
		}
		if kind != "lib" || p == "" {
			continue
		}
		for _, q := range []string{p, src} {
			if q == "" {
				continue
			}
			if !filepath.IsAbs(q) {
				q = filepath.Join(d.fs.Cwd, q)
			}
			if _, err := os.Stat(q); err != nil {
				missing = append(missing, q)
			}
		}
	}
	return missing
}

// missingIdeaLibs returns the jar:// and file:// root paths in one
// .idea/libraries/*.xml file that do not exist on disk. jar:// roots
// are jars; file:// roots are directories (local-deps.xml points at
// deps/) or files. A missing library file is not an error — the
// project simply has no IntelliJ files.
func (d *DoctorCommand) missingIdeaLibs(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var missing []string
	dec := xml.NewDecoder(f)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		for _, a := range se.Attr {
			if a.Name.Local != "url" {
				continue
			}
			p := d.ideaURLToPath(a.Value)
			if p == "" {
				continue
			}
			if _, err := os.Stat(p); err != nil {
				missing = append(missing, p)
			}
		}
	}
	return missing
}

// ideaURLToPath converts an IntelliJ library-root URL (jar:// or
// file://) to a filesystem path. Percent-escapes are decoded
// (B-P2-23: a project under a directory with a space writes
// file://.../My%20Libs, and stat'ing the raw %20 spelling reported
// every library missing), jar:// URLs are truncated at "!/",
// $PROJECT_DIR$ is expanded, and on Windows a file:///C:/... URL
// maps to C:/... (the slash before the drive letter is URL syntax,
// not part of the path). An unrecognised URL returns "".
func (d *DoctorCommand) ideaURLToPath(raw string) string {
	var p string
	switch {
	case strings.HasPrefix(raw, "jar://"):
		p = strings.TrimPrefix(raw, "jar://")
		if i := strings.Index(p, "!/"); i >= 0 {
			p = p[:i]
		}
	case strings.HasPrefix(raw, "file://"):
		p = strings.TrimPrefix(raw, "file://")
	default:
		return ""
	}
	if decoded, err := url.PathUnescape(p); err == nil {
		p = decoded
	}
	p = strings.ReplaceAll(p, "$PROJECT_DIR$", d.fs.Cwd)
	p = filepath.FromSlash(p)
	if runtime.GOOS == "windows" {
		p = stripWindowsDriveSlash(p)
	}
	return p
}

// stripWindowsDriveSlash maps a file:///C:/... URL remainder to the
// Windows path C:/...: the leading slash before the drive letter is
// URL syntax, not part of the path.
func stripWindowsDriveSlash(p string) string {
	if len(p) >= 3 && p[0] == '/' && ((p[1] >= 'A' && p[1] <= 'Z') || (p[1] >= 'a' && p[1] <= 'z')) && p[2] == ':' {
		return p[1:]
	}
	return p
}

// gradleLauncherNeedsLFS reports whether downloading the Gradle
// launcher jar would need Git LFS: the jar is missing, an LFS
// pointer, or not a valid jar. With a good jar already present,
// Git LFS is irrelevant to this install.
func (d *DoctorCommand) gradleLauncherNeedsLFS() bool {
	gradleJar, err := d.fs.ResolveFilePath("tools", services.GradleLauncherJar)
	if err != nil {
		return true
	}
	return isLFSpointerFile(gradleJar) || !isValidJarFile(gradleJar)
}

// checkGitLFS only matters when a jar is an LFS pointer, but it is cheap to
// report up front so the fix is obvious.
func (d *DoctorCommand) checkGitLFS(needsLFS bool) doctorCheck {
	// The launcher jar is already here and valid: nothing would
	// ever need `git lfs pull`, so a missing git-lfs is not a
	// problem and must not warn (it used to, on every run).
	if !needsLFS {
		if _, err := exec.LookPath("git-lfs"); err == nil {
			return doctorCheck{"Git LFS", "ok", "installed", ""}
		}
		if err := exec.Command("git", "lfs", "version").Run(); err == nil {
			return doctorCheck{"Git LFS", "ok", "installed", ""}
		}
		return doctorCheck{"Git LFS", "ok", "not needed — Gradle launcher jar is present", ""}
	}
	if _, err := exec.LookPath("git"); err != nil {
		return doctorCheck{"Git", "warn", "not found on PATH", "Install Git to use `git lfs pull` for the Gradle launcher jar."}
	}
	if _, err := exec.LookPath("git-lfs"); err != nil {
		if err := exec.Command("git", "lfs", "version").Run(); err != nil {
			return doctorCheck{"Git LFS", "warn", "not installed", "Install Git LFS (https://git-lfs.com/) so `git lfs pull` can download the Gradle launcher jar."}
		}
	}
	return doctorCheck{"Git LFS", "ok", "installed", ""}
}

// checkNetwork probes the two hosts a build needs. Offline is not fatal —
// cached dependencies still build — so this is a warning at most.
func (d *DoctorCommand) checkNetwork() doctorCheck {
	client := &http.Client{Timeout: 5 * time.Second}
	// Probe both hosts concurrently: two sequential 5s HEADs made
	// doctor take 10s on a dead network.
	type probe struct {
		name string
		ok   bool
	}
	ch := make(chan probe, 2)
	go func() { ch <- probe{"maven", urlReachable(client, "https://repo.maven.apache.org/maven2/")} }()
	go func() { ch <- probe{"github", urlReachable(client, "https://api.github.com/")} }()
	mavenOK, githubOK := false, false
	for i := 0; i < 2; i++ {
		if p := <-ch; p.name == "maven" {
			mavenOK = p.ok
		} else {
			githubOK = p.ok
		}
	}
	switch {
	case mavenOK && githubOK:
		return doctorCheck{"Network (Maven Central, GitHub)", "ok", "reachable", ""}
	case !mavenOK && !githubOK:
		return doctorCheck{"Network (Maven Central, GitHub)", "warn", "unreachable", "Dependency sync and `aixfy upgrade` need network. Builds with cached dependencies still work."}
	case !mavenOK:
		return doctorCheck{"Network (Maven Central, GitHub)", "warn", "Maven Central unreachable", "Dependency sync needs Maven Central. Builds with cached dependencies still work."}
	default:
		return doctorCheck{"Network (Maven Central, GitHub)", "warn", "GitHub unreachable", "`aixfy upgrade` needs GitHub. Builds still work."}
	}
}

func urlReachable(client *http.Client, url string) bool {
	resp, err := client.Head(url)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 500
}

// checkWritable makes sure the current directory can hold build output.
func (d *DoctorCommand) checkWritable() doctorCheck {
	tmp, err := os.CreateTemp(d.fs.Cwd, ".aixfy-doctor-*")
	if err != nil {
		return doctorCheck{"Working directory writable", "fail", "cannot create files here: " + err.Error(), "Check the folder permissions."}
	}
	tmp.Close()
	os.Remove(tmp.Name())
	return doctorCheck{"Working directory writable", "ok", "", ""}
}
