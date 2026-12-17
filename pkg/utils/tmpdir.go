package utils

import (
	"os"
	"path/filepath"
	"strings"
)

// Temp-dir sanitising for child processes (phone bug 2026-12-17).
//
// The bundled Termux OpenJDK has its default java.io.tmpdir compiled
// in as /data/data/com.termux/files/usr/tmp. Inside the Aixfy app
// that path belongs to a different app (or does not exist at all),
// so any JVM that reaches for a temp file without an explicit
// -Djava.io.tmpdir — embedded Gradle resolution was the one that
// died on the phone, with "java.io.tmpdir is set to a directory
// that doesn't exist" — fails, and any native child (clang, aapt2)
// handed a bad inherited TMPDIR fails the same way. The app shell
// does hand the CLI a TMPDIR under its own prefix, but that chain
// has proven unreliable (see compilerTempDir in pkg/commands), and
// a stale/foreign TMPDIR must never be passed through as-is.
//
// The rule, applied here in the one funnel every child spawn goes
// through (ProcessRunner), plus the daemon/direct spawns that call
// SanitizeTmpEnv themselves:
//
//   - A TMPDIR that exists (created if needed) and is writable is
//     kept exactly as inherited.
//   - A TMPDIR that is missing, not a directory, uncreatable or
//     unwritable is REPLACED with an app-owned temp dir
//     (<AIXFY_HOME>/temp, else <HOME>/temp in the app environment,
//     else /tmp, else <HOME>/.aixfy/temp), created and probe-written
//     before the child starts. TEMP/TMP get the same treatment when
//     present and bad (Windows JVMs read TEMP, not TMPDIR).
//   - In the app environment (AIXFY_TERMUX_ENV=1) an unset TMPDIR
//     is set to that app-owned dir: the JVM default there is the
//     compiled-in Termux path, never usable. On desktop an unset
//     TMPDIR stays unset (the OS default is fine).
//   - A child JVM in the app environment, or one whose TMPDIR had
//     to be replaced, also gets an explicit -Djava.io.tmpdir pin
//     (jvmTmpdirArgs), so it does not depend on the env chain
//     reaching it at all. Desktop JVMs with a valid inherited
//     TMPDIR keep byte-identical argv.

// SanitizeTmpEnv returns env with a usable TMPDIR guaranteed under
// the rules above. The replacement is appended last, so it wins
// over any inherited duplicate (Go's exec keeps the last value).
func SanitizeTmpEnv(env []string) []string {
	out, _, _ := sanitizeTmpEnv(env)
	return out
}

// sanitizeTmpEnv is SanitizeTmpEnv plus what the JVM argv pin
// needs: the effective temp dir ("" when desktop-unset) and
// whether the inherited value had to be replaced or supplied.
func sanitizeTmpEnv(env []string) (out []string, tmpDir string, replaced bool) {
	appEnv := false
	if v, ok := lastEnvValue(env, "AIXFY_TERMUX_ENV"); ok && strings.TrimSpace(v) == "1" {
		appEnv = true
	}
	tmp, has := lastEnvValue(env, "TMPDIR")
	tmp = strings.TrimSpace(tmp)
	if has && tmp != "" {
		if abs, err := filepath.Abs(tmp); err == nil {
			tmp = abs
		}
		if ensureWritableTmpDir(tmp) == nil {
			out, tmpDir = env, tmp
		}
	}
	if tmpDir == "" && (appEnv || (has && tmp != "")) {
		if fb := fallbackTmpDir(env, appEnv); fb != "" {
			out = append(append([]string(nil), env...), "TMPDIR="+fb)
			tmpDir, replaced = fb, true
		}
	}
	if out == nil {
		out = env
	}
	// TEMP/TMP: only repaired when present and bad — never invented
	// on Unix, where nothing reads them, and never left pointing at
	// a nonexistent dir for a Windows JVM that does.
	for _, key := range []string{"TEMP", "TMP"} {
		v, ok := lastEnvValue(out, key)
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		if abs, err := filepath.Abs(strings.TrimSpace(v)); err == nil {
			v = abs
		}
		if ensureWritableTmpDir(v) != nil && tmpDir != "" {
			out = append(append([]string(nil), out...), key+"="+tmpDir)
		}
	}
	return out, tmpDir, replaced
}

