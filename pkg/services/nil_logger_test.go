package services

import (
	"io"
	"os"
	"testing"
)

// D-P2-2: both service constructors take an optional logger, but the
// warn paths dereferenced it directly — NewFileService's two
// constructor-time lgr.Warn calls, and LibService.warnJarVerificationOnce
// (plus the Err/Log/Warn calls in the jar-resolution paths). A nil
// logger panicked instead of warning. Both constructors must default
// a nil logger to a discarding one, so every later log call is safe.

// captureNilLoggerStdout runs f with stdout piped and returns what it printed.
func captureNilLoggerStdout(t *testing.T, f func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	f()
	w.Close()
	os.Stdout = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestNewFileServiceNilLogger(t *testing.T) {
	// AIXFY_DATA_DIR hits the constructor-time deprecation warning
	// (the AIXFY_ANDROID_HOME one only fires on Android).
	t.Setenv("AIXFY_HOME", "")
	t.Setenv("AIXFY_DATA_DIR", t.TempDir())
	out := captureNilLoggerStdout(t, func() {
		fs, err := NewFileService(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if fs == nil {
			t.Fatal("NewFileService with a nil logger returned nil, want a service")
		}
		// The stored logger must be safe to use, too.
		fs.Warn("still here")
	})
	if out != "" {
		t.Fatalf("nil-logger service printed %q, want silence", out)
	}
}

func TestNewLibServiceNilLogger(t *testing.T) {
	fs, err := NewFileService(t.TempDir(), NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ls == nil {
		t.Fatal("NewLibService with a nil logger returned nil, want a service")
	}
	// warnJarVerificationOnce calls lgr.Warn directly — this
	// panicked on a nil logger before the fix.
	out := captureNilLoggerStdout(t, func() {
		ls.warnJarVerificationOnce("d-p2-2-test", "test warning")
	})
	if out != "" {
		t.Fatalf("nil-logger service printed %q, want silence", out)
	}
}

func TestDiscardingLoggerDropsEverything(t *testing.T) {
	lgr := NewDiscardingLogger()
	out := captureNilLoggerStdout(t, func() {
		lgr.Warn("warn")
		lgr.Err("err")
		lgr.Info("info")
		lgr.Log("log")
		lgr.ParseAndLog("warning: something")
	})
	if out != "" {
		t.Fatalf("discarding logger printed %q, want silence", out)
	}
}
