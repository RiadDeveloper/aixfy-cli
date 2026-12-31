package commands

// Healing for git on shared storage. Two phone failures drove
// this file: "ref file is empty" (a loose ref truncated to zero
// bytes, probably a write the FUSE layer cut short) and
// "function not implemented" (chmod/symlink/rename steps the
// FUSE layer refuses). Branch switch already finishes by hand;
// everything else gets the same treatment here: heal what is
// broken, retry, and fall back to plain file writes so no git
// action dies with a raw storage error.

import (
	"fmt"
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

// findGitDir locates the .git directory for dir or a parent,
// following a gitdir: file when present.
func findGitDir(dir string) string {
	if dir == "" {
		dir = getCwd()
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	for {
		candidate := filepath.Join(abs, ".git")
		if info, err := os.Stat(candidate); err == nil {
			if info.IsDir() {
				return candidate
			}
			if data, err := os.ReadFile(candidate); err == nil {
				text := strings.TrimSpace(string(data))
				if rest, ok := strings.CutPrefix(text, "gitdir:"); ok {
					target := strings.TrimSpace(rest)
					if !filepath.IsAbs(target) {
						target = filepath.Join(abs, target)
					}
					return filepath.Clean(target)
				}
			}
			return ""
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return ""
		}
		abs = parent
	}
}

// healGitDir repairs the damage shared storage does to a .git
// folder: empty or garbage loose refs are removed (a packed ref
// or an unborn branch then takes over, exactly like real git),
// an empty HEAD points back at main, an empty packed-refs goes.
// Nothing with real content is touched.
func healGitDir(dir string) {
	gitDir := findGitDir(dir)
	if gitDir == "" {
		return
	}
	head := filepath.Join(gitDir, "HEAD")
	if data, err := os.ReadFile(head); err == nil &&
		strings.TrimSpace(string(data)) == "" {
		_ = writeFilePlain(head, []byte("ref: refs/heads/main\n"))
	}
	if info, err := os.Stat(filepath.Join(gitDir, "packed-refs")); err == nil &&
		info.Size() == 0 {
		_ = os.Remove(filepath.Join(gitDir, "packed-refs"))
	}
	// HEAD branch ref missing entirely (removed by an earlier
	// heal or a cut-short write): restore it when the commit
	// is still known from tracking or reflog.
	if data, err := os.ReadFile(head); err == nil {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "ref: "); ok {
			refPath := filepath.Join(gitDir, filepath.FromSlash(rest))
			if _, err := os.Stat(refPath); err != nil {
				if hash := recoverRefHash(gitDir, refPath); hash != "" {
					_ = writeFilePlain(refPath, []byte(hash+"\n"))
				}
			}
		}
	}
	refsRoot := filepath.Join(gitDir, "refs")
	_ = filepath.Walk(refsRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".lock") {
			// A leftover lock from a killed write blocks every
			// later ref update. Locks are never real content.
			if time.Since(info.ModTime()) > time.Minute {
				_ = os.Remove(path)
			}
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		text := strings.TrimSpace(string(data))
		if text == "" || (!plumbing.IsHash(text) &&
			!strings.HasPrefix(text, "ref:")) {
			// A truncated branch ref still knows its commit
			// from the remote tracking ref or the reflog;
			// restore it instead of losing the branch.
			if hash := recoverRefHash(gitDir, path); hash != "" {
				_ = writeFilePlain(path, []byte(hash+"\n"))
			} else {
				_ = os.Remove(path)
			}
		}
		return nil
	})
}

