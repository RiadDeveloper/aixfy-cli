package commands

// aixfy git — source control built into the CLI (go-git, pure Go),
// so the Android app gets real clone/commit/push/pull with no git
// binary on the phone. The app drives this command and parses the
// stable line protocol below; humans get the same readable lines.
//
// Auth: AIXFY_GIT_TOKEN (OAuth token from `git login`, or a
// personal access token) + optional
// AIXFY_GIT_USER, passed in the environment by the app from its
// Keystore-backed storage. The token is never written to disk,
// never put in a remote URL, never printed. Author identity:
// AIXFY_GIT_NAME / AIXFY_GIT_EMAIL, else repo config, else the
// GitHub login.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/spf13/cobra"
)

func gitAuth() *githttp.BasicAuth {
	token := currentGitToken()
	if token == "" {
		return nil
	}
	user := strings.TrimSpace(os.Getenv("AIXFY_GIT_USER"))
	if user == "" {
		user = "x-access-token"
	}
	return &githttp.BasicAuth{Username: user, Password: token}
}

func gitOpen(dir string) (*git.Repository, error) {
	if dir == "" {
		dir = getCwd()
	}
	healGitDir(dir)
	repo, err := git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		if errors.Is(err, git.ErrRepositoryNotExists) {
			return nil, fmt.Errorf("this project is not a git repository yet")
		}
		return nil, fmt.Errorf("could not open the git repository here: %v", err)
	}
	return repo, nil
}

func gitFail(err error) {
	msg := err.Error()
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "not a git repository") {
		fmt.Fprintln(os.Stderr, "Error: this project is not a git repository yet, so there are no branches, commits or changes to show. Run `aixfy git init` to start git here, or publish it to GitHub from the app's Git page.")
		os.Exit(1)
	}
	if strings.Contains(msg, "authentication required") ||
		strings.Contains(msg, "authorization required") ||
		strings.Contains(msg, "401") || strings.Contains(msg, "403") {
		// Say which sign-in problem it is. A connected account
		// whose token GitHub rejects must not be told to
		// "connect first" — it already is connected; the saved
		// sign-in needs renewing. And with no token at all the
		// fix really is connecting, with the place named.
		if strings.TrimSpace(os.Getenv("AIXFY_GIT_TOKEN")) == "" {
			fmt.Fprintln(os.Stderr, "Error: this needs GitHub sign-in and no account is connected. In the app, open the Git page (or the GitHub account card on Home), tap Connect GitHub account, sign in, then try again.")
		} else {
			// The app turns this marker into a sign-in
			// dialog instead of showing a raw error.
			fmt.Fprintln(os.Stderr, "AUTH-EXPIRED")
			fmt.Fprintln(os.Stderr, "Error: your GitHub sign-in has expired. Sign in again from the Git page, then try again.")
		}
	} else if strings.Contains(lower, "certificate") ||
		strings.Contains(lower, "x509") {
		fmt.Fprintln(os.Stderr, "Error: secure connection to GitHub failed (certificate). Check the phone date/time and network, then try again.")
	} else if transientNetworkError(err) ||
		strings.Contains(lower, "dial tcp") ||
		strings.Contains(msg, "could not reach GitHub") {
		// The raw transport text (a URL and "unexpected EOF")
		// is never the message; the fix is the connection.
		fmt.Fprintln(os.Stderr, "Error: could not reach GitHub. Check the internet connection, then try again.")
	} else if strings.Contains(msg, "404") ||
		strings.Contains(lower, "repository not found") {
		fmt.Fprintln(os.Stderr, "Error: repository not found. Check the URL, or connect the GitHub account that can see it. Detail:", msg)
	} else if strings.Contains(lower, "reference not found") {
		// A missing branch/tracking reference, never shown
		// raw; pull and push heal or explain the real state.
		fmt.Fprintln(os.Stderr, "Error: a git branch reference was missing here and has been repaired. Tap Sync (Pull + Push) again; if it still fails, check the repository connection on the Git page.")
	} else if strings.Contains(lower, "function not implemented") ||
		strings.Contains(lower, "ref file is empty") {
		fmt.Fprintln(os.Stderr, "Error: the phone storage refused a git step here. The app has repaired what it can — try again, and if it keeps happening, move the project out of Download and back in. Detail:", msg)
	} else {
		fmt.Fprintln(os.Stderr, "Error:", msg)
	}
	os.Exit(1)
}

