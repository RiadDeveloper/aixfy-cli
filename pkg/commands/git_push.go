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
//
// Before pushing it looks at where the remote branch actually
// is. An earlier landed push whose tracking ref was refused
// left local state guessing, and the next push died with a
// raw "non-fast-forward update" (phone report 2026-12-27).
// Now: already there means heal the tracking ref and say up
// to date; behind or diverged means stop with the Sync path
// in plain words, never the raw error.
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
	if done, err := checkRemoteBeforePush(repo, root, branch, head.Hash()); done {
		return err
	}
	opts := &git.PushOptions{
		RemoteName: "origin", Auth: gitAuth(), Progress: os.Stdout,
		RefSpecs: []config.RefSpec{config.RefSpec(
			"refs/heads/" + branch + ":refs/heads/" + branch)},
	}
	err = gitPushOnce(repo, opts)
	if err == git.NoErrAlreadyUpToDate {
		ensureTracking(root, branch, head.Hash())
		return err
	}
	if err == nil {
		ensureTracking(root, branch, head.Hash())
		return nil
	}
	if isNonFastForward(err) {
		return nonFastForwardError(branch)
	}
	if !storageRefused(err) {
		return err
	}
	healGitDir(root)
	if remoteBranchAt(repo, branch, head.Hash()) {
		// The pack landed; only the local tracking ref was
		// refused. Finish it by hand and report success.
		ensureTracking(root, branch, head.Hash())
		return nil
	}
	// It really did not land: push from a temp copy of .git,
	// where the ref lock works, then write the tracking ref
	// back here with a plain write.
	if terr := pushViaTemp(root, branch); terr != nil &&
		terr != git.NoErrAlreadyUpToDate {
		if isNonFastForward(terr) {
			return nonFastForwardError(branch)
		}
		if storageRefused(terr) &&
			remoteBranchAt(repo, branch, head.Hash()) {
			ensureTracking(root, branch, head.Hash())
			return nil
		}
		return terr
	}
	ensureTracking(root, branch, head.Hash())
	return nil
}

// checkRemoteBeforePush compares HEAD with the remote branch.
// done=true means pushSafe must return err as-is: already up
// to date, behind, or diverged. A remote it cannot read does
// not block the push; the push itself surfaces that error.
func checkRemoteBeforePush(repo *git.Repository, root, branch string,
	headHash plumbing.Hash) (bool, error) {
	remote, err := repo.Remote("origin")
	if err != nil {
		return false, nil
	}
	refs, err := remote.List(&git.ListOptions{Auth: gitAuth()})
	if err != nil {
		return false, nil
	}
	want := plumbing.NewBranchReferenceName(branch)
	var remoteHash plumbing.Hash
	for _, ref := range refs {
		if ref.Name() == want {
			remoteHash = ref.Hash()
			break
		}
	}
	if remoteHash.IsZero() {
		return false, nil // first push: nothing there yet
	}
	if remoteHash == headHash {
		ensureTracking(root, branch, headHash)
		return true, git.NoErrAlreadyUpToDate
	}
	// The remote moved since our last tracking write. Fetch
	// its objects (healing tracking on the way) so ancestry
	// can be judged honestly instead of guessed.
	if _, err := repo.CommitObject(remoteHash); err != nil {
		if ferr := fetchSafe(repo, root); ferr != nil &&
			ferr != git.NoErrAlreadyUpToDate {
			return true, ferr
		}
	}
	remoteCommit, err := repo.CommitObject(remoteHash)
	if err != nil {
		return true, nonFastForwardError(branch)
	}
	headCommit, err := repo.CommitObject(headHash)
	if err != nil {
		return false, nil
	}
	if ahead, err := remoteCommit.IsAncestor(headCommit); err == nil && ahead {
		// Fast-forward: tracking first reflects where the
		// remote is now, then the push moves both together.
		_ = writeRefPlain(root,
			plumbing.NewRemoteReferenceName("origin", branch), remoteHash)
		return false, nil
	}
	_ = writeRefPlain(root,
		plumbing.NewRemoteReferenceName("origin", branch), remoteHash)
	if behind, err := headCommit.IsAncestor(remoteCommit); err == nil && behind {
		return true, fmt.Errorf("GitHub has newer commits on %s that are not on this phone yet, so the push was stopped to protect them. Tap Sync (Pull + Push) to bring them in first, then your commits will push", branch)
	}
	return true, fmt.Errorf("%s on GitHub and %s here have both moved in different directions, so the push was stopped to protect both. Tap Sync (Pull + Push) first; if it says they cannot be combined automatically, the two histories need merging before pushing", branch, branch)
}

func isNonFastForward(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "non-fast-forward")
}

// nonFastForwardError is the plain-words path out, for the
// race where the remote moved between the check and the push.
func nonFastForwardError(branch string) error {
	return fmt.Errorf("GitHub's %s has commits that are not on this phone yet, so the push was stopped to protect them. Tap Sync (Pull + Push) to bring them in first, then push again", branch)
}

// ensureTracking writes the tracking ref and the branch
// upstream with plain writes, so a first publish leaves the
// branch properly connected even when flock is refused.
// Best effort: the push already landed either way.
func ensureTracking(root, branch string, hash plumbing.Hash) {
	_ = writeRefPlain(root,
		plumbing.NewRemoteReferenceName("origin", branch), hash)
	_ = writeConfigSection(root, `[branch "`+branch+`"]`,
		"\tremote = origin\n\tmerge = refs/heads/"+branch+"\n")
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
	return writeConfigSection(root, `[remote "origin"]`,
		"\turl = "+url+"\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n")
}

// writeConfigSection replaces one section of .git/config with
// a plain write, keeping every other section untouched.
func writeConfigSection(root, header, body string) error {
	gitDir := findGitDir(root)
	if gitDir == "" {
		return fmt.Errorf("could not find the .git folder here")
	}
	configPath := filepath.Join(gitDir, "config")
	var kept []string
	if data, err := os.ReadFile(configPath); err == nil {
		inSection := false
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "[") {
				inSection = trimmed == header
			}
			if !inSection {
				kept = append(kept, line)
			}
		}
	}
	text := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	if text != "" {
		text += "\n"
	}
	text += header + "\n" + body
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
