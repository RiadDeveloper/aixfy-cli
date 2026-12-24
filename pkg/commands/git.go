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
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/spf13/cobra"
)

func gitAuth() *githttp.BasicAuth {
	token := strings.TrimSpace(os.Getenv("AIXFY_GIT_TOKEN"))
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
	repo, err := git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %s", dir)
	}
	return repo, nil
}

func gitFail(err error) {
	msg := err.Error()
	if strings.Contains(msg, "authentication required") ||
		strings.Contains(msg, "authorization required") ||
		strings.Contains(msg, "401") || strings.Contains(msg, "403") {
		fmt.Fprintln(os.Stderr, "Error: GitHub sign-in failed. Connect your GitHub account in the app first, then try again.")
	} else {
		fmt.Fprintln(os.Stderr, "Error:", msg)
	}
	os.Exit(1)
}

func newGitCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "git",
		Short: "Source control: clone, status, commit, push, pull, branches (built in, no git binary needed)",
	}

	statusCmd := &cobra.Command{
		Use: "status", Short: "Show branch and changed files",
		Run: func(cmd *cobra.Command, args []string) {
			repo, err := gitOpen(dirFlag)
			if err != nil {
				gitFail(err)
			}
			head, err := repo.Head()
			branch := ""
			if err == nil {
				branch = head.Name().Short()
			}
			fmt.Println("BRANCH", branch)
			wt, err := repo.Worktree()
			if err != nil {
				gitFail(err)
			}
			st, err := wt.Status()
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
				code := fs.Worktree
				if fs.Staging != git.Unmodified && fs.Staging != git.Untracked {
					code = fs.Staging
				}
				fmt.Printf("FILE %c %s\n", code, p)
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
			head, _ := repo.Head()
			current := ""
			if head != nil {
				current = head.Name().Short()
			}
			iter, err := repo.Branches()
			if err != nil {
				gitFail(err)
			}
			_ = iter.ForEach(func(ref *plumbing.Reference) error {
				mark := " "
				if ref.Name().Short() == current {
					mark = "*"
				}
				fmt.Printf("BRANCHLINE %s %s\n", mark, ref.Name().Short())
				return nil
			})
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
			name := args[0]
			err = wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(name)})
			if err != nil {
				// Remote branch not checked out locally yet: create
				// the local branch at the remote branch's commit.
				hash := plumbing.ZeroHash
				if ref, rerr := repo.Reference(
					plumbing.NewRemoteReferenceName("origin", name), true); rerr == nil {
					hash = ref.Hash()
				}
				err = wt.Checkout(&git.CheckoutOptions{
					Branch: plumbing.NewBranchReferenceName(name),
					Create: true,
					Hash:   hash,
				})
				if err != nil {
					gitFail(fmt.Errorf("could not switch to branch %q: %v", name, err))
				}
			}
			fmt.Println("OK switched to", name)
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
			err = wt.Checkout(&git.CheckoutOptions{
				Branch: plumbing.NewBranchReferenceName(args[0]), Create: true})
			if err != nil {
				gitFail(err)
			}
			fmt.Println("OK created branch", args[0])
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
			if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
				gitFail(err)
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
			hash, err := wt.Commit(commitMsg, &git.CommitOptions{
				Author: &object.Signature{Name: name, Email: email, When: time.Now()},
			})
			if err != nil {
				gitFail(err)
			}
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
			head, _ := repo.Head()
			opts := &git.PushOptions{RemoteName: "origin", Auth: gitAuth(), Progress: os.Stdout}
			if head != nil {
				opts.RefSpecs = []config.RefSpec{
					config.RefSpec("refs/heads/" + head.Name().Short() +
						":refs/heads/" + head.Name().Short())}
			}
			err = repo.Push(opts)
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
			pullOpts := &git.PullOptions{RemoteName: "origin", Auth: gitAuth(), Progress: os.Stdout}
			if head, herr := repo.Head(); herr == nil {
				// Pull the branch we are on by name; relying on the
				// remote HEAD breaks when it points at a branch
				// that does not exist there.
				pullOpts.ReferenceName = head.Name()
			}
			err = wt.Pull(pullOpts)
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
			url := args[0]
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
				gitFail(err)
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
			st, err := wt.Status()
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
				_ = repo.DeleteRemote("origin")
				if _, err := repo.CreateRemote(&config.RemoteConfig{
					Name: "origin", URLs: []string{args[0]}}); err != nil {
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

	cmd.AddCommand(statusCmd, logCmd, branchCmd, checkoutCmd, branchCreateCmd,
		addCmd, commitCmd, pushCmd, pullCmd, cloneCmd, initCmd, diffCmd,
		remoteCmd, whoamiCmd, reposCmd, newGitLoginCmd())
	return cmd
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

// githubAPI GETs api.github.com with the env token. The token is
// only ever in the Authorization header of this request.
func githubAPI(path string, parse func([]byte) (string, error)) (string, error) {
	token := strings.TrimSpace(os.Getenv("AIXFY_GIT_TOKEN"))
	if token == "" {
		return "", fmt.Errorf("GitHub is not connected: connect your account in the app first")
	}
	req, err := http.NewRequest("GET", "https://api.github.com"+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Aixfy")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return "", fmt.Errorf("authentication required (GitHub rejected the token)")
	}
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("GitHub API error %d", resp.StatusCode)
	}
	return parse(body)
}
