package commands

// Push that survives shared storage. go-git's push sends the
// pack first and only then updates the local tracking ref
// (refs/remotes/origin/<branch>), and that update locks the ref
// file with flock — which Android's shared-storage FUSE layer
// refuses with "function not implemented". The push had already
// landed on GitHub, but the app showed a failure (phone report
// 2026-12-27, Fast repo: Initial commit and every file were on
// GitHub). So a storage refusal during push is never shown as a
// failed push until we check: if the remote branch already
// points at our commit, the push succeeded and the tracking ref
// is written with a plain write. If it did not land, the push
// is retried from a temp copy of .git, where flock works.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
)

// Test seams: the sandbox has no shared storage, so tests fake
// the refusal the phone hits.
var gitPushOnce = func(repo *git.Repository, opts *git.PushOptions) error {
	return repo.Push(opts)
}

var gitFetchOnce = func(repo *git.Repository, opts *git.FetchOptions) error {
	return repo.Fetch(opts)
}

// pushSafe pushes the current branch to origin. It returns
// git.NoErrAlreadyUpToDate when there was nothing to send.
func pushSafe(repo *git.Repository) error {
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	root := wt.Filesystem.Root()
	head, err := repo.Head()
	if err != nil {
		return fmt.Errorf("make a first commit before pushing")
	}
	branch := head.Name().Short()
	tracking := plumbing.NewRemoteReferenceName("origin", branch)
	opts := &git.PushOptions{
		RemoteName: "origin", Auth: gitAuth(), Progress: os.Stdout,
		RefSpecs: []config.RefSpec{config.RefSpec(
			"refs/heads/" + branch + ":refs/heads/" + branch)},
	}
	err = gitPushOnce(repo, opts)
	if err == git.NoErrAlreadyUpToDate {
		// An earlier push may have landed while its tracking
		// ref update was refused; heal the missing ref so the
		// app does not keep showing the branch as unpublished.
		_ = writeRefPlain(root, tracking, head.Hash())
		return err
	}
	if err == nil {
		return nil
	}
	if !storageRefused(err) {
		return err
	}
	healGitDir(root)
	if remoteBranchAt(repo, branch, head.Hash()) {
		// The pack landed; only the local tracking ref was
		// refused. Finish it by hand and report success.
		_ = writeRefPlain(root, tracking, head.Hash())
		return nil
	}
	// It really did not land: push from a temp copy of .git,
	// where the ref lock works, then write the tracking ref
	// back here with a plain write.
	if terr := pushViaTemp(root, branch); terr != nil &&
		terr != git.NoErrAlreadyUpToDate {
		if storageRefused(terr) &&
			remoteBranchAt(repo, branch, head.Hash()) {
			_ = writeRefPlain(root, tracking, head.Hash())
			return nil
		}
		return terr
	}
	_ = writeRefPlain(root, tracking, head.Hash())
	return nil
}

// remoteBranchAt reports whether origin's branch already points
// at hash, by asking the remote directly.
func remoteBranchAt(repo *git.Repository, branch string, hash plumbing.Hash) bool {
	remote, err := repo.Remote("origin")
	if err != nil {
		return false
	}
	refs, err := remote.List(&git.ListOptions{Auth: gitAuth()})
	if err != nil {
		return false
	}
	want := plumbing.NewBranchReferenceName(branch)
	for _, ref := range refs {
		if ref.Name() == want {
			return ref.Hash() == hash
		}
	}
	return false
}

