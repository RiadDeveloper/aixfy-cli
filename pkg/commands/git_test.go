package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// The built-in git must work with no git binary: init on main,
// commit, clone, status clean. This is the phone path.
func TestGitInitCommitClone(t *testing.T) {
	dir := t.TempDir()
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("first", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "t@t.com", When: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	if head.Name().Short() != "main" {
		t.Fatalf("default branch = %q, want main", head.Name().Short())
	}
	cloneDir := filepath.Join(t.TempDir(), "clone")
	cloned, err := git.PlainClone(cloneDir, false, &git.CloneOptions{URL: dir})
	if err != nil {
		t.Fatal(err)
	}
	cwt, err := cloned.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	st, err := cwt.Status()
	if err != nil {
		t.Fatal(err)
	}
	if !st.IsClean() {
		t.Fatalf("clone not clean: %v", st)
	}
	if _, err := os.Stat(filepath.Join(cloneDir, "a.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestGitAuthEnvOnly(t *testing.T) {
	t.Setenv("AIXFY_GIT_TOKEN", "")
	if gitAuth() != nil {
		t.Fatal("auth must be nil without token")
	}
	t.Setenv("AIXFY_GIT_TOKEN", "secret-token")
	t.Setenv("AIXFY_GIT_USER", "someone")
	auth := gitAuth()
	if auth == nil || auth.Username != "someone" || auth.Password != "secret-token" {
		t.Fatalf("unexpected auth: %+v", auth)
	}
}

func TestCloneRetryWorthwhile(t *testing.T) {
	for _, msg := range []string{
		"authentication required",
		"authorization required",
		"repository not found",
		"unexpected requesting ... status code: 404",
	} {
		if cloneRetryWorthwhile(errString(msg)) {
			t.Errorf("%q must not be retried", msg)
		}
	}
	for _, msg := range []string{
		"reference not found",
		"couldn't find remote ref HEAD",
	} {
		if !cloneRetryWorthwhile(errString(msg)) {
			t.Errorf("%q should be retried with a named branch", msg)
		}
	}
}

// Phone report 2026-12-25: clone failed behind a bare toast.
// The URL shapes people paste must all reach go-git as https,
// and only auth/not-found failures skip the temp-dir retry.
func TestNormalizeCloneURL(t *testing.T) {
	cases := map[string]string{
		"https://github.com/RiadDeveloper/PyRunner":     "https://github.com/RiadDeveloper/PyRunner",
		"https://github.com/RiadDeveloper/PyRunner.git": "https://github.com/RiadDeveloper/PyRunner.git",
		"github.com/RiadDeveloper/PyRunner":             "https://github.com/RiadDeveloper/PyRunner",
		"RiadDeveloper/PyRunner":                        "https://github.com/RiadDeveloper/PyRunner",
		"git@github.com:RiadDeveloper/PyRunner.git":     "https://github.com/RiadDeveloper/PyRunner.git",
		"  RiadDeveloper/PyRunner  ":                    "https://github.com/RiadDeveloper/PyRunner",
		"/storage/emulated/0/Download/repo":             "/storage/emulated/0/Download/repo",
	}
	for in, want := range cases {
		if got := normalizeCloneURL(in); got != want {
			t.Errorf("normalizeCloneURL(%q) = %q, want %q", in, got, want)
		}
	}
	if !cloneFailureFinal(errString("authentication required")) {
		t.Error("auth failure must be final")
	}
	if cloneFailureFinal(errString("x509: certificate signed by unknown authority")) {
		t.Error("TLS failure must get the retry")
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// A plain project folder must say so in plain words, with the
// way in, never a raw path error (phone report 2026-12-26).
func TestGitOpenNotRepoFriendly(t *testing.T) {
	_, err := gitOpen(t.TempDir())
	if err == nil {
		t.Fatal("expected an error outside a repository")
	}
	if !strings.Contains(err.Error(), "not a git repository yet") {
		t.Fatalf("unfriendly error: %v", err)
	}
	if strings.Contains(err.Error(), "/") {
		t.Fatalf("error leaks a raw path: %v", err)
	}
}