// currentBranchName is the branch HEAD points at, even before the
// first commit when the branch ref does not exist yet.
func currentBranchName(repo *git.Repository) string {
	if ref, err := repo.Storer.Reference(plumbing.HEAD); err == nil &&
		ref.Type() == plumbing.SymbolicReference {
		return ref.Target().Short()
	}
	if head, err := repo.Head(); err == nil {
		return head.Name().Short()
	}
	return ""
}

func newGitCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "git",
		Short:   "Source control: clone, status, commit, push, pull, branches (built in, no git binary needed)",
		GroupID: "tooling",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q — run `aixfy git --help` for the command list", args[0], cmd.CommandPath())
			}
			return cmd.Help()
		},
	}

	statusCmd := &cobra.Command{
		Use: "status", Short: "Show branch and changed files",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			fmt.Println("BRANCH", currentBranchName(repo))
			if remote, rerr := repo.Remote("origin"); rerr == nil &&
				len(remote.Config().URLs) > 0 {
				fmt.Println("REMOTE", remote.Config().URLs[0])
			} else {
				fmt.Println("NOREMOTE")
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			st, err := gitStatusSafe(repo, wt)
			if err != nil {
				gitFail(err)
			}
			paths := make([]string, 0, len(st))
			for p := range st {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			for _, p := range paths {
				fs := st[p]
				// VS Code-style two-column status: staged code
				// then worktree code, '.' for unmodified. The
				// app splits these into Staged Changes and
				// Changes sections with counts.
				staged := byte(fs.Staging)
				if staged == ' ' || staged == 0 {
					staged = '.'
				}
				work := byte(fs.Worktree)
				if work == ' ' || work == 0 {
					work = '.'
				}
				fmt.Printf("FILE %c%c %s\n", staged, work, p)
			}
			if st.IsClean() {
				fmt.Println("CLEAN")
			}
		},
	}

	logCmd := &cobra.Command{
		Use: "log", Short: "Show recent commits",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			iter, err := repo.Log(&git.LogOptions{})
			if err != nil {
				fmt.Println("NOCOMMITS")
				return
			}
			n := 0
			_ = iter.ForEach(func(c *object.Commit) error {
				subject := strings.SplitN(c.Message, "\n", 2)[0]
				fmt.Printf("COMMIT %s %s\n", c.Hash.String()[:7], subject)
				n++
				if n >= 30 {
					return io.EOF
				}
				return nil
			})
			if n == 0 {
				fmt.Println("NOCOMMITS")
			}
		},
	}

	branchCmd := &cobra.Command{
		Use: "branch", Short: "List branches",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			current := currentBranchName(repo)
			seenCurrent := false
			iter, err := repo.Branches()
			if err != nil {
				gitFail(err)
			}
			_ = iter.ForEach(func(ref *plumbing.Reference) error {
				mark := " "
				if ref.Name().Short() == current {
					mark = "*"
					seenCurrent = true
				}
				fmt.Printf("BRANCHLINE %s %s\n", mark, ref.Name().Short())
				return nil
			})
			if current != "" && !seenCurrent {
				fmt.Printf("BRANCHLINE * %s\n", current)
			}
		},
	}

	checkoutCmd := &cobra.Command{
		Use: "checkout <branch>", Short: "Switch branch", Args: cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			if err := switchBranch(repo, wt, args[0]); err != nil {
				gitFail(err)
			}
			fmt.Println("OK switched to", args[0])
		},
	}

	branchCreateCmd := &cobra.Command{
		Use: "branch-create <name>", Short: "Create and switch to a new branch", Args: cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			name := args[0]
			if _, err := repo.Reference(
				plumbing.NewBranchReferenceName(name), false); err == nil {
				gitFail(fmt.Errorf("a branch named %q already exists", name))
			}
			head, err := repo.Head()
			if err != nil {
				gitFail(fmt.Errorf("make a first commit before creating a branch"))
			}
			if err := repo.Storer.SetReference(plumbing.NewHashReference(
				plumbing.NewBranchReferenceName(name), head.Hash())); err != nil {
				if !storageRefused(err) {
					gitFail(err)
				}
				if err := writeRefPlain(wt.Filesystem.Root(),
					plumbing.NewBranchReferenceName(name), head.Hash()); err != nil {
					gitFail(err)
				}
			}
			if err := switchBranch(repo, wt, name); err != nil {
				gitFail(err)
			}
			fmt.Println("OK created branch", name)
		},
	}

	addCmd := &cobra.Command{
		Use: "add [paths...]", Short: "Stage files (all when no path given)",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			if len(args) == 0 {
				err = wt.AddWithOptions(&git.AddOptions{All: true})
			} else {
				for _, p := range args {
					if _, err = wt.Add(p); err != nil {
						break
					}
				}
			}
			if err != nil && storageRefused(err) {
				healGitDir(wt.Filesystem.Root())
				err = manualAdd(repo, wt, args)
			}
			if err != nil {
				gitFail(err)
			}
			fmt.Println("OK staged")
		},
	}

	var commitMsg string
	commitCmd := &cobra.Command{
		Use: "commit", Short: "Stage everything and commit",
		Run: func(cmd *cobra.Command, args []string) {
			if strings.TrimSpace(commitMsg) == "" {
				gitFail(fmt.Errorf("commit message is empty"))
			}
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			// VS Code semantics: when anything is staged, commit
			// exactly that; otherwise stage everything first.
			st, serr := gitStatusSafe(repo, wt)
			if serr != nil {
				gitFail(serr)
			}
			anyStaged := false
			for _, fs := range st {
				if fs.Staging != git.Unmodified && fs.Staging != git.Untracked {
					anyStaged = true
					break
				}
			}
			if !anyStaged {
				if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
					if !storageRefused(err) {
						gitFail(err)
					}
					healGitDir(wt.Filesystem.Root())
					if err := manualAdd(repo, wt, nil); err != nil {
						gitFail(err)
					}
				}
			}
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
			if name == "" {
				gitFail(fmt.Errorf("no author name: connect GitHub in the app or set AIXFY_GIT_NAME/AIXFY_GIT_EMAIL"))
			}
			commitOpts := &git.CommitOptions{
				Author: &object.Signature{Name: name, Email: email, When: time.Now()},
			}
			// Resolving a Sync conflict: this commit joins
			// both histories, so the next push goes through.
			if mergeHead := mergeHeadHash(wt.Filesystem.Root()); !mergeHead.IsZero() {
				if head, herr := repo.Head(); herr == nil &&
					head.Hash() != mergeHead {
					commitOpts.Parents = []plumbing.Hash{
						head.Hash(), mergeHead}
				}
			}
			hash, err := wt.Commit(commitMsg, commitOpts)
			if err != nil && storageRefused(err) {
				healGitDir(wt.Filesystem.Root())
				hash, err = manualCommit(repo, wt, commitMsg, name, email)
			}
			if err != nil {
				gitFail(err)
			}
			clearMergeState(wt.Filesystem.Root())
			fmt.Println("OK committed", hash.String()[:7])
		},
	}
	commitCmd.Flags().StringVarP(&commitMsg, "message", "m", "", "Commit message")

	pushCmd := &cobra.Command{
		Use: "push", Short: "Push to origin",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			err = pushSafe(repo)
			if err == git.NoErrAlreadyUpToDate {
				fmt.Println("OK already up to date")
				return
			}
			if err != nil {
				gitFail(err)
			}
			fmt.Println("OK pushed")
		},
	}

	pullCmd := &cobra.Command{
		Use: "pull", Short: "Pull from origin",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			// pullSafe fast-forwards or merges by hand;
			// go-git's Pull only fast-forwards, which left
			// Sync with nowhere to go when both sides moved.
			err = pullSafe(repo, wt)
			if err == git.NoErrAlreadyUpToDate {
				fmt.Println("OK already up to date")
				return
			}
			if err != nil {
				gitFail(err)
			}
			fmt.Println("OK pulled")
		},
	}

	cloneCmd := &cobra.Command{
		Use: "clone <url> [dir]", Short: "Clone a repository", Args: cobra.RangeArgs(1, 2),
		Run: func(cmd *cobra.Command, args []string) {
			url := normalizeCloneURL(args[0])
			target := ""
			if len(args) == 2 {
				target = args[1]
			} else {
				base := strings.TrimSuffix(filepath.Base(strings.TrimSuffix(url, "/")), ".git")
				target = filepath.Join(getCwd(), base)
			}
			if _, err := os.Stat(target); err == nil {
				gitFail(fmt.Errorf("%s already exists", target))
			}
			_, err := git.PlainClone(target, false, &git.CloneOptions{
				URL: url, Auth: gitAuth(), Progress: os.Stdout,
			})
			if err != nil && cloneRetryWorthwhile(err) {
				// A remote whose HEAD points at a branch that does
				// not exist (fresh bare repo) fails the plain clone;
				// retry naming the usual default branches. Auth and
				// not-found failures are not retried: retrying them
				// only replaced the real error (sign-in needed for a
				// private repo) with a confusing branch error.
				for _, branch := range []string{"main", "master"} {
					os.RemoveAll(target)
					_, err = git.PlainClone(target, false, &git.CloneOptions{
						URL: url, Auth: gitAuth(), Progress: os.Stdout,
						ReferenceName: plumbing.NewBranchReferenceName(branch),
						SingleBranch:  false,
					})
					if err == nil {
						break
					}
				}
			}
			if err != nil && !cloneFailureFinal(err) {
				// The phone clones into shared storage
				// (Download/Aixfy), where checkout can die on
				// chmod/symlink rules the FUSE layer refuses.
				// Retry into the app temp dir and copy the tree
				// over with plain file writes.
				os.RemoveAll(target)
				if retryErr := cloneViaTemp(url, target); retryErr == nil {
					err = nil
				} else {
					err = fmt.Errorf("%v (retry via temp also failed: %v)", err, retryErr)
				}
			}
			if err != nil {
				// Leave no half-cloned folder behind: it would
				// block the next attempt with "already exists".
				os.RemoveAll(target)
				gitFail(err)
			}
			fmt.Println("OK cloned", target)
		},
	}

	initCmd := &cobra.Command{
		Use: "init", Short: "Initialize a repository here",
		Run: func(cmd *cobra.Command, args []string) {
			dir := dirFlag
			if dir == "" {
				dir = getCwd()
			}
			if _, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}}); err != nil {
				if !storageRefused(err) {
					gitFail(err)
				}
				if err := initByHand(dir); err != nil {
					gitFail(err)
				}
			}
			fmt.Println("OK initialized", dir)
		},
	}

	diffCmd := &cobra.Command{
		Use: "diff [path]", Short: "Show changes against the last commit",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			st, err := gitStatusSafe(repo, wt)
			if err != nil {
				gitFail(err)
			}
			root := wt.Filesystem.Root()
			var headTree *object.Tree
			if head, err := repo.Head(); err == nil {
				if commit, err := repo.CommitObject(head.Hash()); err == nil {
					headTree, _ = commit.Tree()
				}
			}
			paths := make([]string, 0, len(st))
			for p := range st {
				if len(args) == 0 || p == args[0] {
					paths = append(paths, p)
				}
			}
			sort.Strings(paths)
			if len(paths) == 0 {
				fmt.Println("NODIFF")
				return
			}
			for _, p := range paths {
				fmt.Println("DIFFFILE", p)
				oldText := ""
				if headTree != nil {
					if f, err := headTree.File(p); err == nil {
						oldText, _ = f.Contents()
					}
				}
				newBytes, _ := os.ReadFile(filepath.Join(root, p))
				printLineDiff(os.Stdout, oldText, string(newBytes))
			}
		},
	}

	remoteCmd := &cobra.Command{
		Use: "remote [url]", Short: "Show or set the origin remote",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			if len(args) == 1 {
				wt, werr := repo.Worktree()
				if werr != nil {
					gitFail(werr)
				}
				if err := setOriginRemote(repo, wt.Filesystem.Root(), args[0]); err != nil {
					gitFail(err)
				}
				fmt.Println("OK remote set")
				return
			}
			remote, err := repo.Remote("origin")
			if err != nil {
				fmt.Println("NOREMOTE")
				return
			}
			fmt.Println("REMOTE", strings.Join(remote.Config().URLs, " "))
		},
	}

	whoamiCmd := &cobra.Command{
		Use: "whoami", Short: "Check the connected GitHub account",
		Run: func(cmd *cobra.Command, args []string) {
			login, err := githubAPI("/user", func(body []byte) (string, error) {
				var u struct {
					Login string `json:"login"`
					Name  string `json:"name"`
				}
				if err := json.Unmarshal(body, &u); err != nil {
					return "", err
				}
				return u.Login + " " + u.Name, nil
			})
			if err != nil {
				gitFail(err)
			}
			fmt.Println("USER", login)
		},
	}

	reposCmd := &cobra.Command{
		Use: "repos", Short: "List your GitHub repositories",
		Run: func(cmd *cobra.Command, args []string) {
			_, err := githubAPI("/user/repos?per_page=100&sort=updated", func(body []byte) (string, error) {
				var repos []struct {
					FullName string `json:"full_name"`
					CloneURL string `json:"clone_url"`
					Private  bool   `json:"private"`
				}
				if err := json.Unmarshal(body, &repos); err != nil {
					return "", err
				}
				for _, r := range repos {
					vis := "public"
					if r.Private {
						vis = "private"
					}
					fmt.Printf("REPO %s %s %s\n", r.FullName, r.CloneURL, vis)
				}
				return "", nil
			})
			if err != nil {
				gitFail(err)
			}
		},
	}

	unstageCmd := &cobra.Command{
		Use: "unstage [paths...]", Short: "Unstage files (all when no path given)",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			if len(args) == 0 {
				err = wt.Reset(&git.ResetOptions{Mode: git.MixedReset})
			} else {
				err = wt.Restore(&git.RestoreOptions{Staged: true, Files: args})
			}
			if err != nil && storageRefused(err) {
				healGitDir(wt.Filesystem.Root())
				err = manualRestore(repo, wt, args, false)
			}
			if err != nil {
				gitFail(err)
			}
			fmt.Println("OK unstaged")
		},
	}

	discardCmd := &cobra.Command{
		Use: "discard <paths...>", Short: "Discard changes to files (untracked files are deleted)",
		Args: cobra.MinimumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			st, err := gitStatusSafe(repo, wt)
			if err != nil {
				gitFail(err)
			}
			root := wt.Filesystem.Root()
			var tracked []string
			for _, p := range args {
				if fs, ok := st[p]; ok && fs.Worktree == git.Untracked &&
					fs.Staging == git.Untracked {
					if err := os.RemoveAll(filepath.Join(root, p)); err != nil {
						gitFail(err)
					}
				} else {
					tracked = append(tracked, p)
				}
			}
			if len(tracked) > 0 {
				if err := wt.Restore(&git.RestoreOptions{
					Staged: true, Worktree: true, Files: tracked,
				}); err != nil {
					if !storageRefused(err) {
						gitFail(err)
					}
					healGitDir(root)
					if err := manualRestore(repo, wt, tracked, true); err != nil {
						gitFail(err)
					}
				}
			}
			fmt.Println("OK discarded")
		},
	}

	var publishName string
	var publishPrivate bool
	publishCmd := &cobra.Command{
		Use: "publish", Short: "Create a GitHub repository, connect it as origin and push",
		Run: func(cmd *cobra.Command, args []string) {
			// A brand-new project has no .git yet: start it
			// here so Create repository works in one tap.
			if findGitDir(dirFlag) == "" {
				dir := dirFlag
				if dir == "" {
					dir = getCwd()
				}
				if _, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}}); err != nil {
					if err := initByHand(dir); err != nil {
						gitFail(err)
					}
				}
			}
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			if err := ensurePublishReady(repo); err != nil {
				gitFail(err)
			}
			wt, werr := repo.Worktree()
			if werr != nil {
				gitFail(werr)
			}
			root := wt.Filesystem.Root()
			name := strings.TrimSpace(publishName)
			if name == "" {
				name = filepath.Base(root)
			}
			// A retry after a push that landed but reported a
			// local storage failure must push to the same
			// repository again, never create a second one.
			// When origin already points at a repository with
			// this name on the connected account, reuse it.
			cloneURL := reusableOrigin(repo, name,
				strings.TrimSpace(os.Getenv("AIXFY_GIT_USER")))
			reused := cloneURL != ""
			if cloneURL == "" {
				cloneURL, err = githubCreateRepo(name, publishPrivate)
				if err != nil {
					gitFail(err)
				}
				if err := setOriginRemote(repo, root, cloneURL); err != nil {
					gitFail(err)
				}
			}
			fmt.Println("REMOTE", cloneURL)
			if err := pushSafe(repo); err != nil &&
				err != git.NoErrAlreadyUpToDate {
				if reused {
					gitFail(fmt.Errorf("push failed: %v — the repository is already connected, tap Push to try again", err))
				}
				gitFail(fmt.Errorf("repository created and connected, but push failed: %v — tap Push to try again, it will push to this same repository", err))
			}
			fmt.Println("OK published", cloneURL)
		},
	}
	publishCmd.Flags().StringVar(&publishName, "name", "", "Repository name (default: folder name)")
	publishCmd.Flags().BoolVar(&publishPrivate, "private", true, "Create as private (use --private=false for public)")

	cmd.AddCommand(statusCmd, logCmd, branchCmd, checkoutCmd, branchCreateCmd,
		addCmd, unstageCmd, discardCmd, commitCmd, pushCmd, pullCmd, cloneCmd, initCmd, diffCmd,
		remoteCmd, publishCmd, whoamiCmd, reposCmd, newGitLoginCmd())
	return cmd
}