// fallbackTmpDir resolves and creates the replacement temp dir:
// the app-owned <AIXFY_HOME>/temp first (on the phone AIXFY_HOME is
// the app files dir), then <HOME>/temp in the app environment
// (HOME is the files dir there), then the OS /tmp, then
// <HOME>/.aixfy/temp. "" when none can be made writable.
func fallbackTmpDir(env []string, appEnv bool) string {
	var candidates []string
	if v, ok := lastEnvValue(env, "AIXFY_HOME"); ok && strings.TrimSpace(v) != "" {
		candidates = append(candidates, filepath.Join(strings.TrimSpace(v), "temp"))
	}
	home, _ := lastEnvValue(env, "HOME")
	home = strings.TrimSpace(home)
	if appEnv && home != "" {
		candidates = append(candidates, filepath.Join(home, "temp"))
	}
	candidates = append(candidates, "/tmp")
	if home != "" {
		candidates = append(candidates, filepath.Join(home, ".aixfy", "temp"))
	}
	for _, dir := range candidates {
		if ensureWritableTmpDir(dir) == nil {
			return dir
		}
	}
	return ""
}

// ensureWritableTmpDir creates dir (with parents) and proves it
// writable with a probe file, removed again. MkdirAll alone only
// proves existence: a dir owned by another app passes it yet
// rejects every write.
func ensureWritableTmpDir(dir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	probe, err := os.CreateTemp(dir, ".aixfy-write-test-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	_ = probe.Close()
	return os.Remove(name)
}

// isJVMRunnerExe reports whether exe is the JVM bridge: the exact
// AIXFY_JVM_RUNNER path the app shell hands the CLI, or a
// jvm-runner/jvm_runner basename (the app ships it as
// libaixfy_jvm_runner.so, so the java/javac basename gate in
// isJVMExe is false exactly where the pin matters most).
func isJVMRunnerExe(exe string, env []string) bool {
	if v, ok := lastEnvValue(env, "AIXFY_JVM_RUNNER"); ok && v != "" && exe == v {
		return true
	}
	base := jvmExeBase(exe)
	return strings.Contains(base, "jvm_runner") || strings.Contains(base, "jvm-runner")
}

// jvmTmpdirArgs pins -Djava.io.tmpdir on a child JVM's argv when
// the environment cannot be trusted to deliver it: in the app
// environment (compiled-in Termux default) or when TMPDIR had to
// be replaced. A pin already present is never duplicated. The
// --javac bridge shape takes no argv pin (everything after
// --javac is javac's own argv; the sanitised TMPDIR in the child
// environment, and the runner's own injection, cover it), and
// desktop javac takes the -J form like the UTF-8 pin.
func jvmTmpdirArgs(exe string, args []string, env []string, tmpDir string, replaced bool) []string {
	if tmpDir == "" {
		return args
	}
	appEnv := false
	if v, ok := lastEnvValue(env, "AIXFY_TERMUX_ENV"); ok && strings.TrimSpace(v) == "1" {
		appEnv = true
	}
	if !appEnv && !replaced {
		return args
	}
	if !isJVMExe(exe) && !isJVMRunnerExe(exe, env) {
		return args
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-Djava.io.tmpdir=") || strings.HasPrefix(a, "-J-Djava.io.tmpdir=") {
			return args
		}
	}
	if len(args) > 0 && args[0] == "--javac" {
		return args
	}
	flag := "-Djava.io.tmpdir=" + tmpDir
	if jvmExeBase(exe) == "javac" {
		flag = "-J" + flag
	}
	return append([]string{flag}, args...)
}
