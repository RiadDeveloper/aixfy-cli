package commands

import (
	"errors"
	"strings"
	"testing"
)

func TestParseJavacPassDone(t *testing.T) {
	for _, tc := range []struct {
		line      string
		index, rc int
		ok        bool
	}{
		{"AIXFY-JAVAC-PASS-DONE 0 0", 0, 0, true},
		{"AIXFY-JAVAC-PASS-DONE 1 0", 1, 0, true},
		{"AIXFY-JAVAC-PASS-DONE 0 1", 0, 1, true},
		{"  AIXFY-JAVAC-PASS-DONE 1 1  ", 1, 1, true},
		{"AIXFY-JAVAC-PASS-DONE", 0, 0, false},
		{"AIXFY-JAVAC-PASS-DONE 0", 0, 0, false},
		{"AIXFY-JAVAC-PASS-DONE x y", 0, 0, false},
		{"error: cannot find symbol", 0, 0, false},
		{"Note: Some input files use or override a deprecated API.", 0, 0, false},
		{"", 0, 0, false},
	} {
		index, rc, ok := parseJavacPassDone(tc.line)
		if ok != tc.ok || (ok && (index != tc.index || rc != tc.rc)) {
			t.Errorf("parseJavacPassDone(%q) = %d, %d, %v; want %d, %d, %v",
				tc.line, index, rc, ok, tc.index, tc.rc, tc.ok)
		}
	}
}

func TestJavacOneShotArgs(t *testing.T) {
	args := javacOneShotArgs("/tools/aixfy-daemon-tools.jar", "/proj/javac_pre.args", "/proj/javac_proc.args")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-XX:TieredStopAtLevel=1",
		"-cp /tools/aixfy-daemon-tools.jar",
		"com.riaddeveloper.aixfy.daemon.AixfyJavacDaemon --one-shot /proj/javac_pre.args /proj/javac_proc.args",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("javacOneShotArgs = %q, want it to contain %q", joined, want)
		}
	}
	// Pass order is load-bearing: pre-pass first, processor second.
	if strings.Index(joined, "javac_pre.args") > strings.Index(joined, "javac_proc.args") {
		t.Errorf("javacOneShotArgs = %q, want pre-pass args before processor args", joined)
	}
}

func TestIsJavacOneShotHelperError(t *testing.T) {
	if !isJavacOneShotHelperError(errors.New("exit status 70")) {
		t.Error("exit status 70 must be recognised as the helper error")
	}
	for _, err := range []error{nil, errors.New("exit status 1"), errors.New("exit status 2")} {
		if isJavacOneShotHelperError(err) {
			t.Errorf("%v must not be recognised as the helper error", err)
		}
	}
}