// normalizeCloneURL accepts the shapes people actually paste:
// a full https URL, github.com/owner/repo without a scheme,
// owner/repo shorthand, and the SSH form git@github.com:o/r.git
// (converted to https — the app has no SSH key, and the connected
// account token rides https). Local paths pass through untouched.
func normalizeCloneURL(raw string) string {
	url := strings.TrimSpace(raw)
	if url == "" {
		return url
	}
	if strings.HasPrefix(url, "git@") {
		rest := strings.TrimPrefix(url, "git@")
		if host, path, ok := strings.Cut(rest, ":"); ok {
			return "https://" + host + "/" + strings.TrimPrefix(path, "/")
		}
		return url
	}
	if strings.Contains(url, "://") || strings.HasPrefix(url, "/") ||
		strings.HasPrefix(url, ".") || strings.HasPrefix(url, "~") {
		return url
	}
	trimmed := strings.TrimSuffix(url, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" &&
		!strings.Contains(parts[0], ".") {
		return "https://github.com/" + trimmed
	}
	if len(parts) >= 3 && strings.Contains(parts[0], ".") {
		return "https://" + trimmed
	}
	return url
}

// cloneFailureFinal reports failures a temp-dir retry cannot
// change: auth, not-found, bad URL. Everything else (TLS, DNS,
// shared-storage checkout refusals) gets the retry, and the
// combined error is shown to the user either way.
func cloneFailureFinal(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, final := range []string{"authentication", "authorization",
		"401", "403", "404", "repository not found",
		"invalid url", "unsupported scheme"} {
		if strings.Contains(msg, final) {
			return true
		}
	}
	return false
}

// cloneViaTemp clones into the process temp dir (app-private on
// the phone) and copies the finished tree to target with plain
// file writes, which shared storage accepts where go-git's
// checkout chmod/symlink steps may not.
func cloneViaTemp(url, target string) error {
	tmp, err := os.MkdirTemp("", "aixfy-clone-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	staged := filepath.Join(tmp, "repo")
	if _, err := git.PlainClone(staged, false, &git.CloneOptions{
		URL: url, Auth: gitAuth(), Progress: os.Stdout,
	}); err != nil {
		return err
	}
	return copyTree(staged, target)
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Shared storage refuses symlinks; copy the
			// pointed-at content as a regular file instead.
			data, err := os.ReadFile(path)
			if err != nil {
				return nil // dangling link: skip, git keeps the blob
			}
			return writeFilePlain(out, data)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return writeFilePlain(out, data)
	})
}

