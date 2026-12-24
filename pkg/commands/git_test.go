package commands

import (
	"os"
	"path/filepath"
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

type errString string

func (e errString) Error() string { return string(e) }
