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

func commitAll(t *testing.T, wt *git.Worktree, message string) {
	t.Helper()
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "t@t.com", When: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Phone report 2026-12-26: "could not switch to branch main,
// function not implemented". Switching must work between every
// branch, carrying file adds, edits and deletes with it.
func TestSwitchBranchEveryWay(t *testing.T) {
	dir := t.TempDir()
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "main a\n")
	write(t, dir, "src/only-main.txt", "main only\n")
	commitAll(t, wt, "main work")

	// feature: edits a.txt, drops only-main, adds its own file.
	head, _ := repo.Head()
	if err := repo.Storer.SetReference(plumbing.NewHashReference(
		plumbing.NewBranchReferenceName("feature"), head.Hash())); err != nil {
		t.Fatal(err)
	}
	if err := switchBranch(repo, wt, "feature"); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "feature a\n")
	write(t, dir, "src/only-feature.txt", "feature only\n")
	if err := os.Remove(filepath.Join(dir, "src", "only-main.txt")); err != nil {
		t.Fatal(err)
	}
	commitAll(t, wt, "feature work")

	if err := switchBranch(repo, wt, "main"); err != nil {
		t.Fatalf("switch to main: %v", err)
	}
	if got := read(t, dir, "a.txt"); got != "main a\n" {
		t.Fatalf("a.txt on main = %q", got)
	}
	if got := read(t, dir, "src/only-main.txt"); got != "main only\n" {
		t.Fatalf("only-main on main = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "only-feature.txt")); !os.IsNotExist(err) {
		t.Fatal("only-feature must be gone on main")
	}
	head, _ = repo.Head()
	if head.Name().Short() != "main" {
		t.Fatalf("HEAD = %q, want main", head.Name().Short())
	}
	if st, _ := wt.Status(); !st.IsClean() {
		t.Fatalf("main not clean after switch: %v", st)
	}

	if err := switchBranch(repo, wt, "feature"); err != nil {
		t.Fatalf("switch back to feature: %v", err)
	}
	if got := read(t, dir, "a.txt"); got != "feature a\n" {
		t.Fatalf("a.txt on feature = %q", got)
	}
	if st, _ := wt.Status(); !st.IsClean() {
		t.Fatalf("feature not clean after switch: %v", st)
	}

	// A remote-only branch is created locally on switch.
	featureHead, _ := repo.Head()
	if err := repo.Storer.SetReference(plumbing.NewHashReference(
		plumbing.NewRemoteReferenceName("origin", "remote-only"),
		featureHead.Hash())); err != nil {
		t.Fatal(err)
	}
	if err := switchBranch(repo, wt, "main"); err != nil {
		t.Fatal(err)
	}
	if err := switchBranch(repo, wt, "remote-only"); err != nil {
		t.Fatalf("switch to remote-only: %v", err)
	}
	head, _ = repo.Head()
	if head.Name().Short() != "remote-only" {
		t.Fatalf("HEAD = %q, want remote-only", head.Name().Short())
	}

	if err := switchBranch(repo, wt, "nope"); err == nil ||
		!strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing branch error = %v", err)
	}
}

// The by-hand finish is the shared-storage path: plain writes,
// deletes, rebuilt index, HEAD moved, tree clean afterwards.
func TestFinishSwitchByHand(t *testing.T) {
	dir := t.TempDir()
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	write(t, dir, "a.txt", "main\n")
	write(t, dir, "gone.txt", "gone\n")
	commitAll(t, wt, "main")
	mainHead, _ := repo.Head()

	if err := repo.Storer.SetReference(plumbing.NewHashReference(
		plumbing.NewBranchReferenceName("other"), mainHead.Hash())); err != nil {
		t.Fatal(err)
	}
	if err := switchBranch(repo, wt, "other"); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "other\n")
	write(t, dir, "new/deep.txt", "deep\n")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	commitAll(t, wt, "other")
	otherHead, _ := repo.Head()

	// Pretend go-git died mid-switch back to main: HEAD moved,
	// files still other's. Finish by hand.
	oldFiles, err := treeFiles(repo, otherHead.Hash())
	if err != nil {
		t.Fatal(err)
	}
	newFiles, err := treeFiles(repo, mainHead.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if err := finishSwitchByHand(repo, wt, "main", mainHead.Hash(),
		oldFiles, newFiles); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir, "a.txt"); got != "main\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := read(t, dir, "gone.txt"); got != "gone\n" {
		t.Fatalf("gone.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); !os.IsNotExist(err) {
		t.Fatal("new/ must be pruned on main")
	}
	head, _ := repo.Head()
	if head.Name().Short() != "main" {
		t.Fatalf("HEAD = %q, want main", head.Name().Short())
	}
	if st, _ := wt.Status(); !st.IsClean() {
		t.Fatalf("not clean after by-hand switch: %v", st)
	}
	if !storageRefused(errString("symlink x: function not implemented")) {
		t.Fatal("ENOSYS must count as storage refused")
	}
	if storageRefused(errString("reference not found")) {
		t.Fatal("missing ref must not count as storage refused")
	}
}

// Uncommitted work on a file the switch changes stops the
// switch; work elsewhere rides along.
func TestSwitchBranchDirtyConflict(t *testing.T) {
	dir := t.TempDir()
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	write(t, dir, "a.txt", "main\n")
	write(t, dir, "keep.txt", "same\n")
	commitAll(t, wt, "main")
	head, _ := repo.Head()
	if err := repo.Storer.SetReference(plumbing.NewHashReference(
		plumbing.NewBranchReferenceName("feature"), head.Hash())); err != nil {
		t.Fatal(err)
	}
	if err := switchBranch(repo, wt, "feature"); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "feature\n")
	commitAll(t, wt, "feature")

	write(t, dir, "keep.txt", "edited, same on both branches\n")
	write(t, dir, "untracked.txt", "new\n")
	if err := switchBranch(repo, wt, "main"); err != nil {
		t.Fatalf("non-conflicting dirty work must ride along: %v", err)
	}
	if got := read(t, dir, "keep.txt"); !strings.Contains(got, "edited") {
		t.Fatalf("keep.txt edit lost: %q", got)
	}

	write(t, dir, "a.txt", "my uncommitted edit\n")
	err = switchBranch(repo, wt, "feature")
	if err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("conflicting dirty switch error = %v", err)
	}
	if got := read(t, dir, "a.txt"); got != "my uncommitted edit\n" {
		t.Fatalf("conflicting edit overwritten: %q", got)
	}
	head, _ = repo.Head()
	if head.Name().Short() != "main" {
		t.Fatalf("HEAD moved despite conflict: %q", head.Name().Short())
	}
}

// A fresh repository has no branch ref until the first commit, but
// the project Git screen must still show which branch it is on.
func TestCurrentBranchNameBeforeFirstCommit(t *testing.T) {
	dir := t.TempDir()
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	if got := currentBranchName(repo); got != "main" {
		t.Fatalf("branch before first commit = %q, want main", got)
	}
}