// cloneRetryWorthwhile reports whether a failed clone might
// succeed by naming a default branch: only when the remote HEAD
// could not be resolved, never for auth or not-found failures.
func cloneRetryWorthwhile(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, no := range []string{"authentication", "authorization",
		"401", "403", "404", "repository not found"} {
		if strings.Contains(msg, no) {
			return false
		}
	}
	for _, yes := range []string{"reference not found", "head",
		"couldn't find remote ref", "remote branch"} {
		if strings.Contains(msg, yes) {
			return true
		}
	}
	return false
}

// Test seam for the GitHub API base.
var githubAPIBaseURL = "https://api.github.com"

// githubCreateRepo creates a repository on the connected
// account and returns its clone URL. Needs the repo scope the
// device-flow login already asks for. An expired access token
// (GitHub now expires them after eight hours) is refreshed and
// the create retried once before giving up.
func githubCreateRepo(name string, private bool) (string, error) {
	cloneURL, status, err := createRepoOnce(name, private)
	if status == 401 && forceRefreshGitToken() {
		cloneURL, status, err = createRepoOnce(name, private)
	}
	if err != nil {
		return "", err
	}
	if status == 422 {
		// The repository may already be ours: an earlier
		// publish created it, then the push or the local
		// connect step failed. Reuse it so a retry pushes to
		// the same repository instead of dying on the name —
		// but only when its visibility is the one asked for.
		// A same-named public repository must never quietly
		// receive a private project's code.
		cloneURL, err := githubExistingRepo(name, private)
		if err != nil {
			return "", err
		}
		if cloneURL != "" {
			return cloneURL, nil
		}
		return "", fmt.Errorf("could not create repository %q: the name may already exist on your account", name)
	}
	if status != 201 {
		if retryableGitHubStatus(status) {
			return "", githubBusyError(status)
		}
		return "", fmt.Errorf("GitHub API error %d creating repository", status)
	}
	return cloneURL, nil
}

