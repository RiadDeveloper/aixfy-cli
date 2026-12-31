package commands

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// Phone report 2026-12-26: Home toasted "ref file is empty"
// and "function not implemented". An empty loose ref must heal
// itself on open, packed or unborn, and status must work.
func TestHealEmptyRefFile(t *testing.T) {
	dir := t.TempDir()
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	write(t, dir, "a.txt", "hello\n")
	commitAll(t, wt, "first")
	head, _ := repo.Head()

	// Truncate the branch ref and add a garbage remote ref,
	// like a cut-short write on shared storage.
	refPath := filepath.Join(dir, ".git", "refs", "heads", "main")
	if err := os.WriteFile(refPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	remoteRef := filepath.Join(dir, ".git", "refs", "remotes", "origin", "main")
	if err := os.MkdirAll(filepath.Dir(remoteRef), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remoteRef, []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "packed-refs"),
		[]byte("# pack-refs with: peeled fully-peeled sorted \n"+
			head.Hash().String()+" refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	repo, err = gitOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	head, err = repo.Head()
	if err != nil {
		t.Fatalf("HEAD after heal: %v", err)
	}
	if head.Name().Short() != "main" {
		t.Fatalf("branch = %q, want main", head.Name().Short())
	}
	wt, _ = repo.Worktree()
	st, err := gitStatusSafe(repo, wt)
	if err != nil {
		t.Fatal(err)
	}
	if !st.IsClean() {
		t.Fatalf("status after heal not clean: %v", st)
	}
	if _, err := os.Stat(remoteRef); !os.IsNotExist(err) {
		t.Fatal("garbage remote ref must be removed")
	}
}

// Empty HEAD and empty packed-refs heal too; a fresh repo then
// accepts a manual add and commit.
func TestHealEmptyHeadAndManualCommit(t *testing.T) {
	dir := t.TempDir()
	if err := initByHand(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "packed-refs"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	repo, err := gitOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	write(t, dir, "src/main.txt", "by hand\n")
	write(t, dir, "top.txt", "top\n")
	if err := manualAdd(repo, wt, nil); err != nil {
		t.Fatal(err)
	}
	hash, err := manualCommit(repo, wt, "manual first", "Test", "t@t.com")
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil || head.Hash() != hash || head.Name().Short() != "main" {
		t.Fatalf("HEAD = %v %v, want manual commit on main", head, err)
	}
	st, err := gitStatusSafe(repo, wt)
	if err != nil {
		t.Fatal(err)
	}
	if !st.IsClean() {
		t.Fatalf("not clean after manual commit: %v", st)
	}

	// Manual status sees edits, deletes and untracked files.
	write(t, dir, "top.txt", "edited\n")
	if err := os.Remove(filepath.Join(dir, "src", "main.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "new.txt", "new\n")
	st, err = manualStatus(repo, wt)
	if err != nil {
		t.Fatal(err)
	}
	if st["top.txt"] == nil || st["top.txt"].Worktree != git.Modified {
		t.Fatalf("top.txt status = %v", st["top.txt"])
	}
	if st["src/main.txt"] == nil || st["src/main.txt"].Worktree != git.Deleted {
		t.Fatalf("src/main.txt status = %v", st["src/main.txt"])
	}
	if st["new.txt"] == nil || st["new.txt"].Worktree != git.Untracked {
		t.Fatalf("new.txt status = %v", st["new.txt"])
	}

	// Manual restore discards back to HEAD.
	if err := manualRestore(repo, wt, []string{"top.txt", "src/main.txt"}, true); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir, "top.txt"); got != "top\n" {
		t.Fatalf("top.txt after restore = %q", got)
	}
	if got := read(t, dir, "src/main.txt"); got != "by hand\n" {
		t.Fatalf("src/main.txt after restore = %q", got)
	}
}

// Pull by hand fast-forwards from a local remote with plain
// writes, the shared-storage path.
func TestPullByHand(t *testing.T) {
	remoteDir := t.TempDir()
	remote, err := git.PlainInitWithOptions(remoteDir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	rwt, _ := remote.Worktree()
	write(t, remoteDir, "a.txt", "one\n")
	commitAll(t, rwt, "one")

	dir := t.TempDir()
	repo, err := git.PlainClone(dir, false, &git.CloneOptions{URL: remoteDir})
	if err != nil {
		t.Fatal(err)
	}
	write(t, remoteDir, "a.txt", "two\n")
	write(t, remoteDir, "b.txt", "new\n")
	commitAll(t, rwt, "two")

	wt, _ := repo.Worktree()
	if err := pullByHand(repo, wt); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir, "a.txt"); got != "two\n" {
		t.Fatalf("a.txt after pull = %q", got)
	}
	if got := read(t, dir, "b.txt"); got != "new\n" {
		t.Fatalf("b.txt after pull = %q", got)
	}
	st, err := gitStatusSafe(repo, wt)
	if err != nil || !st.IsClean() {
		t.Fatalf("not clean after pull by hand: %v %v", st, err)
	}
	if err := pullByHand(repo, wt); err != git.NoErrAlreadyUpToDate {
		t.Fatalf("second pull = %v, want up to date", err)
	}
}

// Create-repository flow: a new project with no .git gets
// init, .gitignore, every file committed, ready to push.
// Deleted files come back through restore (Replace / Revert).
func TestPublishReadyAndReplaceDeleted(t *testing.T) {
	t.Setenv("AIXFY_GIT_NAME", "Test")
	t.Setenv("AIXFY_GIT_EMAIL", "t@t.com")
	dir := t.TempDir()
	write(t, dir, "src/A.java", "class A {}\n")
	write(t, dir, "aixfy.yml", "name: Test\n")
	write(t, dir, "out/build.aix", "junk\n")
	if err := initByHand(dir); err != nil {
		t.Fatal(err)
	}
	repo, err := gitOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensurePublishReady(repo); err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	files, err := treeFiles(repo, head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files["src/A.java"]; !ok {
		t.Fatal("src/A.java must be in the first commit")
	}
	if _, ok := files["out/build.aix"]; ok {
		t.Fatal("out/ must stay out of the first commit")
	}
	wt, _ := repo.Worktree()
	st, err := gitStatusSafe(repo, wt)
	if err != nil || !st.IsClean() {
		t.Fatalf("not clean after publish-ready: %v %v", st, err)
	}

	// Delete a file: status shows D, restore brings it back.
	if err := os.Remove(filepath.Join(dir, "src", "A.java")); err != nil {
		t.Fatal(err)
	}
	st, err = gitStatusSafe(repo, wt)
	if err != nil {
		t.Fatal(err)
	}
	if st["src/A.java"] == nil || st["src/A.java"].Worktree != git.Deleted {
		t.Fatalf("deleted status = %v", st["src/A.java"])
	}
	if err := manualRestore(repo, wt, []string{"src/A.java"}, true); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir, "src/A.java"); got != "class A {}\n" {
		t.Fatalf("restored A.java = %q", got)
	}
}

// A truncated ref that is not the current branch must never be
// repointed at the HEAD commit: the HEAD reflog speaks only for
// the branch HEAD is on. Other refs recover from their own
// reflog or tracking ref, or are removed. And the current
// branch recovers from its reflog before the tracking ref, so
// unpushed commits do not rewind to origin.
func TestHealNeverRepointsOtherRefsAtHead(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	mainHash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	featureHash := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	oldHash := "cccccccccccccccccccccccccccccccccccccccc"
	writeRef := func(rel, content string) {
		t.Helper()
		path := filepath.Join(gitDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeRef("HEAD", "ref: refs/heads/main\n")
	writeRef("refs/heads/main", "") // truncated current branch
	writeRef("refs/heads/feature", "")
	writeRef("refs/tags/v1", "")
	writeRef("refs/remotes/origin/main", oldHash+"\n")
	writeRef("refs/remotes/origin/feature", featureHash+"\n")
	reflog := oldHash + " " + mainHash + " A <a@b.c> 1700000000 +0600\tcommit: work\n"
	writeRef("logs/HEAD", reflog)

	healGitDir(dir)

	readRef := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(rel)))
		if err != nil {
			return ""
		}
		return string(data)
	}
	if got := readRef("refs/heads/main"); got != mainHash+"\n" {
		t.Fatalf("main = %q, want reflog hash %s (not tracking %s)", got, mainHash, oldHash)
	}
	if got := readRef("refs/heads/feature"); got != featureHash+"\n" {
		t.Fatalf("feature = %q, want its tracking hash %s, never HEAD %s", got, featureHash, mainHash)
	}
	if got := readRef("refs/tags/v1"); got != "" {
		t.Fatalf("tag v1 = %q, want removed, never HEAD %s", got, mainHash)
	}
}
