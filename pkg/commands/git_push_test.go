package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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

// pushFixture is a local repo with one commit and a bare
// origin, the shape publish creates on the phone.
func pushFixture(t *testing.T) (dir, bare string, repo *git.Repository, head plumbing.Hash) {
	t.Helper()
	dir = t.TempDir()
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"),
		[]byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	head, err = wt.Commit("Initial commit", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "t@t.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	bare = filepath.Join(t.TempDir(), "origin.git")
	if _, err := git.PlainInitWithOptions(bare, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main},
		Bare:        true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateRemote(&config.RemoteConfig{
		Name: "origin", URLs: []string{bare}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIXFY_GIT_TOKEN", "")
	return dir, bare, repo, head
}

func bareHead(t *testing.T, bare string) plumbing.Hash {
	t.Helper()
	repo, err := git.PlainOpen(bare)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := repo.Reference(plumbing.Main, true)
	if err != nil {
		return plumbing.ZeroHash
	}
	return ref.Hash()
}

func trackingHash(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir,
		".git", "refs", "remotes", "origin", "main"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// The phone bug (2026-12-27): the push landed on GitHub, then
// go-git's tracking-ref update died on flock ("function not
// implemented") and the app showed a failed push. pushSafe
// must check the remote, finish the ref by hand and succeed.
func TestPushSafeRefusalAfterLanding(t *testing.T) {
	dir, bare, repo, head := pushFixture(t)
	old := gitPushOnce
	t.Cleanup(func() { gitPushOnce = old })
	gitPushOnce = func(r *git.Repository, opts *git.PushOptions) error {
		if err := r.Push(opts); err != nil {
			return err
		}
		// The pack landed; the tracking ref write is refused.
		_ = os.Remove(filepath.Join(dir,
			".git", "refs", "remotes", "origin", "main"))
		return errString("function not implemented")
	}
	if err := pushSafe(repo); err != nil {
		t.Fatalf("landed push must succeed, got %v", err)
	}
	if bareHead(t, bare) != head {
		t.Fatal("bare origin must hold the commit")
	}
	if trackingHash(t, dir) != head.String() {
		t.Fatalf("tracking ref = %q, want %s", trackingHash(t, dir), head)
	}
}

// When the refusal happens before anything lands, the retry
// from a temp copy of .git must still get the commit there.
func TestPushSafeRefusalBeforeLanding(t *testing.T) {
	dir, bare, repo, head := pushFixture(t)
	old := gitPushOnce
	t.Cleanup(func() { gitPushOnce = old })
	gitPushOnce = func(r *git.Repository, opts *git.PushOptions) error {
		return errString("function not implemented")
	}
	if err := pushSafe(repo); err != nil {
		t.Fatalf("temp-copy push must succeed, got %v", err)
	}
	if bareHead(t, bare) != head {
		t.Fatal("bare origin must hold the commit")
	}
	if trackingHash(t, dir) != head.String() {
		t.Fatalf("tracking ref = %q, want %s", trackingHash(t, dir), head)
	}
}

// A normal push and a repeat push both stay quiet successes,
// and the repeat heals a tracking ref an earlier refusal ate.
func TestPushSafeNormalAndRepeat(t *testing.T) {
	dir, bare, repo, head := pushFixture(t)
	if err := pushSafe(repo); err != nil {
		t.Fatal(err)
	}
	if bareHead(t, bare) != head || trackingHash(t, dir) != head.String() {
		t.Fatal("first push must land with tracking ref")
	}
	configData, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(configData), `[branch "main"]`) ||
		!strings.Contains(string(configData), "merge = refs/heads/main") {
		t.Fatalf("first push must set branch upstream:\n%s", configData)
	}
	_ = os.Remove(filepath.Join(dir,
		".git", "refs", "remotes", "origin", "main"))
	if err := pushSafe(repo); err != git.NoErrAlreadyUpToDate {
		t.Fatalf("repeat push = %v, want already up to date", err)
	}
	if trackingHash(t, dir) != head.String() {
		t.Fatal("repeat push must heal the tracking ref")
	}
}

func commitFile(t *testing.T, dir string, repo *git.Repository,
	name, content, message string) plumbing.Hash {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name),
		[]byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	hash, err := wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "t@t.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

// Local behind the remote: the push must stop with the Sync
// path in plain words, never a raw non-fast-forward error,
// and tracking must reflect where the remote really is.
func TestPushSafeBehindShowsSyncPath(t *testing.T) {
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
	err = pushSafe(repo)
	if err == nil {
		t.Fatal("behind push must stop")
	}
	if strings.Contains(err.Error(), "non-fast-forward") {
		t.Fatalf("raw error shown: %v", err)
	}
	if !strings.Contains(err.Error(), "Sync (Pull + Push)") {
		t.Fatalf("error must show the Sync path: %v", err)
	}
	if trackingHash(t, dir) != newer.String() {
		t.Fatalf("tracking = %q, want remote %s", trackingHash(t, dir), newer)
	}
}

// Both sides moved: same plain-words stop, remote untouched.
func TestPushSafeDivergedShowsSyncPath(t *testing.T) {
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
	remoteHead := commitFile(t, otherDir, other, "b.txt", "remote\n", "remote work")
	if err := pushSafe(other); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, repo, "c.txt", "local\n", "local work")
	err = pushSafe(repo)
	if err == nil {
		t.Fatal("diverged push must stop")
	}
	if strings.Contains(err.Error(), "non-fast-forward") {
		t.Fatalf("raw error shown: %v", err)
	}
	if !strings.Contains(err.Error(), "Sync (Pull + Push)") {
		t.Fatalf("error must show the Sync path: %v", err)
	}
	if bareHead(t, bare) != remoteHead {
		t.Fatal("remote must be untouched by a diverged push")
	}
	if trackingHash(t, dir) != remoteHead.String() {
		t.Fatalf("tracking = %q, want remote %s", trackingHash(t, dir), remoteHead)
	}
}

// Even if the remote moves between the check and the push,
// the raw non-fast-forward text never reaches the user.
func TestPushSafeRawNonFastForwardTranslated(t *testing.T) {
	_, _, repo, _ := pushFixture(t)
	old := gitPushOnce
	t.Cleanup(func() { gitPushOnce = old })
	gitPushOnce = func(r *git.Repository, opts *git.PushOptions) error {
		return errString("non-fast-forward update: refs/heads/main")
	}
	err := pushSafe(repo)
	if err == nil || strings.Contains(err.Error(), "non-fast-forward") {
		t.Fatalf("want translated error, got %v", err)
	}
	if !strings.Contains(err.Error(), "Sync (Pull + Push)") {
		t.Fatalf("error must show the Sync path: %v", err)
	}
}

// Fetch has the same flock step after downloading; a refusal
// there must not fail the pull when the objects arrived.
func TestFetchSafeRefusalAfterDownload(t *testing.T) {
	_, bare, repo, head := pushFixture(t)
	if err := pushSafe(repo); err != nil {
		t.Fatal(err)
	}
	// A second clone with no tracking ref yet.
	cloneDir := filepath.Join(t.TempDir(), "clone")
	clone, err := git.PlainInitWithOptions(cloneDir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clone.CreateRemote(&config.RemoteConfig{
		Name: "origin", URLs: []string{bare}}); err != nil {
		t.Fatal(err)
	}
	old := gitFetchOnce
	t.Cleanup(func() { gitFetchOnce = old })
	gitFetchOnce = func(r *git.Repository, opts *git.FetchOptions) error {
		if err := r.Fetch(opts); err != nil &&
			err != git.NoErrAlreadyUpToDate {
			return err
		}
		_ = os.Remove(filepath.Join(cloneDir,
			".git", "refs", "remotes", "origin", "main"))
		return errString("function not implemented")
	}
	if err := fetchSafe(clone, cloneDir); err != nil {
		t.Fatalf("landed fetch must succeed, got %v", err)
	}
	if trackingHash(t, cloneDir) != head.String() {
		t.Fatalf("tracking ref = %q, want %s", trackingHash(t, cloneDir), head)
	}
}

// A retry of publish after the repository was created must
// reuse that same repository, not die on the taken name.
func TestCreateRepoReusesExistingOn422(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/user/repos":
			w.WriteHeader(422)
			fmt.Fprint(w, `{"message":"name already exists"}`)
		case r.URL.Path == "/repos/test/Fast":
			fmt.Fprint(w, `{"clone_url":"https://github.com/test/Fast.git","private":true}`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"not found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	old := githubAPIBaseURL
	githubAPIBaseURL = srv.URL
	t.Cleanup(func() { githubAPIBaseURL = old })
	t.Setenv("AIXFY_GIT_TOKEN", "token")
	t.Setenv("AIXFY_GIT_USER", "test")
	t.Setenv("AIXFY_GIT_REFRESH_TOKEN", "")
	t.Setenv("AIXFY_GIT_TOKEN_EXPIRES", "")

	url, err := githubCreateRepo("Fast", true)
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://github.com/test/Fast.git" {
		t.Fatalf("url = %q", url)
	}
}

// A same-named public repository must never quietly receive a
// private project's code: reuse on 422 checks visibility first.
func TestCreateRepoRefusesVisibilityMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/user/repos":
			w.WriteHeader(422)
			fmt.Fprint(w, `{"message":"name already exists"}`)
		case r.URL.Path == "/repos/test/Fast":
			fmt.Fprint(w, `{"clone_url":"https://github.com/test/Fast.git","private":false}`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"not found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	old := githubAPIBaseURL
	githubAPIBaseURL = srv.URL
	t.Cleanup(func() { githubAPIBaseURL = old })
	t.Setenv("AIXFY_GIT_TOKEN", "token")
	t.Setenv("AIXFY_GIT_USER", "test")
	t.Setenv("AIXFY_GIT_REFRESH_TOKEN", "")
	t.Setenv("AIXFY_GIT_TOKEN_EXPIRES", "")

	url, err := githubCreateRepo("Fast", true)
	if err == nil || url != "" {
		t.Fatalf("url = %q err = %v, want refusal", url, err)
	}
	if !strings.Contains(err.Error(), "is public") ||
		!strings.Contains(err.Error(), "nothing was pushed") {
		t.Fatalf("err = %v, want plain visibility warning", err)
	}
	// Asking for public reuses that same public repository.
	url, err = githubCreateRepo("Fast", false)
	if err != nil || url != "https://github.com/test/Fast.git" {
		t.Fatalf("public reuse: url = %q err = %v", url, err)
	}
}

func TestOriginNameAndOwner(t *testing.T) {
	cases := []struct{ url, name, owner string }{
		{"https://github.com/RiadDeveloper/Fast.git", "Fast", "RiadDeveloper"},
		{"https://github.com/RiadDeveloper/Fast", "Fast", "RiadDeveloper"},
		{"git@github.com:RiadDeveloper/Fast.git", "Fast", "RiadDeveloper"},
	}
	for _, c := range cases {
		if got := originRepoName(c.url); got != c.name {
			t.Errorf("originRepoName(%q) = %q, want %q", c.url, got, c.name)
		}
		if got := originOwner(c.url); got != c.owner {
			t.Errorf("originOwner(%q) = %q, want %q", c.url, got, c.owner)
		}
	}
}

// Publish retry: origin already points at the created repo,
// so it is reused; a different name or owner is not.
func TestReusableOrigin(t *testing.T) {
	dir, _, repo, _ := pushFixture(t)
	if err := setRemotePlain(dir, "https://github.com/test/Fast.git"); err != nil {
		t.Fatal(err)
	}
	reopened, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reusableOrigin(reopened, "Fast", "test"); got != "https://github.com/test/Fast.git" {
		t.Fatalf("reusableOrigin = %q", got)
	}
	if got := reusableOrigin(reopened, "Other", "test"); got != "" {
		t.Fatalf("different name must not reuse, got %q", got)
	}
	if got := reusableOrigin(reopened, "Fast", "someoneelse"); got != "" {
		t.Fatalf("different owner must not reuse, got %q", got)
	}
	_ = repo
}

// The by-hand config rewrite keeps other sections and points
// origin at the new URL.
func TestSetRemotePlain(t *testing.T) {
	dir, _, repo, _ := pushFixture(t)
	if err := setRemotePlain(dir, "https://github.com/test/Fast.git"); err != nil {
		t.Fatal(err)
	}
	reopened, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := reopened.Remote("origin")
	if err != nil {
		t.Fatal(err)
	}
	if got := remote.Config().URLs[0]; got != "https://github.com/test/Fast.git" {
		t.Fatalf("origin = %q", got)
	}
	if len(remote.Config().Fetch) == 0 {
		t.Fatal("fetch refspec must be written")
	}
	_ = repo
	data, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "[core]") {
		t.Fatal("core section must survive the rewrite")
	}
}