// githubExistingRepo returns the clone URL of name on the
// connected account when it already exists there with the
// visibility asked for. A visibility mismatch is an error the
// user must see; anything else unusable returns "".
func githubExistingRepo(name string, private bool) (string, error) {
	login := strings.TrimSpace(os.Getenv("AIXFY_GIT_USER"))
	if login == "" {
		found, err := githubAPI("/user", func(body []byte) (string, error) {
			var u struct {
				Login string `json:"login"`
			}
			if err := json.Unmarshal(body, &u); err != nil {
				return "", err
			}
			return u.Login, nil
		})
		if err != nil || found == "" {
			return "", nil
		}
		login = found
	}
	var repo struct {
		CloneURL string `json:"clone_url"`
		Private  *bool  `json:"private"`
	}
	_, err := githubAPI("/repos/"+login+"/"+name,
		func(body []byte) (string, error) {
			if err := json.Unmarshal(body, &repo); err != nil {
				return "", err
			}
			return repo.CloneURL, nil
		})
	if err != nil || repo.CloneURL == "" || repo.Private == nil {
		return "", nil
	}
	if *repo.Private != private {
		want, got := "private", "public"
		if !private {
			want, got = "public", "private"
		}
		return "", fmt.Errorf("repository %q already exists on your account and is %s, but you asked for %s: rename the project, or change that repository on GitHub first — nothing was pushed", name, got, want)
	}
	return repo.CloneURL, nil
}

