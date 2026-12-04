package commands

import (
	"path/filepath"
	"strings"
	"testing"
)

func writeClassesTestJar(t *testing.T) string {
	t.Helper()
	jar := filepath.Join(t.TempDir(), "fake.jar")
	writeTestZip(t, jar, map[string]string{
		"androidx/appcompat/widget/ViewUtils.class":       "fake",
		"androidx/appcompat/widget/AppCompatButton.class": "fake",
		"androidx/appcompat/app/AppCompatActivity.class":  "fake",
		"com/example/Other.class":                         "fake",
	})
	return jar
}

// B8R7-01: `aixfy classes` with a filter listed only the matches
// but the summary line reported the file total — "394 classes"
// above a 226-line list. The summary must report the shown count,
// with the total in parentheses.
func TestCycle8R7B_FilteredClassesSummaryShowsShownCount(t *testing.T) {
	jar := writeClassesTestJar(t)

	var rc int
	out, errOut := captureStdoutStderr(t, func() {
		rc = runClassesCommand(jar, "widget")
	})
	if rc != 0 {
		t.Fatalf("filtered run exit %d, stderr:\n%s", rc, errOut)
	}
	lines := strings.FieldsFunc(strings.TrimSpace(out), func(r rune) bool { return r == '\n' })
	if len(lines) != 2 {
		t.Fatalf("filtered run listed %d classes, want 2:\n%s", len(lines), out)
	}
	want := "2 classes matching \"widget\" in " + jar + " (4 total)"
	if strings.TrimSpace(errOut) != want {
		t.Fatalf("filtered summary = %q, want %q", strings.TrimSpace(errOut), want)
	}
}

// The unfiltered summary is unchanged: it still reports the file
// total, which is also the listed count.
func TestCycle8R7B_UnfilteredClassesSummaryStillTotal(t *testing.T) {
	jar := writeClassesTestJar(t)

	var rc int
	out, errOut := captureStdoutStderr(t, func() {
		rc = runClassesCommand(jar, "")
	})
	if rc != 0 {
		t.Fatalf("unfiltered run exit %d, stderr:\n%s", rc, errOut)
	}
	lines := strings.FieldsFunc(strings.TrimSpace(out), func(r rune) bool { return r == '\n' })
	if len(lines) != 4 {
		t.Fatalf("unfiltered run listed %d classes, want 4:\n%s", len(lines), out)
	}
	want := "4 classes in " + jar
	if strings.TrimSpace(errOut) != want {
		t.Fatalf("unfiltered summary = %q, want %q", strings.TrimSpace(errOut), want)
	}
}

// The no-match path already named the total correctly; it stays
// that way (exit 1, "(4 classes total)").
func TestCycle8R7B_NoMatchClassesSummaryStillNamesTotal(t *testing.T) {
	jar := writeClassesTestJar(t)

	var rc int
	out, errOut := captureStdoutStderr(t, func() {
		rc = runClassesCommand(jar, "zzznope")
	})
	if rc != 1 {
		t.Fatalf("no-match run exit %d, want 1; stdout:\n%s\nstderr:\n%s", rc, out, errOut)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("no-match run listed classes:\n%s", out)
	}
	want := "aixfy classes: no class matching \"zzznope\" in " + jar + " (4 classes total)"
	if strings.TrimSpace(errOut) != want {
		t.Fatalf("no-match summary = %q, want %q", strings.TrimSpace(errOut), want)
	}
}
