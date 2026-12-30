package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// divergedFixture: both sides committed different files
// after a shared start, the phone report shape.
func divergedFixture(t *testing.T) (dir, bare string, repo *git.Repository) {
	t.Helper()
	dir, bare, repo, _ = pushFixture(t)
	if err := pushSafe(repo); err != nil {
		t.Fatal(err)
	}
	otherDir := filepath.Join(t.TempDir(), "other")
	other, err := git.PlainClone(otherDir, false,
		&git.CloneOptions{URL: bare})
	if err != nil {
		t.Fatal(err)
	}
	commitFile(t, otherDir, other, "b.txt", "remote\n", "remote work")
	if err := pushSafe(other); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, repo, "c.txt", "local\n", "local work")
	t.Setenv("AIXFY_GIT_NAME", "Test")
	t.Setenv("AIXFY_GIT_EMAIL", "t@t.com")
	return dir, bare, repo
}

// Sync on diverged histories: pull merges, push lands it.
func TestPullSafeMergesDivergedThenPush(t *testing.T) {
	dir, bare, repo := divergedFixture(t)
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := pullSafe(repo, wt); err != nil {
		t.Fatalf("diverged pull must merge: %v", err)
	}
	for name, want := range map[string]string{
		"a.txt": "hello\n", "b.txt": "remote\n", "c.txt": "local\n"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v; want %q", name, data, err, want)
		}
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if len(commit.ParentHashes) != 2 {
		t.Fatalf("merge commit parents = %d, want 2",
			len(commit.ParentHashes))
	}
	st, err := gitStatusSafe(repo, wt)
	if err != nil || !st.IsClean() {
		t.Fatalf("not clean after merge: %v %v", st, err)
	}
	if err := pushSafe(repo); err != nil {
		t.Fatalf("push after merge: %v", err)
	}
	if bareHead(t, bare) != head.Hash() {
		t.Fatal("merged commit must land on the remote")
	}
	if err := pullSafe(repo, wt); err != git.NoErrAlreadyUpToDate {
		t.Fatalf("second pull = %v, want up to date", err)
	}
}

// Both sides changed the same file: conflict is named, the
// file carries markers, and the resolving commit joins both
// histories so Sync then pushes.
func TestPullSafeConflictThenResolve(t *testing.T) {
	dir, bare, repo, _ := pushFixture(t)
	if err := pushSafe(repo); err != nil {
		t.Fatal(err)
	}
	otherDir := filepath.Join(t.TempDir(), "other")
	other, err := git.PlainClone(otherDir, false,
		&git.CloneOptions{URL: bare})
	if err != nil {
		t.Fatal(err)
	}
	commitFile(t, otherDir, other, "a.txt", "remote version\n", "remote edit")
	if err := pushSafe(other); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, repo, "a.txt", "local version\n", "local edit")
	t.Setenv("AIXFY_GIT_NAME", "Test")
	t.Setenv("AIXFY_GIT_EMAIL", "t@t.com")

	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	err = pullSafe(repo, wt)
	if err == nil {
		t.Fatal("conflicting pull must stop")
	}
	if !strings.Contains(err.Error(), "a.txt") ||
		!strings.Contains(err.Error(), "Commit") {
		t.Fatalf("conflict must name the file and the next step: %v", err)
	}
	data, rerr := os.ReadFile(filepath.Join(dir, "a.txt"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, marker := range []string{"<<<<<<<", "local version",
		"=======", "remote version", ">>>>>>>"} {
		if !strings.Contains(string(data), marker) {
			t.Fatalf("conflict file missing %q:\n%s", marker, data)
		}
	}
	if mergeHeadHash(dir).IsZero() {
		t.Fatal("MERGE_HEAD must be recorded")
	}

	// The user resolves, commits (merge parents), syncs.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"),
		[]byte("both versions\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	hash, err := wt.Commit("Resolve a.txt", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "t@t.com",
			When: time.Now()},
		Parents: []plumbing.Hash{head.Hash(), mergeHeadHash(dir)},
	})
	if err != nil {
		t.Fatal(err)
	}
	clearMergeState(dir)
	commit, err := repo.CommitObject(hash)
	if err != nil {
		t.Fatal(err)
	}
	if len(commit.ParentHashes) != 2 {
		t.Fatalf("resolving commit parents = %d, want 2",
			len(commit.ParentHashes))
	}
	if err := pullSafe(repo, wt); err != git.NoErrAlreadyUpToDate {
		t.Fatalf("pull after resolve = %v, want up to date", err)
	}
	if err := pushSafe(repo); err != nil {
		t.Fatalf("push after resolve: %v", err)
	}
	if bareHead(t, bare) != hash {
		t.Fatal("resolved commit must land on the remote")
	}
}

