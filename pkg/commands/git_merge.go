package commands

// Pull that really merges. go-git's Pull only fast-forwards,
// so when GitHub and the phone both had commits, Sync died
// and push kept saying "tap Sync first" with nowhere to go
// (phone report 2026-12-29, plus a raw "reference not found"
// when the remote branch or tracking ref was missing).
// pullSafe fetches, heals the tracking ref, fast-forwards
// when it can, and otherwise does a three-way merge by hand
// with plain writes: clean merges become a merge commit so
// the next push goes through, conflicts are written into the
// files with markers and named, with MERGE_HEAD recorded so
// the user's resolving commit joins both histories.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// gitAuthor is the commit identity: app env first, then the
// repo config, then the GitHub username form.
func gitAuthor(repo *git.Repository) (string, string) {
	name := strings.TrimSpace(os.Getenv("AIXFY_GIT_NAME"))
	email := strings.TrimSpace(os.Getenv("AIXFY_GIT_EMAIL"))
	if name == "" || email == "" {
		if cfg, err := repo.Config(); err == nil {
			if name == "" {
				name = cfg.User.Name
			}
			if email == "" {
				email = cfg.User.Email
			}
		}
	}
	if name == "" {
		name = strings.TrimSpace(os.Getenv("AIXFY_GIT_USER"))
	}
	if email == "" && name != "" {
		email = name + "@users.noreply.github.com"
	}
	return name, email
}

// pullSafe pulls origin's current branch into HEAD, merging
// when both sides moved. No raw reference errors: a missing
// remote branch or tracking ref is healed or explained.
func pullSafe(repo *git.Repository, wt *git.Worktree) error {
	root := wt.Filesystem.Root()
	branch := currentBranchName(repo)
	if branch == "" {
		branch = "main"
	}
	remote, err := repo.Remote("origin")
	if err != nil {
		return fmt.Errorf("this project is not connected to a GitHub repository yet, so there is nothing to pull. Create or connect a repository first, then Sync will work")
	}
	refs, err := remote.List(&git.ListOptions{Auth: gitAuth()})
	if err != nil && !strings.Contains(strings.ToLower(err.Error()),
		"repository is empty") &&
		!strings.Contains(strings.ToLower(err.Error()),
			"reference not found") {
		return err
	}
	var remoteHash plumbing.Hash
	for _, ref := range refs {
		if ref.Name() == plumbing.NewBranchReferenceName(branch) {
			remoteHash = ref.Hash()
			break
		}
	}
	if remoteHash.IsZero() {
		// The branch does not exist on GitHub yet (empty
		// repository, or it was deleted there). A stale
		// tracking ref pointing nowhere is what produced
		// the raw "reference not found"; remove it and say
		// the real next step.
		if gitDir := findGitDir(root); gitDir != "" {
			_ = os.Remove(filepath.Join(gitDir, "refs",
				"remotes", "origin", filepath.FromSlash(branch)))
		}
		return fmt.Errorf("GitHub has no %s branch yet, so there is nothing to pull. Tap Push first to send this project's commits there", branch)
	}
	if err := fetchSafe(repo, root); err != nil &&
		err != git.NoErrAlreadyUpToDate {
		if strings.Contains(strings.ToLower(err.Error()),
			"reference not found") {
			healGitDir(root)
		} else {
			return err
		}
	}
	// Tracking always ends up naming where GitHub really is.
	_ = writeRefPlain(root,
		plumbing.NewRemoteReferenceName("origin", branch), remoteHash)

	head, headErr := repo.Head()
	if headErr != nil {
		// No commit here yet: adopt GitHub's branch whole.
		remoteFiles, err := treeFiles(repo, remoteHash)
		if err != nil {
			return err
		}
		if err := checkAdoptConflicts(repo, root, remoteFiles); err != nil {
			return err
		}
		if err := applyTreeChanges(repo, root,
			map[string]*object.TreeEntry{}, remoteFiles); err != nil {
			return err
		}
		if err := rebuildIndex(repo, root,
			map[string]*object.TreeEntry{}, remoteFiles); err != nil {
			return err
		}
		return writeRefPlain(root,
			plumbing.NewBranchReferenceName(branch), remoteHash)
	}
	if head.Hash() == remoteHash {
		return git.NoErrAlreadyUpToDate
	}
	headCommit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return err
	}
	remoteCommit, err := repo.CommitObject(remoteHash)
	if err != nil {
		return err
	}
	if ahead, err := remoteCommit.IsAncestor(headCommit); err == nil && ahead {
		return git.NoErrAlreadyUpToDate
	}
	if behind, err := headCommit.IsAncestor(remoteCommit); err == nil && behind {
		oldFiles, err := treeFiles(repo, head.Hash())
		if err != nil {
			return err
		}
		newFiles, err := treeFiles(repo, remoteHash)
		if err != nil {
			return err
		}
		if err := checkSwitchConflicts(repo, wt, oldFiles, newFiles); err != nil {
			return err
		}
		if err := finishSwitchByHand(repo, wt, branch, remoteHash,
			oldFiles, newFiles); err != nil {
			return err
		}
		return writeRefPlain(root, head.Name(), remoteHash)
	}
	return mergeRemote(repo, wt, branch, head.Hash(), remoteHash)
}

