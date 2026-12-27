package commands

// Branch switching that survives shared storage. On the phone
// projects live in Download/Aixfy, where the FUSE layer refuses
// some of go-git's checkout steps (chmod, symlink) with
// "function not implemented" — the switch died halfway, HEAD
// already moved, files half-written. When that happens the
// switch is finished by hand with plain file writes, the same
// trick cloneViaTemp uses, and the index is rebuilt to match.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// storageRefused reports a checkout failure shared storage
// caused, where finishing by hand can still succeed.
func storageRefused(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, text := range []string{
		"function not implemented",
		"operation not permitted",
		"permission denied",
		"not supported",
	} {
		if strings.Contains(msg, text) {
			return true
		}
	}
	return false
}

// switchBranch moves HEAD and the working tree to name, creating
// the local branch from origin/name when only the remote exists.
// Uncommitted work that the switch would overwrite stops it with
// a clear message, like VS Code; other uncommitted work rides
// along untouched.
func switchBranch(repo *git.Repository, wt *git.Worktree, name string) error {
	target, create, err := resolveBranch(repo, name)
	if err != nil {
		return err
	}
	oldFiles, err := treeFiles(repo, headHash(repo))
	if err != nil {
		return err
	}
	newFiles, err := treeFiles(repo, target)
	if err != nil {
		return err
	}
	if err := checkSwitchConflicts(repo, wt, oldFiles, newFiles); err != nil {
		return err
	}
	opts := &git.CheckoutOptions{
		Branch: plumbing.NewBranchReferenceName(name),
		Create: create,
	}
	if create {
		// Hash with Create names the new branch's commit; Hash
		// without it would detach HEAD instead of switching.
		opts.Hash = target
	}
	err = wt.Checkout(opts)
	if err == nil {
		return nil
	}
	// go-git's merge reset also refuses any unstaged change at
	// all, even one the switch would not touch. Our conflict
	// check already passed, so finish by hand and let that
	// work ride along, like VS Code.
	if !storageRefused(err) &&
		!strings.Contains(err.Error(), "unstaged changes") {
		return fmt.Errorf("could not switch to branch %q: %v", name, err)
	}
	if ferr := finishSwitchByHand(repo, wt, name, target, oldFiles, newFiles); ferr != nil {
		return fmt.Errorf("could not switch to branch %q: %v", name, ferr)
	}
	return nil
}

// resolveBranch finds the commit name points at: the local
// branch, else origin/name (created locally on switch).
func resolveBranch(repo *git.Repository, name string) (plumbing.Hash, bool, error) {
	if ref, err := repo.Reference(
		plumbing.NewBranchReferenceName(name), true); err == nil {
		return ref.Hash(), false, nil
	}
	if ref, err := repo.Reference(
		plumbing.NewRemoteReferenceName("origin", name), true); err == nil {
		return ref.Hash(), true, nil
	}
	return plumbing.ZeroHash, false,
		fmt.Errorf("branch %q does not exist here or on origin", name)
}

func headHash(repo *git.Repository) plumbing.Hash {
	head, err := repo.Head()
	if err != nil {
		return plumbing.ZeroHash
	}
	return head.Hash()
}