// GitHub has no branch yet and a stale tracking ref points
// nowhere: clear next step, stale ref removed, never the
// raw "reference not found".
func TestPullSafeMissingRemoteBranch(t *testing.T) {
	dir, _, repo, _ := pushFixture(t)
	stale := filepath.Join(dir, ".git", "refs", "remotes",
		"origin", "main")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale,
		[]byte("1111111111111111111111111111111111111111\n"),
		0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	err = pullSafe(repo, wt)
	if err == nil {
		t.Fatal("pull with no remote branch must stop")
	}
	if strings.Contains(err.Error(), "reference not found") {
		t.Fatalf("raw error shown: %v", err)
	}
	if !strings.Contains(err.Error(), "Push") {
		t.Fatalf("error must show the next step: %v", err)
	}
	if _, serr := os.Stat(stale); !os.IsNotExist(serr) {
		t.Fatal("stale tracking ref must be removed")
	}
}

// Missing tracking ref with a real remote branch heals on
// pull, and a behind branch fast-forwards.
func TestPullSafeHealsTrackingAndFastForwards(t *testing.T) {
	dir, bare, repo, _ := pushFixture(t)
	if err := pushSafe(repo); err != nil {
		t.Fatal(err)
	}
	otherDir := filepath.Join(t.TempDir(), "other")
	other, err := git.PlainClone(otherDir, false,
		&git.CloneOptions{URL: bare})
	if err != nil {
		t.Fatal(err)
	}
	newer := commitFile(t, otherDir, other, "b.txt", "newer\n", "second")
	if err := pushSafe(other); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, ".git", "refs",
		"remotes", "origin", "main"))
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := pullSafe(repo, wt); err != nil {
		t.Fatalf("behind pull: %v", err)
	}
	if trackingHash(t, dir) != newer.String() {
		t.Fatalf("tracking = %q, want %s",
			trackingHash(t, dir), newer)
	}
	data, err := os.ReadFile(filepath.Join(dir, "b.txt"))
	if err != nil || string(data) != "newer\n" {
		t.Fatalf("b.txt = %q, %v", data, err)
	}
}

// First pull into a project with no commit yet must not
// silently overwrite a different local file at the same
// path; an identical local file adopts cleanly.
func TestPullSafeAdoptRefusesOverwrite(t *testing.T) {
	_, bare, repo, _ := pushFixture(t)
	if err := pushSafe(repo); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fresh, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.CreateRemote(&config.RemoteConfig{
		Name: "origin", URLs: []string{bare}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"),
		[]byte("my own work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := fresh.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	err = pullSafe(fresh, wt)
	if err == nil || !strings.Contains(err.Error(), "a.txt") {
		t.Fatalf("adopt over different local file = %v, want refusal naming a.txt", err)
	}
	data, rerr := os.ReadFile(filepath.Join(dir, "a.txt"))
	if rerr != nil || string(data) != "my own work\n" {
		t.Fatalf("local file changed: %q, %v", data, rerr)
	}
	if _, herr := fresh.Head(); herr == nil {
		t.Fatal("refused adopt must not create a HEAD")
	}

	// Identical content adopts, and unrelated local files stay.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"),
		[]byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mine.txt"),
		[]byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pullSafe(fresh, wt); err != nil {
		t.Fatalf("adopt identical file: %v", err)
	}
	data, rerr = os.ReadFile(filepath.Join(dir, "mine.txt"))
	if rerr != nil || string(data) != "mine\n" {
		t.Fatalf("unrelated local file lost: %q, %v", data, rerr)
	}
}

// A clean merge with no author must fail before writing any
// file, or the merged files look uncommitted and the next
// Sync refuses them.
func TestPullSafeMergeNoAuthorWritesNothing(t *testing.T) {
	dir, _, repo := divergedFixture(t)
	t.Setenv("AIXFY_GIT_NAME", "")
	t.Setenv("AIXFY_GIT_EMAIL", "")
	t.Setenv("AIXFY_GIT_USER", "")
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	err = pullSafe(repo, wt)
	if err == nil || !strings.Contains(err.Error(), "author") {
		t.Fatalf("merge without author = %v, want author error", err)
	}
	if _, serr := os.Stat(filepath.Join(dir, "b.txt")); !os.IsNotExist(serr) {
		t.Fatalf("b.txt written before author check (stat err %v)", serr)
	}
	st, serr := gitStatusSafe(repo, wt)
	if serr != nil || !st.IsClean() {
		t.Fatalf("worktree dirty after refused merge: %v %v", st, serr)
	}
	t.Setenv("AIXFY_GIT_NAME", "Test")
	t.Setenv("AIXFY_GIT_EMAIL", "t@t.com")
	if err := pullSafe(repo, wt); err != nil {
		t.Fatalf("merge after author set: %v", err)
	}
}