// mergeRemote three-way merges origin/branch into HEAD.
func mergeRemote(repo *git.Repository, wt *git.Worktree, branch string,
	headHash, remoteHash plumbing.Hash) error {
	root := wt.Filesystem.Root()
	headCommit, err := repo.CommitObject(headHash)
	if err != nil {
		return err
	}
	remoteCommit, err := repo.CommitObject(remoteHash)
	if err != nil {
		return err
	}
	baseFiles := map[string]*object.TreeEntry{}
	if bases, err := headCommit.MergeBase(remoteCommit); err == nil &&
		len(bases) > 0 {
		if baseFiles, err = treeFiles(repo, bases[0].Hash); err != nil {
			return err
		}
	}
	ours, err := treeFiles(repo, headHash)
	if err != nil {
		return err
	}
	theirs, err := treeFiles(repo, remoteHash)
	if err != nil {
		return err
	}

	merged := map[string]*object.TreeEntry{}
	var conflicts []string
	for path := range unionPaths(baseFiles, ours, theirs) {
		base, oursEntry, theirsEntry :=
			baseFiles[path], ours[path], theirs[path]
		switch {
		case sameEntry(oursEntry, theirsEntry):
			if oursEntry != nil {
				merged[path] = oursEntry
			}
		case sameEntry(base, oursEntry):
			if theirsEntry != nil {
				merged[path] = theirsEntry
			}
		case sameEntry(base, theirsEntry):
			if oursEntry != nil {
				merged[path] = oursEntry
			}
		default:
			conflicts = append(conflicts, path)
			if oursEntry != nil {
				merged[path] = oursEntry
			}
		}
	}
	sort.Strings(conflicts)

	// Uncommitted work on a file the merge would touch stops
	// it before anything is written.
	if err := checkMergeDirty(repo, wt, ours, merged, conflicts); err != nil {
		return err
	}

	// A clean merge needs an author for its commit. Check
	// before writing anything: failing after the files land
	// leaves them looking like uncommitted changes, and the
	// next Sync then refuses to touch them.
	var name, email string
	if len(conflicts) == 0 {
		name, email = gitAuthor(repo)
		if name == "" {
			return fmt.Errorf("no author name: connect GitHub in the app first, then tap Sync again")
		}
	}

	if err := applyTreeChanges(repo, root, ours, merged); err != nil {
		return err
	}
	if len(conflicts) > 0 {
		for _, path := range conflicts {
			if err := writeConflictFile(repo, root, path,
				ours[path], theirs[path]); err != nil {
				return err
			}
		}
		if err := rebuildIndex(repo, root, ours, merged); err != nil {
			return err
		}
		gitDir := findGitDir(root)
		if gitDir != "" {
			_ = writeFilePlain(filepath.Join(gitDir, "MERGE_HEAD"),
				[]byte(remoteHash.String()+"\n"))
			_ = writeFilePlain(filepath.Join(gitDir, "MERGE_MSG"),
				[]byte("Merge origin/"+branch+"\n"))
		}
		return fmt.Errorf("GitHub and this phone both changed %s, so they could not be combined automatically. Open %s, keep the parts you want and delete the <<<<<<<, ======= and >>>>>>> marker lines, then Commit and tap Sync again. Nothing was pushed yet",
			strings.Join(conflicts, ", "),
			joinOr(conflicts))
	}

	entries := make([]*index.Entry, 0, len(merged))
	for path, entry := range merged {
		mode := entry.Mode
		if mode == filemode.Symlink {
			mode = filemode.Regular
		}
		entries = append(entries, &index.Entry{
			Name: path, Hash: entry.Hash, Mode: mode})
	}
	treeHash, err := writeIndexTree(repo, entries, "")
	if err != nil {
		return err
	}
	now := time.Now()
	commit := &object.Commit{
		Author:       object.Signature{Name: name, Email: email, When: now},
		Committer:    object.Signature{Name: name, Email: email, When: now},
		Message:      "Merge origin/" + branch + "\n",
		TreeHash:     treeHash,
		ParentHashes: []plumbing.Hash{headHash, remoteHash},
	}
	obj := &plumbing.MemoryObject{}
	if err := commit.Encode(obj); err != nil {
		return err
	}
	hash, err := repo.Storer.SetEncodedObject(obj)
	if err != nil {
		return err
	}
	if err := rebuildIndex(repo, root, ours, merged); err != nil {
		return err
	}
	clearMergeState(root)
	return writeRefPlain(root,
		plumbing.NewBranchReferenceName(branch), hash)
}

