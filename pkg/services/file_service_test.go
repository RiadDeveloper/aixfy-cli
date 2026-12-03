package services

import (
	"strings"
	"testing"
)

// C1-L5: a relative AIXFY_HOME (or AIXFY_DATA_DIR) — a plain
// relative path, or ~user/ for an unknown user — must fail loudly
// in NewFileService instead of being used as the data dir relative
// to the cwd, where the dependency store, caches and upgrade temp
// would land inside a project tree. ~ and ~/... still work.
func TestNewFileServiceRejectsRelativeHome(t *testing.T) {
	for _, val := range []string{"relative/path", "~no-such-user-aixfy-test/data"} {
		t.Setenv("AIXFY_HOME", val)
		t.Setenv("AIXFY_DATA_DIR", "")
		if _, err := NewFileService(t.TempDir(), NewDiscardingLogger()); err == nil {
			t.Errorf("NewFileService with AIXFY_HOME=%q returned nil error, want a loud refusal", val)
		} else if !strings.Contains(err.Error(), "AIXFY_HOME") {
			t.Errorf("NewFileService with AIXFY_HOME=%q errored %q, want it to name AIXFY_HOME", val, err.Error())
		}
	}
	t.Setenv("AIXFY_HOME", "")
	t.Setenv("AIXFY_DATA_DIR", "relative/path")
	if _, err := NewFileService(t.TempDir(), NewDiscardingLogger()); err == nil {
		t.Error("NewFileService with AIXFY_DATA_DIR=\"relative/path\" returned nil error, want a loud refusal")
	} else if !strings.Contains(err.Error(), "AIXFY_DATA_DIR") {
		t.Errorf("NewFileService with a relative AIXFY_DATA_DIR errored %q, want it to name AIXFY_DATA_DIR", err.Error())
	}
	t.Setenv("AIXFY_HOME", "~/aixfy-test-home")
	t.Setenv("AIXFY_DATA_DIR", "")
	fs, err := NewFileService(t.TempDir(), NewDiscardingLogger())
	if err != nil {
		t.Fatalf("NewFileService with AIXFY_HOME=\"~/aixfy-test-home\": %v", err)
	}
	if !strings.HasSuffix(fs.AIXFYHomeDir, "aixfy-test-home") {
		t.Errorf("NewFileService with AIXFY_HOME=\"~/aixfy-test-home\" set home to %q, want it under the user's home", fs.AIXFYHomeDir)
	}
}
