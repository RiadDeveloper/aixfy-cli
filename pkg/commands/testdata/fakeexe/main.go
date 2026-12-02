// Command fakeexe is the tiny stand-in executable the aixfy tests
// run when they need a fake java/javac/cmake/strip/powershell: a
// shell script cannot be executed on Windows, so the tests build
// this program once and copy it to whatever name they need.
//
// Behaviour comes from a sidecar file next to the binary — the
// binary's own path plus ".behavior" — with one key=value per line:
//
//	stderr=<line printed to stderr>
//	stdout=<line printed to stdout>
//	stdout_before=<line printed to stdout BEFORE sleep_ms>
//	  (a liveness test needs "first", a sleep, then "second" —
//	  stdout alone can only print after the sleep)
//	exit=<exit code, default 0>
//	sleep_ms=<sleep before printing/exiting>
//	grandchild_ms=<spawn a child holding stdout/stderr for this
//	  long, then exit at once (the R2-N1 pipe-drain shape)>
//
// Values understand \n (a literal newline inside a value). The
// grandchild is the same binary re-invoked with
// AIXFY_FAKE_CHILD=1 in its environment; it only sleeps, so the
// chain never recurses.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type behavior struct {
	stdout         string
	stdoutBefore   string
	stderr         string
	exitCode       int
	sleep          time.Duration
	grandchildHold time.Duration
}

func readBehavior() behavior {
	var b behavior
	exe, err := os.Executable()
	if err != nil {
		return b
	}
	raw, err := os.ReadFile(exe + ".behavior")
	if err != nil {
		return b
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.ReplaceAll(value, `\n`, "\n")
		switch key {
		case "stdout":
			b.stdout = value
		case "stdout_before":
			b.stdoutBefore = value
		case "stderr":
			b.stderr = value
		case "exit":
			if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
				b.exitCode = n
			}
		case "sleep_ms":
			if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
				b.sleep = time.Duration(n) * time.Millisecond
			}
		case "grandchild_ms":
			if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
				b.grandchildHold = time.Duration(n) * time.Millisecond
			}
		}
	}
	return b
}

func main() {
	b := readBehavior()

	// The grandchild of a grandchild_hold run: hold the inherited
	// pipes for the requested time, then exit quietly.
	if os.Getenv("AIXFY_FAKE_CHILD") == "1" {
		time.Sleep(b.grandchildHold)
		return
	}

	if b.grandchildHold > 0 {
		exe, err := os.Executable()
		if err == nil {
			child := exec.Command(exe)
			child.Env = append(os.Environ(), "AIXFY_FAKE_CHILD=1")
			child.Stdout = os.Stdout
			child.Stderr = os.Stderr
			child.Stdin = os.Stdin
			if err := child.Start(); err == nil {
				return
			}
		}
		// If the grandchild could not spawn, fall through to the
		// normal behaviour instead of failing outright.
	}

	if b.stdoutBefore != "" {
		fmt.Fprintln(os.Stdout, b.stdoutBefore)
	}
	if b.sleep > 0 {
		time.Sleep(b.sleep)
	}
	if b.stdout != "" {
		fmt.Fprintln(os.Stdout, b.stdout)
	}
	if b.stderr != "" {
		fmt.Fprintln(os.Stderr, b.stderr)
	}
	os.Exit(b.exitCode)
}
