package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// P2 T1 B1 F7: --yml pointing at a directory must fail here with a
// clear error, not later with "read ...: is a directory".
func TestApplyYmlFlagRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if err := applyYmlFlag(fs, "."); err == nil {
		t.Fatalf("applyYmlFlag(dir): want an error, got none")
	} else if !strings.Contains(strings.ToLower(err.Error()), "directory") {
		t.Fatalf("applyYmlFlag(dir): error %q does not say it is a directory", err.Error())
	}
	// A missing file still fails as "not found", and a real file passes.
	if err := applyYmlFlag(fs, "nope.yml"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("applyYmlFlag(missing): error %v, want 'not found'", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alt.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := applyYmlFlag(fs, "alt.yml"); err != nil {
		t.Fatalf("applyYmlFlag(real file): %v", err)
	}
}

// P2 T1 1g: the doctor Short must not advertise a Go check that
// does not exist (doctor.go: the Go check was removed).
func TestDoctorShortMentionsNoGoCheck(t *testing.T) {
	root := newRootCmd()
	cmd, _, err := root.Find([]string{"doctor"})
	if err != nil {
		t.Fatalf("Find(doctor): %v", err)
	}
	if strings.Contains(cmd.Short, "Go") {
		t.Errorf("doctor Short %q mentions Go, but there is no Go check", cmd.Short)
	}
	if !strings.Contains(cmd.Short, "JDK") {
		t.Errorf("doctor Short %q lost the JDK check", cmd.Short)
	}
}

// P2 T1 1h: the menu's Libraries row counts every section that
// ships libraries, not just dependencies + provided_dependencies.
func TestMenuLibraryCount(t *testing.T) {
	cfg := &config.Config{
		Dependencies:         []string{"a:1"},
		ProvidedDependencies: []string{"b:1"},
		CompileTime:          []string{"c:1"},
		SharedDeps:           []string{"d:1"},
	}
	if got := menuLibraryCount(cfg); got != 4 {
		t.Fatalf("menuLibraryCount = %d, want 4", got)
	}
	if got := menuLibraryCount(&config.Config{}); got != 0 {
		t.Fatalf("menuLibraryCount(empty) = %d, want 0", got)
	}
}

// P2 T1 B1 F3: `aixfy build -f` must work — sync build and sync
// already have the -f shorthand for --force.
func TestBuildForceHasFShorthand(t *testing.T) {
	root := newRootCmd()
	cmd, _, err := root.Find([]string{"build"})
	if err != nil {
		t.Fatalf("Find(build): %v", err)
	}
	f := cmd.Flags().Lookup("force")
	if f == nil {
		t.Fatal("build has no --force flag")
	}
	if f.Shorthand != "f" {
		t.Fatalf("build --force shorthand = %q, want \"f\"", f.Shorthand)
	}
}

// P2 T1 B1 F2: the --versioned-aix help must not treat the example
// as the flag's value name (backticks in the usage string made
// pflag render "--versioned-aix versioned_aix: true").
func TestVersionedAixHelpHasNoValueName(t *testing.T) {
	for _, path := range [][]string{{"build"}, {"sync", "build"}} {
		root := newRootCmd()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append(append([]string{}, path...), "--help"))
		if err := root.Execute(); err != nil {
			t.Fatalf("aixfy %v --help: %v", path, err)
		}
		help := out.String()
		if strings.Contains(help, "--versioned-aix versioned_aix: true") {
			t.Errorf("aixfy %v --help still shows versioned_aix as the flag value:\n%s", path, help)
		}
		if !strings.Contains(help, "versioned_aix: true") {
			t.Errorf("aixfy %v --help lost the versioned_aix example:\n%s", path, help)
		}
	}
}

// P2-07 (audit 2026-11-23 CLI): `test Foo --filter Bar` silently
// ran Foo — the positional argument overwrote --filter with no
// warning. The combination is now rejected; either form alone
// still works, and no filter at all still means "run everything".
func TestResolveTestFilter(t *testing.T) {
	cases := []struct {
		name    string
		flag    string
		args    []string
		want    string
		wantErr bool
	}{
		{"neither", "", nil, "", false},
		{"flag only", "Bar", nil, "Bar", false},
		{"positional only", "", []string{"Foo"}, "Foo", false},
		{"both", "Bar", []string{"Foo"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveTestFilter(tc.flag, tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveTestFilter(%q, %v) = %q, nil, want an error", tc.flag, tc.args, got)
				}
				if !strings.Contains(err.Error(), "cannot be combined") {
					t.Fatalf("resolveTestFilter(%q, %v) error = %q, want it to say the two cannot be combined", tc.flag, tc.args, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveTestFilter(%q, %v) = %q, %v, want %q, nil", tc.flag, tc.args, got, err, tc.want)
			}
			if got != tc.want {
				t.Fatalf("resolveTestFilter(%q, %v) = %q, want %q", tc.flag, tc.args, got, tc.want)
			}
		})
	}
}

// P2-10 (audit 2026-11-23 CLI): the --in-place help showed the
// default twice — the usage string embedded "(default true; …)"
// and cobra appended its own "(default true)". The usage string
// no longer states the default; cobra supplies it once. The
// flag is persistent on migrate, so the check covers the parent
// and every subcommand.
func TestMigrateInPlaceHelpShowsDefaultOnce(t *testing.T) {
	for _, path := range [][]string{{"migrate"}, {"migrate", "rush"}, {"migrate", "fast"}, {"migrate", "template"}, {"migrate", "ai2"}} {
		root := newRootCmd()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append(append([]string{}, path...), "--help"))
		if err := root.Execute(); err != nil {
			t.Fatalf("aixfy %v --help: %v", path, err)
		}
		help := out.String()
		var inPlaceLine string
		for _, line := range strings.Split(help, "\n") {
			if strings.Contains(line, "--in-place") {
				inPlaceLine = line
				break
			}
		}
		if inPlaceLine == "" {
			t.Fatalf("aixfy %v --help has no --in-place line:\n%s", path, help)
		}
		if n := strings.Count(inPlaceLine, "(default true)"); n != 1 {
			t.Errorf("aixfy %v --help shows (default true) %d times on the --in-place line, want exactly once: %q", path, n, inPlaceLine)
		}
		if !strings.Contains(inPlaceLine, "--in-place=false to migrate into a new folder") {
			t.Errorf("aixfy %v --help lost the out-of-place hint: %q", path, inPlaceLine)
		}
	}
}

// P2-15 (audit 2026-11-23 CLI): the create non-TTY guard checked
// ModeCharDevice, but /dev/null IS a character device, so
// `create ... </dev/null` passed the guard and died on the
// first prompt instead. stdinIsTerminal asks the OS, so
// /dev/null (and a pipe, and a redirected file) all report
// non-terminal. A real TTY cannot be faked in a test, so the
// cases here are the non-terminal ones — the regression is
// /dev/null, which the old check passed.
func TestStdinIsTerminal(t *testing.T) {
	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open /dev/null: %v", err)
	}
	defer devNull.Close()
	os.Stdin = devNull
	if stdinIsTerminal() {
		t.Fatal("stdinIsTerminal() with stdin=/dev/null = true, want false")
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()
	defer w.Close()
	os.Stdin = r
	if stdinIsTerminal() {
		t.Fatal("stdinIsTerminal() with piped stdin = true, want false")
	}
}
