package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// IntelliJLanguageLevel returns the languageLevel value IntelliJ
// IDEA writes in .idea/misc.xml for a Java major version: "JDK_8"
// for 8 (the value the old hardcoded files used — IntelliJ accepts
// it), "JDK_11"/"JDK_17"/"JDK_21" for newer versions. A-IMP-4: the
// level follows the project's configured java_version instead of a
// hardcoded 8.
func IntelliJLanguageLevel(major int) string {
	if major == 8 {
		return "JDK_8"
	}
	return "JDK_" + strconv.Itoa(major)
}

// IntelliJJvmPlatform returns the Kotlin facet platform value for a
// Java major version: "JVM 1.8" for 8, "JVM 11"/"JVM 17"/"JVM 21"
// for newer versions.
func IntelliJJvmPlatform(major int) string {
	if major == 8 {
		return "JVM 1.8"
	}
	return "JVM " + strconv.Itoa(major)
}

// DetectedJDKMajor returns the major version of the JDK available to
// this process, or 0 when none can be determined. It reads the
// `release` file of JAVA_HOME (or of the `java` on PATH) — cheap,
// no process is spawned — and parses JAVA_VERSION ("17.0.21" -> 17,
// "1.8.0_392" -> 8).
func DetectedJDKMajor() int {
	if home := strings.TrimSpace(os.Getenv("JAVA_HOME")); home != "" {
		if v := jdkMajorFromReleaseFile(home); v > 0 {
			return v
		}
	}
	if exe, err := exec.LookPath("java"); err == nil {
		if abs, err := filepath.Abs(exe); err == nil {
			if v := jdkMajorFromReleaseFile(filepath.Dir(filepath.Dir(abs))); v > 0 {
				return v
			}
		}
	}
	return 0
}

func jdkMajorFromReleaseFile(jdkHome string) int {
	data, err := os.ReadFile(filepath.Join(jdkHome, "release"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "JAVA_VERSION=") {
			continue
		}
		ver := strings.Trim(strings.TrimPrefix(line, "JAVA_VERSION="), "\"")
		ver = strings.TrimPrefix(ver, "1.")
		if i := strings.Index(ver, "."); i != -1 {
			ver = ver[:i]
		}
		if i := strings.IndexAny(ver, "_-+"); i != -1 {
			ver = ver[:i]
		}
		if v, err := strconv.Atoi(ver); err == nil && v > 0 {
			return v
		}
		return 0
	}
	return 0
}