// writeFilePlain writes with no chmod step: create, write,
// close. Shared storage refuses mode changes, not plain writes.
func writeFilePlain(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// gitStatusSafe is wt.Status with healing and a by-hand
// fallback, so Home cards and Source Control never toast a raw
// storage error.
func gitStatusSafe(repo *git.Repository, wt *git.Worktree) (git.Status, error) {
	st, err := wt.Status()
	if err == nil {
		return st, nil
	}
	if !storageRefused(err) && !strings.Contains(err.Error(), "ref file is empty") {
		return nil, err
	}
	healGitDir(wt.Filesystem.Root())
	if st, err = wt.Status(); err == nil {
		return st, nil
	}
	return manualStatus(repo, wt)
}

// manualStatus compares HEAD, the index and the working tree
// by blob hash. Only used when go-git's own status cannot run
// on this storage; .gitignore handling is the simple subset
// (plain names, folder/ and *.ext lines).
func manualStatus(repo *git.Repository, wt *git.Worktree) (git.Status, error) {
	root := wt.Filesystem.Root()
	headFiles, err := treeFiles(repo, headHash(repo))
	if err != nil {
		return nil, err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		idx = &index.Index{Version: 2}
	}
	indexed := map[string]*index.Entry{}
	for _, entry := range idx.Entries {
		indexed[entry.Name] = entry
	}
	status := git.Status{}
	mark := func(path string, staging, worktree git.StatusCode) {
		if staging == git.Unmodified && worktree == git.Unmodified {
			return
		}
		status[path] = &git.FileStatus{Staging: staging, Worktree: worktree}
	}
	seen := map[string]bool{}
	for path, entry := range indexed {
		seen[path] = true
		staging := git.Unmodified
		if headEntry, ok := headFiles[path]; !ok {
			staging = git.Added
		} else if headEntry.Hash != entry.Hash {
			staging = git.Modified
		}
		worktree := git.Unmodified
		data, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if rerr != nil {
			worktree = git.Deleted
		} else if plumbing.ComputeHash(plumbing.BlobObject, data) != entry.Hash {
			worktree = git.Modified
		}
		mark(path, staging, worktree)
	}
	for path := range headFiles {
		if _, ok := indexed[path]; !ok {
			seen[path] = true
			worktree := git.Unmodified
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(path))); err != nil {
				worktree = git.Deleted
			}
			mark(path, git.Deleted, worktree)
		}
	}
	ignored := loadSimpleIgnores(root)
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if info.IsDir() {
			if rel == ".git" || ignored(rel, true) {
				return filepath.SkipDir
			}
			return nil
		}
		if seen[rel] || ignored(rel, false) {
			return nil
		}
		mark(rel, git.Untracked, git.Untracked)
		return nil
	})
	return status, nil
}

func loadSimpleIgnores(root string) func(string, bool) bool {
	var patterns []string
	if data, err := os.ReadFile(filepath.Join(root, ".gitignore")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") &&
				!strings.HasPrefix(line, "!") {
				patterns = append(patterns, strings.TrimPrefix(line, "/"))
			}
		}
	}
	return func(rel string, isDir bool) bool {
		for _, pattern := range patterns {
			if strings.HasSuffix(pattern, "/") {
				name := strings.TrimSuffix(pattern, "/")
				if rel == name || strings.HasPrefix(rel, name+"/") ||
					strings.Contains(rel, "/"+name+"/") {
					return true
				}
				continue
			}
			if ok, _ := filepath.Match(pattern, filepath.Base(rel)); ok {
				return true
			}
			if rel == pattern || strings.HasPrefix(rel, pattern+"/") {
				return true
			}
		}
		return false
	}
}

// manualAdd stages paths by hashing them into the object store
// and updating the index directly.
func manualAdd(repo *git.Repository, wt *git.Worktree, paths []string) error {
	root := wt.Filesystem.Root()
	if len(paths) == 0 {
		ignored := loadSimpleIgnores(root)
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if info.IsDir() {
				if rel == ".git" || ignored(rel, true) {
					return filepath.SkipDir
				}
				return nil
			}
			if !ignored(rel, false) {
				paths = append(paths, rel)
			}
			return nil
		})
		// Tracked files deleted from disk stage as deletions.
		if idx, err := repo.Storer.Index(); err == nil {
			for _, entry := range idx.Entries {
				if _, err := os.Stat(filepath.Join(root,
					filepath.FromSlash(entry.Name))); err != nil {
					paths = append(paths, entry.Name)
				}
			}
		}
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		idx = &index.Index{Version: 2}
	}
	byName := map[string]*index.Entry{}
	for _, entry := range idx.Entries {
		byName[entry.Name] = entry
	}
	for _, path := range paths {
		path = filepath.ToSlash(path)
		full := filepath.Join(root, filepath.FromSlash(path))
		data, rerr := os.ReadFile(full)
		if rerr != nil {
			delete(byName, path)
			continue
		}
		obj := &plumbing.MemoryObject{}
		obj.SetType(plumbing.BlobObject)
		obj.SetSize(int64(len(data)))
		writer, werr := obj.Writer()
		if werr != nil {
			return werr
		}
		if _, werr := writer.Write(data); werr != nil {
			return werr
		}
		writer.Close()
		hash, serr := repo.Storer.SetEncodedObject(obj)
		if serr != nil {
			return serr
		}
		entry := &index.Entry{Name: path, Hash: hash, Mode: filemode.Regular}
		if info, serr := os.Stat(full); serr == nil {
			entry.ModifiedAt = info.ModTime()
			entry.Size = uint32(info.Size())
			if info.Mode()&0o111 != 0 {
				entry.Mode = filemode.Executable
			}
		}
		byName[path] = entry
	}
	idx.Entries = idx.Entries[:0]
	for _, entry := range byName {
		idx.Entries = append(idx.Entries, entry)
	}
	sort.Slice(idx.Entries, func(i, j int) bool {
		return idx.Entries[i].Name < idx.Entries[j].Name
	})
	return repo.Storer.SetIndex(idx)
}