func unionPaths(maps ...map[string]*object.TreeEntry) map[string]bool {
	paths := map[string]bool{}
	for _, m := range maps {
		for path := range m {
			paths[path] = true
		}
	}
	return paths
}

func sameEntry(a, b *object.TreeEntry) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Hash == b.Hash && a.Mode == b.Mode
}

func joinOr(paths []string) string {
	if len(paths) == 1 {
		return "that file"
	}
	return "those files"
}

// checkMergeDirty refuses when uncommitted work sits on a
// path the merge changes or conflicts on.
func checkMergeDirty(repo *git.Repository, wt *git.Worktree,
	ours, merged map[string]*object.TreeEntry, conflicts []string) error {
	status, err := gitStatusSafe(repo, wt)
	if err != nil {
		return err
	}
	touched := map[string]bool{}
	for path := range unionPaths(ours, merged) {
		if !sameEntry(ours[path], merged[path]) {
			touched[path] = true
		}
	}
	for _, path := range conflicts {
		touched[path] = true
	}
	var dirty []string
	for path, state := range status {
		if state.Staging == git.Unmodified &&
			state.Worktree == git.Unmodified {
			continue
		}
		if touched[path] {
			dirty = append(dirty, path)
		}
	}
	if len(dirty) == 0 {
		return nil
	}
	sort.Strings(dirty)
	return fmt.Errorf("Sync would overwrite uncommitted changes in %s. Commit or discard them first, then tap Sync again",
		strings.Join(dirty, ", "))
}