// pushViaTemp copies .git into the temp dir (app-private on the
// phone) and pushes from there. Only the fallback path pays
// the copy; the common refusal already landed and never gets
// here.
func pushViaTemp(root, branch string) error {
	gitDir := findGitDir(root)
	if gitDir == "" {
		return fmt.Errorf("could not find the .git folder here")
	}
	tmp, err := os.MkdirTemp("", "aixfy-push-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	staged := filepath.Join(tmp, "repo")
	if err := copyTree(gitDir, filepath.Join(staged, ".git")); err != nil {
		return err
	}
	repo, err := git.PlainOpen(staged)
	if err != nil {
		return err
	}
	return repo.Push(&git.PushOptions{
		RemoteName: "origin", Auth: gitAuth(), Progress: os.Stdout,
		RefSpecs: []config.RefSpec{config.RefSpec(
			"refs/heads/" + branch + ":refs/heads/" + branch)},
	})
}

// fetchSafe is repo.Fetch with the same healing: fetch also
// updates tracking refs under flock after downloading, so a
// refusal there must not fail a pull whose objects arrived.
// The tracking refs are written plain from the remote's own
// listing, but only when the commit objects really are here.
func fetchSafe(repo *git.Repository, root string) error {
	err := gitFetchOnce(repo, &git.FetchOptions{
		RemoteName: "origin", Auth: gitAuth(), Progress: os.Stdout})
	if err == nil || err == git.NoErrAlreadyUpToDate {
		return err
	}
	if !storageRefused(err) {
		return err
	}
	healGitDir(root)
	remote, rerr := repo.Remote("origin")
	if rerr != nil {
		return err
	}
	refs, lerr := remote.List(&git.ListOptions{Auth: gitAuth()})
	if lerr != nil {
		return err
	}
	wrote := false
	for _, ref := range refs {
		branch, ok := strings.CutPrefix(ref.Name().String(), "refs/heads/")
		if !ok || ref.Hash().IsZero() {
			continue
		}
		if _, cerr := repo.CommitObject(ref.Hash()); cerr != nil {
			// The objects never arrived, so this refusal was
			// not just the tracking ref. Keep the real error.
			return err
		}
		if werr := writeRefPlain(root,
			plumbing.NewRemoteReferenceName("origin", branch),
			ref.Hash()); werr != nil {
			return err
		}
		wrote = true
	}
	if !wrote {
		return err
	}
	return nil
}

// setOriginRemote points origin at url, finishing by hand when
// storage refuses go-git's config write.
func setOriginRemote(repo *git.Repository, root, url string) error {
	_ = repo.DeleteRemote("origin")
	if _, err := repo.CreateRemote(&config.RemoteConfig{
		Name: "origin", URLs: []string{url},
	}); err != nil {
		if !storageRefused(err) {
			return err
		}
		return setRemotePlain(root, url)
	}
	return nil
}

// setRemotePlain rewrites the [remote "origin"] section of
// .git/config with a plain write, keeping every other section.
func setRemotePlain(root, url string) error {
	gitDir := findGitDir(root)
	if gitDir == "" {
		return fmt.Errorf("could not find the .git folder here")
	}
	configPath := filepath.Join(gitDir, "config")
	var kept []string
	if data, err := os.ReadFile(configPath); err == nil {
		inOrigin := false
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "[") {
				inOrigin = trimmed == `[remote "origin"]`
			}
			if !inOrigin {
				kept = append(kept, line)
			}
		}
	}
	text := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	if text != "" {
		text += "\n"
	}
	text += "[remote \"origin\"]\n\turl = " + url +
		"\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"
	return writeFilePlain(configPath, []byte(text))
}

// reusableOrigin returns the origin URL when it already points
// at a repository with this name on the connected account, so
// a publish retry pushes there instead of creating a new one.
func reusableOrigin(repo *git.Repository, name, user string) string {
	remote, err := repo.Remote("origin")
	if err != nil || len(remote.Config().URLs) == 0 {
		return ""
	}
	existing := remote.Config().URLs[0]
	if originRepoName(existing) != name {
		return ""
	}
	if user != "" && !strings.EqualFold(originOwner(existing), user) {
		return ""
	}
	return existing
}

// originRepoName is the repository name in a remote URL:
// https://github.com/owner/Fast.git -> Fast.
func originRepoName(url string) string {
	url = strings.TrimSuffix(strings.TrimSpace(url), "/")
	url = strings.TrimSuffix(url, ".git")
	if i := strings.LastIndexAny(url, "/:"); i >= 0 {
		url = url[i+1:]
	}
	return url
}

// originOwner is the account in a GitHub remote URL, or ""
// when the URL does not carry one.
func originOwner(url string) string {
	url = strings.TrimSuffix(strings.TrimSpace(url), "/")
	url = strings.TrimSuffix(url, ".git")
	parts := strings.Split(url, "/")
	if len(parts) >= 2 {
		owner := parts[len(parts)-2]
		if i := strings.LastIndex(owner, ":"); i >= 0 {
			owner = owner[i+1:]
		}
		return owner
	}
	return ""
}