// manualCommit builds the tree and commit from the index and
// moves the branch ref with a plain write.
func manualCommit(repo *git.Repository, wt *git.Worktree,
	message, name, email string) (plumbing.Hash, error) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	treeHash, err := writeIndexTree(repo, idx.Entries, "")
	if err != nil {
		return plumbing.ZeroHash, err
	}
	commit := &object.Commit{
		Author:    object.Signature{Name: name, Email: email, When: time.Now()},
		Committer: object.Signature{Name: name, Email: email, When: time.Now()},
		Message:   message,
		TreeHash:  treeHash,
	}
	if head, herr := repo.Head(); herr == nil {
		commit.ParentHashes = []plumbing.Hash{head.Hash()}
		if mergeHead := mergeHeadHash(wt.Filesystem.Root()); !mergeHead.IsZero() &&
			mergeHead != head.Hash() {
			commit.ParentHashes = append(commit.ParentHashes, mergeHead)
		}
	}
	obj := &plumbing.MemoryObject{}
	if err := commit.Encode(obj); err != nil {
		return plumbing.ZeroHash, err
	}
	hash, err := repo.Storer.SetEncodedObject(obj)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	branch := plumbing.Main
	if head, herr := repo.Head(); herr == nil {
		branch = head.Name()
	} else if gitDir := findGitDir(wt.Filesystem.Root()); gitDir != "" {
		if data, rerr := os.ReadFile(filepath.Join(gitDir, "HEAD")); rerr == nil {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "ref: "); ok {
				branch = plumbing.ReferenceName(rest)
			}
		}
	}
	if err := writeRefPlain(wt.Filesystem.Root(), branch, hash); err != nil {
		return plumbing.ZeroHash, err
	}
	return hash, nil
}

func writeIndexTree(repo *git.Repository, entries []*index.Entry,
	prefix string) (plumbing.Hash, error) {
	tree := &object.Tree{}
	dirs := map[string][]*index.Entry{}
	var dirNames []string
	for _, entry := range entries {
		rest := strings.TrimPrefix(entry.Name, prefix)
		if slash := strings.Index(rest, "/"); slash >= 0 {
			dir := rest[:slash]
			if _, ok := dirs[dir]; !ok {
				dirNames = append(dirNames, dir)
			}
			dirs[dir] = append(dirs[dir], entry)
			continue
		}
		mode := entry.Mode
		if mode == 0 {
			mode = filemode.Regular
		}
		tree.Entries = append(tree.Entries, object.TreeEntry{
			Name: rest, Mode: mode, Hash: entry.Hash})
	}
	sort.Strings(dirNames)
	for _, dir := range dirNames {
		sub, err := writeIndexTree(repo, dirs[dir], prefix+dir+"/")
		if err != nil {
			return plumbing.ZeroHash, err
		}
		tree.Entries = append(tree.Entries, object.TreeEntry{
			Name: dir, Mode: filemode.Dir, Hash: sub})
	}
	sort.Slice(tree.Entries, func(i, j int) bool {
		a, b := tree.Entries[i], tree.Entries[j]
		an, bn := a.Name, b.Name
		if a.Mode == filemode.Dir {
			an += "/"
		}
		if b.Mode == filemode.Dir {
			bn += "/"
		}
		return an < bn
	})
	obj := &plumbing.MemoryObject{}
	if err := tree.Encode(obj); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(obj)
}

// writeRefPlain moves a ref with a plain write, for storage
// that refuses go-git's lock-and-rename dance.
func writeRefPlain(root string, ref plumbing.ReferenceName, hash plumbing.Hash) error {
	gitDir := findGitDir(root)
	if gitDir == "" {
		return fmt.Errorf("could not find the .git folder here")
	}
	return writeFilePlain(filepath.Join(gitDir, filepath.FromSlash(ref.String())),
		[]byte(hash.String()+"\n"))
}