// checkAdoptConflicts refuses the first pull into a project
// with no commit yet when a local file (on disk or staged)
// already sits where GitHub's branch has a different one.
// Adopting writes GitHub's files plain, so without this the
// local work vanished with no warning. A local file that is
// already identical is fine.
func checkAdoptConflicts(repo *git.Repository, root string,
	remoteFiles map[string]*object.TreeEntry) error {
	var conflicts []string
	for path, entry := range remoteFiles {
		full := filepath.Join(root, filepath.FromSlash(path))
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		contents, err := blobContents(repo, entry.Hash)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, contents) {
			conflicts = append(conflicts, path)
		}
	}
	if idx, err := repo.Storer.Index(); err == nil {
		for _, staged := range idx.Entries {
			entry, ok := remoteFiles[staged.Name]
			if ok && staged.Hash != entry.Hash &&
				!containsString(conflicts, staged.Name) {
				conflicts = append(conflicts, staged.Name)
			}
		}
	}
	if len(conflicts) == 0 {
		return nil
	}
	sort.Strings(conflicts)
	return fmt.Errorf("Sync would overwrite your local %s with the version from GitHub, and this project has no commit yet to keep it safe. Commit your files first, or rename them, then tap Sync again",
		strings.Join(conflicts, ", "))
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// applyTreeChanges writes merged files over ours with plain
// writes and deletes what merged no longer has.
func applyTreeChanges(repo *git.Repository, root string,
	from, to map[string]*object.TreeEntry) error {
	for path := range from {
		if _, kept := to[path]; kept {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(path))
		_ = os.Remove(full)
		pruneEmptyDirs(root, filepath.Dir(full))
	}
	for path, entry := range to {
		if sameEntry(from[path], entry) {
			continue
		}
		contents, err := blobContents(repo, entry.Hash)
		if err != nil {
			return err
		}
		full := filepath.Join(root, filepath.FromSlash(path))
		_ = os.Remove(full)
		if err := writeFilePlain(full, contents); err != nil {
			return err
		}
	}
	return nil
}

func blobContents(repo *git.Repository, hash plumbing.Hash) ([]byte, error) {
	blob, err := repo.BlobObject(hash)
	if err != nil {
		return nil, err
	}
	reader, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

// writeConflictFile leaves both versions in the file with
// the usual markers, so the user edits one file and commits.
func writeConflictFile(repo *git.Repository, root, path string,
	ours, theirs *object.TreeEntry) error {
	var oursText, theirsText []byte
	var err error
	if ours != nil {
		if oursText, err = blobContents(repo, ours.Hash); err != nil {
			return err
		}
	}
	if theirs != nil {
		if theirsText, err = blobContents(repo, theirs.Hash); err != nil {
			return err
		}
	}
	var b strings.Builder
	b.WriteString("<<<<<<< this phone\n")
	b.Write(oursText)
	if len(oursText) > 0 && !strings.HasSuffix(string(oursText), "\n") {
		b.WriteString("\n")
	}
	b.WriteString("=======\n")
	b.Write(theirsText)
	if len(theirsText) > 0 && !strings.HasSuffix(string(theirsText), "\n") {
		b.WriteString("\n")
	}
	b.WriteString(">>>>>>> GitHub\n")
	full := filepath.Join(root, filepath.FromSlash(path))
	_ = os.Remove(full)
	return writeFilePlain(full, []byte(b.String()))
}

// mergeHeadHash is the recorded other side of an unfinished
// merge, or zero when there is none.
func mergeHeadHash(root string) plumbing.Hash {
	gitDir := findGitDir(root)
	if gitDir == "" {
		return plumbing.ZeroHash
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "MERGE_HEAD"))
	if err != nil {
		return plumbing.ZeroHash
	}
	text := strings.TrimSpace(string(data))
	if !plumbing.IsHash(text) {
		return plumbing.ZeroHash
	}
	return plumbing.NewHash(text)
}

func clearMergeState(root string) {
	gitDir := findGitDir(root)
	if gitDir == "" {
		return
	}
	_ = os.Remove(filepath.Join(gitDir, "MERGE_HEAD"))
	_ = os.Remove(filepath.Join(gitDir, "MERGE_MSG"))
}