// treeFiles maps every path in a commit to its entry.
func treeFiles(repo *git.Repository, hash plumbing.Hash) (map[string]*object.TreeEntry, error) {
	files := map[string]*object.TreeEntry{}
	if hash.IsZero() {
		return files, nil
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	err = tree.Files().ForEach(func(file *object.File) error {
		entry, ferr := tree.FindEntry(file.Name)
		if ferr != nil {
			return ferr
		}
		files[file.Name] = entry
		return nil
	})
	return files, err
}

// checkSwitchConflicts refuses when uncommitted work sits on a
// file the switch would change, add or delete.
func checkSwitchConflicts(repo *git.Repository, wt *git.Worktree, oldFiles, newFiles map[string]*object.TreeEntry) error {
	status, err := gitStatusSafe(repo, wt)
	if err != nil {
		return err
	}
	var conflicts []string
	for path, state := range status {
		if state.Staging == git.Unmodified && state.Worktree == git.Unmodified {
			continue
		}
		oldEntry, inOld := oldFiles[path]
		newEntry, inNew := newFiles[path]
		changed := inOld != inNew ||
			(inOld && inNew && oldEntry.Hash != newEntry.Hash)
		if changed {
			conflicts = append(conflicts, path)
		}
	}
	if len(conflicts) == 0 {
		return nil
	}
	sort.Strings(conflicts)
	return fmt.Errorf("switching would overwrite uncommitted changes in %s — commit or discard them first",
		strings.Join(conflicts, ", "))
}

// finishSwitchByHand completes a switch go-git could not: plain
// writes for the files that differ, plain deletes for the files
// the new branch does not have, a rebuilt index, HEAD on the
// branch. Symlinks become regular files holding the link text,
// which is all shared storage allows.
func finishSwitchByHand(repo *git.Repository, wt *git.Worktree, name string,
	target plumbing.Hash, oldFiles, newFiles map[string]*object.TreeEntry) error {
	root := wt.Filesystem.Root()
	commit, err := repo.CommitObject(target)
	if err != nil {
		return err
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}
	for path := range oldFiles {
		if _, kept := newFiles[path]; kept {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(path))
		_ = os.Remove(full)
		pruneEmptyDirs(root, filepath.Dir(full))
	}
	for path, entry := range newFiles {
		if old, same := oldFiles[path]; same && old.Hash == entry.Hash {
			continue
		}
		file, ferr := tree.File(path)
		if ferr != nil {
			return ferr
		}
		contents, ferr := file.Contents()
		if ferr != nil {
			return ferr
		}
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		_ = os.Remove(full)
		if err := writeFilePlain(full, []byte(contents)); err != nil {
			return err
		}
	}
	if err := rebuildIndex(repo, root, oldFiles, newFiles); err != nil {
		return err
	}
	// Plain writes, not SetReference: go-git locks the ref
	// file with flock, which shared storage refuses — the same
	// refusal that brought us here.
	branch := plumbing.NewBranchReferenceName(name)
	if _, err := repo.Reference(branch, false); err != nil {
		if err := writeRefPlain(root, branch, target); err != nil {
			return err
		}
	}
	gitDir := findGitDir(root)
	if gitDir == "" {
		return fmt.Errorf("could not find the .git folder here")
	}
	return writeFilePlain(filepath.Join(gitDir, "HEAD"),
		[]byte("ref: "+branch.String()+"\n"))
}

// rebuildIndex writes an index matching the new branch. Staged
// work the switch did not touch survives: an entry staged on
// top of either branch, or for a file in neither, is kept.
func rebuildIndex(repo *git.Repository, root string,
	oldFiles, files map[string]*object.TreeEntry) error {
	idx, err := repo.Storer.Index()
	if err != nil {
		idx = &index.Index{Version: 2}
	}
	staged := map[string]*index.Entry{}
	kept := idx.Entries[:0]
	for _, entry := range idx.Entries {
		oldEntry, inOld := oldFiles[entry.Name]
		newEntry, inNew := files[entry.Name]
		switch {
		case !inOld && !inNew:
			kept = append(kept, entry)
		case inNew && inOld && entry.Hash != newEntry.Hash &&
			entry.Hash != oldEntry.Hash:
			// Staged change on a file both branches carry.
			staged[entry.Name] = entry
		}
	}
	idx.Entries = kept
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		entry := files[path]
		mode := entry.Mode
		if mode == filemode.Symlink {
			mode = filemode.Regular
		}
		if stagedEntry, ok := staged[path]; ok {
			idx.Entries = append(idx.Entries, stagedEntry)
			continue
		}
		indexEntry := &index.Entry{Name: path, Hash: entry.Hash, Mode: mode}
		if info, serr := os.Stat(filepath.Join(root, filepath.FromSlash(path))); serr == nil {
			indexEntry.ModifiedAt = info.ModTime()
			indexEntry.Size = uint32(info.Size())
		}
		idx.Entries = append(idx.Entries, indexEntry)
	}
	sort.Slice(idx.Entries, func(i, j int) bool {
		return idx.Entries[i].Name < idx.Entries[j].Name
	})
	return repo.Storer.SetIndex(idx)
}

func pruneEmptyDirs(root, dir string) {
	for dir != root && strings.HasPrefix(dir, root) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