// manualRestore puts tracked files back to their HEAD content
// (discard) or rebuilds index entries from HEAD (unstage).
func manualRestore(repo *git.Repository, wt *git.Worktree,
	paths []string, worktreeToo bool) error {
	root := wt.Filesystem.Root()
	headFiles, err := treeFiles(repo, headHash(repo))
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		for path := range headFiles {
			paths = append(paths, path)
		}
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		idx = &index.Index{Version: 2}
	}
	byName := map[string]*index.Entry{}
	for _, entry := range idx.Entries {
		byName[entry.Name] = entry
	}
	var tree *object.Tree
	if head, herr := repo.Head(); herr == nil {
		if commit, cerr := repo.CommitObject(head.Hash()); cerr == nil {
			tree, _ = commit.Tree()
		}
	}
	for _, path := range paths {
		path = filepath.ToSlash(path)
		headEntry, inHead := headFiles[path]
		if !inHead {
			delete(byName, path)
			continue
		}
		mode := headEntry.Mode
		if mode == filemode.Symlink {
			mode = filemode.Regular
		}
		entry := &index.Entry{Name: path, Hash: headEntry.Hash, Mode: mode}
		full := filepath.Join(root, filepath.FromSlash(path))
		if worktreeToo && tree != nil {
			file, ferr := tree.File(path)
			if ferr != nil {
				return ferr
			}
			contents, ferr := file.Contents()
			if ferr != nil {
				return ferr
			}
			_ = os.Remove(full)
			if err := writeFilePlain(full, []byte(contents)); err != nil {
				return err
			}
		}
		if info, serr := os.Stat(full); serr == nil {
			entry.ModifiedAt = info.ModTime()
			entry.Size = uint32(info.Size())
		}
		byName[path] = entry
	}
	idx.Entries = idx.Entries[:0]
	for _, entry := range byName {
		idx.Entries = append(idx.Entries, entry)
	}
	sort.Slice(idx.Entries, func(i, j int) bool {
		return idx.Entries[i].Name < idx.Entries[j].Name
	})
	return repo.Storer.SetIndex(idx)
}

// pullByHand fetches, then finishes the update with plain
// writes when go-git's pull checkout is refused by storage.
// Only fast-forwards; a diverged branch gets a clear message.
func pullByHand(repo *git.Repository, wt *git.Worktree) error {
	err := fetchSafe(repo, wt.Filesystem.Root())
	if err != nil && err != git.NoErrAlreadyUpToDate {
		return err
	}
	head, err := repo.Head()
	if err != nil {
		return err
	}
	branch := head.Name().Short()
	remote, err := repo.Reference(
		plumbing.NewRemoteReferenceName("origin", branch), true)
	if err != nil {
		return fmt.Errorf("origin has no branch %q to pull", branch)
	}
	if remote.Hash() == head.Hash() {
		return git.NoErrAlreadyUpToDate
	}
	remoteCommit, err := repo.CommitObject(remote.Hash())
	if err != nil {
		return err
	}
	headCommit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return err
	}
	ancestor, err := headCommit.IsAncestor(remoteCommit)
	if err != nil {
		return err
	}
	if !ancestor {
		return fmt.Errorf("your branch and origin/%s have both moved — commit or discard local work and pull again, or ask for help merging", branch)
	}
	oldFiles, err := treeFiles(repo, head.Hash())
	if err != nil {
		return err
	}
	newFiles, err := treeFiles(repo, remote.Hash())
	if err != nil {
		return err
	}
	if err := checkSwitchConflicts(repo, wt, oldFiles, newFiles); err != nil {
		return err
	}
	if err := finishSwitchByHand(repo, wt, branch, remote.Hash(),
		oldFiles, newFiles); err != nil {
		return err
	}
	return writeRefPlain(wt.Filesystem.Root(), head.Name(), remote.Hash())
}

