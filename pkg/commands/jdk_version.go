package commands

import (
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// publishKnownJDKVersion tells the resolver the JDK version this
// run already uses, so <jdk> profile activation evaluates instead
// of warning "no JDK version known — set JAVA_VERSION or
// JAVA_HOME" (guava-parent's javadocs-jdk11-12, open-jre-modules
// and javac-for-jvm18plus profiles hit every build that resolves
// guava). The resolver's own chain cannot know the version on the
// phone: the bundled JDK lives at a digit-less ".../jdk" path, no
// JAVA_HOME is set, and no `java` sits on PATH (the jvm-runner is
// the only java) — so its env/dir-name/raw-exec probe all come up
// empty even though the CLI knows the JDK.
//
// It reads <jdk>/release first (free — no JVM spawn, and every
// real JDK ships one with JAVA_VERSION="17.0.21"). Only when
// allowProbe is true and the release file is missing or
// unparseable does it run `java -version` through ProcessRunner
// (the Android-aware funnel — a raw exec probe fails on the
// phone). Callers pass allowProbe=false on paths that must stay
// spawn-free (the build's fingerprint-skip path: a probe there
// would turn a 0.16s repeat build into a cold JVM start).
// Best-effort throughout: any failure leaves the resolver on its
// old env/probe path and is only debug-logged, never fatal.
func publishKnownJDKVersion(fs *services.FileService, lgr *services.Logger, allowProbe bool) {
	home, err := fs.JavaHomeDir()
	if err != nil || home == "" {
		if lgr != nil {
			lgr.Dbg("resolver JDK version: no JDK resolved — <jdk> profiles fall back to env/probe")
		}
		return
	}
	if v, err := readJDKReleaseVersion(home); err == nil && v != "" {
		resolver.SetKnownJDKVersion(v)
		if lgr != nil {
			lgr.Dbg("resolver JDK version: " + v + " (from " + filepath.Join(home, "release") + ")")
		}
		return
	}
	if !allowProbe {
		if lgr != nil {
			lgr.Dbg("resolver JDK version: no release file under " + home + " and probing is off here — <jdk> profiles fall back to env/probe")
		}
		return
	}
	v, err := probeJavaVersionString(fs.JavaExe())
	if err != nil || v == "" {
		if lgr != nil {
			lgr.Dbg("resolver JDK version: `java -version` probe failed — <jdk> profiles fall back to env/probe")
		}
		return
	}
	resolver.SetKnownJDKVersion(v)
	if lgr != nil {
		lgr.Dbg("resolver JDK version: " + v + " (from `java -version`)")
	}
}

// readJDKReleaseVersion parses JAVA_VERSION out of a JDK's
// `release` file ("JAVA_VERSION=\"17.0.21\""). "" means the file
// is missing or carries no usable version.
func readJDKReleaseVersion(jdkHome string) (string, error) {
	data, err := os.ReadFile(filepath.Join(jdkHome, "release"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "JAVA_VERSION=") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(line, "JAVA_VERSION="))
		v = strings.Trim(v, `"'`)
		if v != "" {
			return v, nil
		}
	}
	return "", nil
}

// probeJavaVersionString runs `java -version` and returns the
// quoted version ("17.0.21", "1.8.0_392"). It goes through
// ProcessRunner, not exec directly: on Android `java` is the
// jvm-runner, and the runner's argv translation lives behind
// that funnel.
func probeJavaVersionString(javaExe string) (string, error) {
	pr := &utils.ProcessRunner{Timeout: javaVersionProbeTimeout}
	outStr, err := pr.RunOutput(javaExe, []string{"-version"}, nil)
	if err != nil {
		return "", err
	}
	idx := strings.Index(outStr, `version "`)
	if idx == -1 {
		return "", nil
	}
	start := idx + len(`version "`)
	end := strings.Index(outStr[start:], `"`)
	if end == -1 {
		return "", nil
	}
	return outStr[start : start+end], nil
}