func createRepoOnce(name string, private bool) (string, int, error) {
	token := currentGitToken()
	if token == "" {
		return "", 0, fmt.Errorf("GitHub is not connected: connect your account in the app first")
	}
	payload, _ := json.Marshal(map[string]any{
		"name": name, "private": private, "auto_init": false,
	})
	client := &http.Client{Timeout: 30 * time.Second}
	// Retrying this POST is safe: if the first try created the
	// repository but its answer was lost, the retry answers
	// 422 and githubCreateRepo reuses that same repository.
	status, _, body, err := githubRequest(client, 4<<20, githubAttempts,
		func() (*http.Request, error) {
			req, err := http.NewRequest("POST",
				githubAPIBaseURL+"/user/repos",
				strings.NewReader(string(payload)))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Accept", "application/vnd.github+json")
			req.Header.Set("User-Agent", "Aixfy")
			return req, nil
		})
	if err != nil {
		return "", 0, err
	}
	if status != 201 {
		return "", status, nil
	}
	var created struct {
		CloneURL string `json:"clone_url"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.CloneURL == "" {
		return "", status, fmt.Errorf("repository created but GitHub returned no clone URL")
	}
	return created.CloneURL, status, nil
}

// githubAPI GETs api.github.com with the env token. The token is
// only ever in the Authorization header of this request.
func githubAPI(path string, parse func([]byte) (string, error)) (string, error) {
	out, status, err := githubAPIOnce(path, parse)
	if status == 401 && forceRefreshGitToken() {
		out, status, err = githubAPIOnce(path, parse)
	}
	if err != nil {
		return "", err
	}
	if status == 401 || status == 403 {
		return "", fmt.Errorf("authentication required (GitHub rejected the token)")
	}
	if status != 200 {
		if retryableGitHubStatus(status) {
			return "", githubBusyError(status)
		}
		return "", fmt.Errorf("GitHub API error %d", status)
	}
	return out, nil
}

func githubAPIOnce(path string, parse func([]byte) (string, error)) (string, int, error) {
	token := currentGitToken()
	if token == "" {
		return "", 0, fmt.Errorf("GitHub is not connected: connect your account in the app first")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	status, header, body, err := githubRequest(client, 4<<20, githubAttempts,
		func() (*http.Request, error) {
			req, err := http.NewRequest("GET", githubAPIBaseURL+path, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Accept", "application/vnd.github+json")
			req.Header.Set("User-Agent", "Aixfy")
			return req, nil
		})
	if err != nil {
		return "", 0, err
	}
	if status == 403 &&
		(strings.Contains(string(body), "rate limit") ||
			header.Get("X-RateLimit-Remaining") == "0") {
		return "", 0, fmt.Errorf("GitHub API rate limit reached; wait a few minutes and try again")
	}
	if status != 200 {
		return "", status, nil
	}
	out, err := parse(body)
	if err != nil {
		// A half-written answer is a dropped connection in
		// disguise; never show the JSON parser's words.
		return "", status, fmt.Errorf("GitHub sent an unexpected reply. Try again in a moment")
	}
	return out, status, nil
}