// initByHand creates the .git skeleton with plain writes when
// go-git's init is refused by storage.
func initByHand(dir string) error {
	gitDir := filepath.Join(dir, ".git")
	for _, sub := range []string{"refs/heads", "refs/tags", "objects/info",
		"objects/pack", "hooks", "info"} {
		if err := os.MkdirAll(filepath.Join(gitDir, filepath.FromSlash(sub)), 0o755); err != nil {
			return err
		}
	}
	if err := writeFilePlain(filepath.Join(gitDir, "HEAD"),
		[]byte("ref: refs/heads/main\n")); err != nil {
		return err
	}
	configPath := filepath.Join(gitDir, "config")
	if _, err := os.Stat(configPath); err != nil {
		return writeFilePlain(configPath, []byte(
			"[core]\n\trepositoryformatversion = 0\n\tfilemode = false\n\tbare = false\n"))
	}
	return nil
}

// ensurePublishReady makes a project publishable in one tap:
// every file staged and committed when there is no commit yet
// or work is uncommitted, like VS Code's Publish to GitHub.
// A missing .gitignore gets the project defaults so build
// output never lands in the first commit.
func ensurePublishReady(repo *git.Repository) error {
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	root := wt.Filesystem.Root()
	if _, err := os.Stat(filepath.Join(root, ".gitignore")); err != nil {
		_ = writeFilePlain(filepath.Join(root, ".gitignore"),
			[]byte("/out\n/.AIXFY\n/.nomedia\n"))
	}
	_, headErr := repo.Head()
	st, err := gitStatusSafe(repo, wt)
	if err != nil {
		return err
	}
	if headErr == nil && st.IsClean() {
		return nil
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		if !storageRefused(err) {
			return err
		}
		healGitDir(root)
		if err := manualAdd(repo, wt, nil); err != nil {
			return err
		}
	}
	name := strings.TrimSpace(os.Getenv("AIXFY_GIT_NAME"))
	email := strings.TrimSpace(os.Getenv("AIXFY_GIT_EMAIL"))
	if name == "" {
		name = strings.TrimSpace(os.Getenv("AIXFY_GIT_USER"))
	}
	if email == "" && name != "" {
		email = name + "@users.noreply.github.com"
	}
	if name == "" {
		return fmt.Errorf("no author name: connect GitHub in the app first")
	}
	message := "Initial commit"
	if headErr == nil {
		message = "Update project files"
	}
	if _, err := wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{Name: name, Email: email, When: time.Now()},
	}); err != nil {
		if !storageRefused(err) {
			return err
		}
		healGitDir(root)
		if _, err := manualCommit(repo, wt, message, name, email); err != nil {
			return err
		}
	}
	return nil
}

// recoverRefHash finds a ref's own commit again: packed-refs,
// the ref's own reflog, then (branches only) the origin tracking
// ref. The HEAD reflog only ever speaks for the branch HEAD is
// on. Using it for any other ref silently repointed a truncated
// branch or tag at the current commit, orphaning its real tip;
// and for the current branch it must win over the tracking ref,
// or unpushed commits rewind to whatever origin last saw.
func recoverRefHash(gitDir, refPath string) string {
	rel, err := filepath.Rel(gitDir, refPath)
	if err != nil {
		return ""
	}
	refName := filepath.ToSlash(rel)
	if data, err := os.ReadFile(filepath.Join(gitDir, "packed-refs")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[1] == refName &&
				plumbing.IsHash(fields[0]) {
				return fields[0]
			}
		}
	}
	if hash := reflogLastHash(filepath.Join(gitDir, "logs",
		filepath.FromSlash(refName))); hash != "" {
		return hash
	}
	if refName == headRefName(gitDir) {
		if hash := reflogLastHash(filepath.Join(gitDir, "logs", "HEAD")); hash != "" {
			return hash
		}
	}
	if branch, ok := strings.CutPrefix(refName, "refs/heads/"); ok {
		tracking := filepath.Join(gitDir, "refs", "remotes", "origin",
			filepath.FromSlash(branch))
		if data, err := os.ReadFile(tracking); err == nil {
			if hash := strings.TrimSpace(string(data)); plumbing.IsHash(hash) {
				return hash
			}
		}
	}
	return ""
}

// headRefName is the ref HEAD points at, "" when detached.
func headRefName(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	if rest, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "ref: "); ok {
		return strings.TrimSpace(rest)
	}
	return ""
}

// reflogLastHash is the newest commit a reflog recorded.
func reflogLastHash(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		fields := strings.Fields(lines[i])
		if len(fields) >= 2 && plumbing.IsHash(fields[1]) &&
			!strings.HasPrefix(fields[1], "0000000") {
			return fields[1]
		}
	}
	return ""
}
