package commands

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var (
	verboseFlag bool
	colorFlag   bool
	versionFlag bool
	dirFlag     string
	formatFlag  string
)

func getCwd() string {
	if dirFlag != "" {
		abs, err := filepath.Abs(services.ExpandHome(dirFlag))
		if err == nil {
			return abs
		}
		return dirFlag
	}
	cwd, _ := os.Getwd()
	return cwd
}

// applyYmlFlag applies a --yml value to the file service: with it,
// build/sync/sync build load that config file instead of the default
// aixfy.yml search. Empty means no override (default search, exactly
// as before). A missing file fails loudly here, naming the path as
// given — before sync can shrug and carry on with dev-deps only, or
// the build can bury it under a generic "invalid config" error.
func applyYmlFlag(fs *services.FileService, yml string) error {
	if strings.TrimSpace(yml) == "" {
		return nil
	}
	fs.SetConfigFile(yml)
	if info, err := os.Stat(fs.ConfigFile()); err != nil {
		return fmt.Errorf("Config file not found: %s", yml)
	} else if info.IsDir() {
		return fmt.Errorf("Config file is a directory: %s", yml)
	}
	return nil
}

// noPositionalArgs rejects a stray positional argument with a
// message that says what it is — a positional, not a command.
// cobra.NoArgs reports it as `unknown command "x" for "aixfy
// build"`, which sends the user looking for a command that does
// not exist (P2-14). Used by every command that takes flags
// only.
func noPositionalArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("unexpected argument %q — %s takes flags only", args[0], cmd.CommandPath())
	}
	return nil
}

// B8R11-01: a positional after the --help/-h flag ("build --help
// bogus", "--help bogus") used to print the help and exit 0 —
// Cobra short-circuits on the help flag before Args validation
// runs, so the junk was silently dropped, while the same request
// spelled through the help command ("help build bogus") already
// errors loudly (B8R10-02). The check below runs in the root help
// func, the one hook Cobra calls with the full arg list on the
// help path, and reports the junk after the help flag ("" when
// there is no help flag or no junk after it). The help command
// itself is exempt: "help build --help" keeps printing the help
// command's own help, per the finding (out of scope).
//
// B8R12-01 / D8R12-01: the same junk spelled before the flag
// ("build bogus --help") still printed the help and exited 0 —
// the pre-flag tokens were only walked to skip flag values, so a
// positional before --help never reached the scan. The check now
// collects those too and reports the ones the resolved command's
// own Args validator would reject, so both spellings of the same
// typo agree; a positional the command accepts ("create Foo
// --help", "migrate rush <path> --help") still exits 0.

// helpFlagJunk scans args for a --help/-h flag and returns the
// positional junk on the help path: the junk after the flag, plus
// any positional before it that the resolved command would
// reject. It returns the junk as a slice — never a joined
// string — because a single empty-string positional ("") joins
// to "", which a caller would misread as "no junk" (B8R13-01);
// callers join only for the message. Tokens before the help
// flag are walked to skip flag values (a value may itself look
// like a flag: "build --against --help" must not mistake
// "--help" for the help flag, and "build --help --against foo"
// must not mistake "foo" for junk); command-path words are
// consumed in order and are not positionals ("deps tree --help"
// carries "deps" and "tree" as path words, not as the tree
// command's arguments).
func helpFlagJunk(cmd *cobra.Command, args []string) []string {
	if cmd.Name() == "help" {
		return nil
	}
	helpSeen := false
	afterDashDash := false
	var junk []string
	var pre []string
	pathWords := strings.Fields(strings.TrimPrefix(cmd.CommandPath(), "aixfy"))
	pathIdx := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if helpSeen {
			if afterDashDash {
				junk = append(junk, arg)
				continue
			}
			if arg == "--" {
				afterDashDash = true
				continue
			}
			if strings.HasPrefix(arg, "-") && arg != "-" {
				// A flag after --help: skip it, and its
				// value when it takes one. Unknown flags
				// are left for Cobra, which already fails
				// them loudly ("--help --bogus" exits 1).
				i += helpFlagValueSkip(cmd, arg)
				continue
			}
			junk = append(junk, arg)
			continue
		}
		if afterDashDash {
			continue
		}
		if arg == "--" {
			afterDashDash = true
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			if isHelpFlagToken(cmd, arg) {
				helpSeen = true
				continue
			}
			i += helpFlagValueSkip(cmd, arg)
			continue
		}
		// A positional before the help flag: a command-path
		// word is not one, so consume the path words in
		// order and collect the rest.
		if pathIdx < len(pathWords) && arg == pathWords[pathIdx] {
			pathIdx++
			continue
		}
		pre = append(pre, arg)
	}
	if !helpSeen {
		return nil
	}
	if bad := rejectedPreHelpPositionals(cmd, pre); len(bad) > 0 {
		junk = append(bad, junk...)
	}
	return junk
}

// rejectedPreHelpPositionals reports the pre-help positionals the
// resolved command would reject on the non-help path, as a slice
// (nil when it would accept them all) — a joined string cannot
// represent a single empty-string positional (B8R13-01). With an
// Args validator that is the validator itself — every Args
// validator in this tree is a pure length check, so calling it
// here has no side effects. Two parent commands carry no Args
// validator because their arguments go through Run instead: deps
// rejects any argument in its RunE, so any pre-help positional
// is junk there; migrate accepts 0–2 path arguments, so a
// positional is junk only when it names no migration target,
// exactly as the non-help path would fail it
// (pickMigrateTarget, which only stats the filesystem). The
// root never reaches here with a non-empty pre-help positional
// — Cobra's Find rejects it first via legacyArgs — but a single
// empty string does reach here (legacyArgs lets "" through), so
// the fallthrough returns the slice itself, which is what makes
// root `"" --help` exit 1.
func rejectedPreHelpPositionals(cmd *cobra.Command, pre []string) []string {
	if len(pre) == 0 {
		return nil
	}
	if cmd.Args != nil {
		if err := cmd.Args(cmd, pre); err != nil {
			return pre
		}
		return nil
	}
	if cmd.Name() == "migrate" {
		if pickMigrateTarget(getCwd(), pre).kind == "" {
			return pre
		}
		return nil
	}
	return pre
}

// helpBoolValue parses a --help=<value> / -h=<value> the way
// pflag does. An invalid value never reaches here (Cobra fails
// flag parsing first), so it reports true.
func helpBoolValue(value string) bool {
	b, err := strconv.ParseBool(value)
	if err != nil {
		return true
	}
	return b
}

// isHelpFlagToken reports whether a flag token turns help on: a
// bare --help/-h, --help=<trueish>, or a short cluster
// containing h (-vh). A short flag that takes a value swallows
// the rest of its cluster as the value, so -ph is -p with value
// "h", not -p plus -h; an unknown shorthand is not a help flag
// (Cobra fails it loudly instead).
func isHelpFlagToken(cmd *cobra.Command, arg string) bool {
	if strings.HasPrefix(arg, "--") {
		name := arg[2:]
		if eq := strings.Index(name, "="); eq >= 0 {
			return name[:eq] == "help" && helpBoolValue(name[eq+1:])
		}
		return name == "help"
	}
	cluster := arg[1:]
	value := ""
	hasValue := false
	if eq := strings.Index(cluster, "="); eq >= 0 {
		value, cluster, hasValue = cluster[eq+1:], cluster[:eq], true
	}
	for j := 0; j < len(cluster); j++ {
		c := cluster[j]
		if c == 'h' {
			if hasValue && j == len(cluster)-1 {
				return helpBoolValue(value)
			}
			return true
		}
		f := lookupShortFlag(cmd, string(c))
		if f == nil || f.NoOptDefVal == "" {
			return false
		}
	}
	return false
}

// helpFlagValueSkip returns how many following args a flag token
// consumes as its value (0 or 1): a long flag without "=" that
// takes a value consumes the next arg; a short cluster consumes
// the next arg only when its last shorthand takes a value and no
// value is attached in the token itself.
func helpFlagValueSkip(cmd *cobra.Command, arg string) int {
	if strings.HasPrefix(arg, "--") {
		name := arg[2:]
		if strings.Contains(name, "=") {
			return 0
		}
		if f := lookupHelpFlag(cmd, name); f != nil && f.NoOptDefVal == "" {
			return 1
		}
		return 0
	}
	cluster := arg[1:]
	if eq := strings.Index(cluster, "="); eq >= 0 {
		return 0
	}
	for j := 0; j < len(cluster); j++ {
		f := lookupShortFlag(cmd, string(cluster[j]))
		if f == nil {
			return 0
		}
		if f.NoOptDefVal == "" {
			if j < len(cluster)-1 {
				return 0
			}
			return 1
		}
	}
	return 0
}

// lookupHelpFlag finds a long flag by name on cmd or any parent
// (persistent flags are inherited, and the help func runs after
// flag parsing merged them — but the walk covers the pre-merge
// shape too).
func lookupHelpFlag(cmd *cobra.Command, name string) *pflag.Flag {
	for c := cmd; c != nil; c = c.Parent() {
		if f := c.Flags().Lookup(name); f != nil {
			return f
		}
		if f := c.PersistentFlags().Lookup(name); f != nil {
			return f
		}
		if f := c.LocalFlags().Lookup(name); f != nil {
			return f
		}
	}
	return nil
}

// lookupShortFlag finds a shorthand flag on cmd or any parent.
func lookupShortFlag(cmd *cobra.Command, shorthand string) *pflag.Flag {
	for c := cmd; c != nil; c = c.Parent() {
		if f := c.Flags().ShorthandLookup(shorthand); f != nil {
			return f
		}
		if f := c.PersistentFlags().ShorthandLookup(shorthand); f != nil {
			return f
		}
		if f := c.LocalFlags().ShorthandLookup(shorthand); f != nil {
			return f
		}
	}
	return nil
}

// stdinIsTerminal reports whether stdin is a real terminal.
// /dev/null is a character device too, so a ModeCharDevice
// check cannot tell it from a TTY — `create ... </dev/null`
// used to pass the non-TTY guard and die on the first prompt
// instead (P2-15). Kept as a helper so the check is testable
// without going through the create Run closure (which exits).
func stdinIsTerminal() bool {
	return isatty.IsTerminal(os.Stdin.Fd())
}

// minSdkFlagError validates an explicitly passed --minSdk value.
// The flag defaults to 0 ("not passed"), so BuildCommand.Run
// cannot tell an explicit --minSdk 0 from an unset flag — but 0
// is not an API level, so passing it explicitly is an error
// (P2-06). The command wiring calls this with
// cmd.Flags().Changed("minSdk").
func minSdkFlagError(changed bool, value int) error {
	if changed && (value < 1 || value > 37) {
		return fmt.Errorf("--minSdk %d is out of range (1-37): pass an API level 1–37 or omit the flag", value)
	}
	return nil
}

// knownLongFlags is every long flag aixfy defines. normalizeArgs only
// rewrites a single-dash arg when it names one of these — anything else
// starting with "-" is a positional value or a combined short-flag
// cluster (-vd), and must be left alone for pflag to handle.
var knownLongFlags = map[string]bool{
	"verbose": true, "color": true, "version": true, "dir": true,
	"format": true,
	"debug":  true, "proguard": true, "r8": true, "optimize": true,
	"r8-dex": true, "blocks": true, "docs": true, "dx": true, "gradle": true,
	"maven": true, "minSdk": true, "kt": true, "keep-manifest": true,
	"versioned-aix": true, "force": true, "no-daemon": true, "all": true,
	"alphabetical": true, "against": true,
	"package": true, "author": true, "language": true, "ide": true,
	"dev-deps": true, "project-deps": true, "access-token": true,
	"in-place": true, "min-sdk": true, "filter": true, "init": true,
	"no-build": true, "list": true, "robolectric": true,
	"no-upgrade-check": true,
	"component":        true, "type": true, "print": true, "to": true,
	"yml":            true,
	"case-sensitive": true, "self": true, "manifest": true,
	"del-remote": true, "del-local": true, "no-sources": true,
	"dry-run": true, "update": true,
	// `aixfy apk` flags.
	"build": true, "output": true,
	// Hidden APK-packaging command flags.
	"keystore": true, "keystore-pass": true, "key-pass": true,
	"key-alias": true, "template": true, "bundle": true,
	"version-code": true,
	// `aixfy retrace` flags.
	"mapping": true,
	// Cobra's shell-completion subcommands (bash/zsh/fish/
	// powershell) define --no-descriptions; it only became visible
	// to the tree when newRootCmd started forcing the default
	// completion command into existence (final CLI audit 2026-11-23),
	// and the knownLongFlags backstop test requires every defined
	// long flag to be listed here.
	"no-descriptions": true,
	// Proposal + git flags (2026-12-25).
	"coverage": true, "message": true, "name": true, "private": true,
	"out": true, "check": true, "tag": true, "logcat": true,
	// Cobra's --help flag: it is registered lazily, so the
	// backstop test's walk never sees it — but -help must still
	// rewrite to --help like every other long flag (B8R13-02),
	// or pflag reads it as the short cluster h-e-l-p and fails
	// with a cryptic "unknown shorthand flag: 'e' in -elp".
	"help": true,
}

func normalizeArgs(args []string) []string {
	if len(args) <= 1 {
		return args
	}
	var normalized []string
	normalized = append(normalized, args[0])

	// Everything after "--" is positional, never a flag.
	afterDashDash := false
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if afterDashDash {
			normalized = append(normalized, arg)
			continue
		}
		if arg == "--" {
			afterDashDash = true
			normalized = append(normalized, arg)
			continue
		}
		// Only single-dash, multi-char args are candidates, and only
		// when they name a known long flag (allowing "-flag=value").
		if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") || len(arg) < 3 {
			normalized = append(normalized, arg)
			continue
		}
		name := arg[1:]
		if eq := strings.Index(name, "="); eq >= 0 {
			name = name[:eq]
		}
		if knownLongFlags[name] {
			normalized = append(normalized, "--"+arg[1:])
		} else {
			normalized = append(normalized, arg)
		}
	}
	return normalized
}

// sanitizeProcessTmpEnv applies utils.SanitizeTmpEnv to this
// process's own environment (see Execute).
func sanitizeProcessTmpEnv() {
	for _, kv := range utils.SanitizeTmpEnv(os.Environ()) {
		for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
			if strings.HasPrefix(kv, key+"=") {
				_ = os.Setenv(key, strings.TrimPrefix(kv, key+"="))
			}
		}
	}
}

func Execute() {
	// Android exposes no trust store to a pure-Go binary, so
	// HTTPS (git clone, GitHub login, upgrade) died with x509
	// unknown-authority on the phone. Install the bundled roots
	// before anything can make a request.
	utils.InstallRootCAs()

	os.Args = normalizeArgs(os.Args)

	// Sanitise this process's own TMPDIR before anything runs:
	// Go temp calls (os.MkdirTemp("") in check/apk and the hidden packaging command,
	// the resolver's bundled-verify dir, retrace spooling) read
	// $TMPDIR directly, so a bad inherited value (the real
	// Termux app's tmp path inside the Aixfy app, 2026-12-17)
	// broke the package phase of an otherwise-good build even
	// after every child spawn was sanitised. The replacement
	// is the app-owned temp dir; children inherit it good.
	sanitizeProcessTmpEnv()

	// A previous upgrade leaves its predecessor as <exe>.old (on
	// Windows the running binary cannot be deleted, so the cleanup
	// at the end of that upgrade silently fails). Remove it now, on
	// every run, so it never piles up between upgrades.
	if exe, err := os.Executable(); err == nil {
		removeStaleOldBinary(exe)
	}

	os.Exit(runRootCmd(newRootCmd()))
}

// isUsageError reports whether err is a command-line usage
// mistake (the kind --help fixes), as opposed to a build/sync
// failure the help text cannot help with.
func isUsageError(err error) bool {
	msg := err.Error()
	for _, marker := range []string{
		"unknown command", "unknown flag", "unknown shorthand flag",
		"invalid argument", "requires at least", "requires exactly",
		"arg(s), received", "flag needs an argument", "unknown help topic",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// runRootCmd runs the root command and returns the process exit code:
// 0 on success, 1 on error. Cobra prints a command error (and
// usage, where it applies) to stderr exactly once; nothing here
// prints it a second time — Execute() used to fmt.Println(err) as
// well, so every error showed twice (once as "Error: ..." on
// stderr, once bare on stdout).
func runRootCmd(rootCmd *cobra.Command) int {
	cmd, err := rootCmd.ExecuteC()
	if err != nil {
		// SilenceUsage keeps a typo to one error line; add the
		// one hint that replaces the usage flood — but only
		// for a usage error (unknown flag/command, bad
		// argument count). A build/sync failure used to get
		// "Run 'aixfy build --help' for usage." stapled under
		// its clean error, which says nothing about the
		// failure. Cobra's own unknown-command error and the
		// help-topic errors already carry their hint.
		if isUsageError(err) && !strings.Contains(err.Error(), "unknown command") && !strings.Contains(err.Error(), "run `aixfy") {
			path := "aixfy"
			if cmd != nil {
				path = cmd.CommandPath()
			}
			fmt.Fprintf(os.Stderr, "Run '%s --help' for usage.\n", path)
		}
		return 1
	}
	// B8R11-01: the help func cannot return an error — Cobra
	// treats a help display as success — so it records junk after
	// --help in an annotation and this returns 1 instead.
	if rootCmd.Annotations["aixfy.helpJunk"] != "" {
		return 1
	}
	return 0
}

// newRootCmd builds the root command with all subcommands, exactly
// as Execute() runs it. Tests use it to exercise the real command
// tree (flag parsing, arg validation) without going through
// Execute()'s os.Exit.
func newRootCmd() *cobra.Command {
	var rootCmd = &cobra.Command{
		Use: "aixfy",
		// A typo'd command or flag is one error line plus a
		// help hint (runRootCmd), never the full usage flood.
		// `aixfy --help` still prints the full help.
		SilenceUsage:               true,
		SuggestionsMinimumDistance: 2,
		Short:                      "Aixfy is a fast and feature rich extension builder for MIT App Inventor 2. Developed by Riad.",
		Long:                       `Aixfy CLI — a fast, feature-rich extension builder for MIT App Inventor 2, written in Go.`,
		Run: func(cmd *cobra.Command, args []string) {
			if versionFlag {
				printVersion()
				os.Exit(0)
			}

			// Initialize Services
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag

			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			printLogo()
			runInteractiveMenu(fs, lgr, lib)
		},
	}

	rootCmd.PersistentFlags().StringVar(&dirFlag, "dir", "", "Use this project directory instead of the current one.")
	rootCmd.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "Show debug logging as well.")
	// --color is persistent so every subcommand accepts it. It is
	// wired in PersistentPreRun below: --color=false forces color off.
	// When it is on (the default) the color library's own detection
	// (TTY, NO_COLOR, TERM=dumb) is left alone — forcing color on
	// would spray ANSI codes into piped logs.
	rootCmd.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "Colourise the output (pass --color=false for plain output).")
	// --format is persistent so every subcommand accepts it.
	// "json" switches the logger to one JSON object per line
	// (level + message, task start/done events) for machine
	// parsing — the Android app's log parser. It changes only
	// the log sink, never build logic; the default (empty) output
	// is unchanged.
	rootCmd.PersistentFlags().StringVar(&formatFlag, "format", "", "Output format: empty (human-readable, default) or \"json\" (one JSON object per log line; check, size, diff and version print one JSON object instead of human text).")
	// --version is a root-local flag, not a persistent one (C-R10):
	// persistent meant `aixfy build -V` printed the version and
	// exited 0 without building — a one-letter typo for -v (verbose)
	// silently turned any subcommand into a successful no-op. Now
	// only bare `aixfy --version` / `-V` and `aixfy version` answer
	// it (the root Run below, and the version subcommand); a
	// subcommand given -V fails loudly with "unknown flag" instead
	// of doing nothing. P2-14's persistent form is what made the
	// typo silent, so it is gone, not kept.
	rootCmd.Flags().BoolVarP(&versionFlag, "version", "V", false, "Print the version and exit.")

	// PersistentPreRun runs before every command (root and
	// subcommands): the one place --color and --format can be
	// honored for all of them.
	rootCmd.PersistentPreRun = func(cmd *cobra.Command, args []string) {
		// Inside the Android app (AIXFY_TERMUX_ENV=1) only the
		// hidden APK-packaging command refuses here, on the resolved
		// command — the terminal's own check only saw the first
		// typed word, so a global flag in front used to slip past it.
		// upgrade/uninstall/ide run in the app (installer /
		// uninstall screen / editor files).
		if !refuseAppDisabledCommand(cmd) {
			os.Exit(1)
		}
		if !colorFlag || os.Getenv("TERM") == "dumb" {
			color.NoColor = true
		}
		// -v is process-wide: every Logger built from here on
		// starts at debug level, including in commands that
		// never set lgr.Debug themselves.
		services.Verbose = verboseFlag
		switch formatFlag {
		case "":
		case "json":
			color.NoColor = true
			services.JSONFormat = true
		default:
			fmt.Fprintf(os.Stderr, "Error: unknown --format %q (want \"\" or \"json\")\n", formatFlag)
			os.Exit(1)
		}
	}

	// The default help command prints "Unknown help topic" for a
	// bogus topic and exits 0 (P2-14). This one keeps the default
	// behaviour for a known topic (and for bare `aixfy help`,
	// which shows the root help), but returns an error for an
	// unknown topic, so the exit code is 1 — including a bogus
	// subtopic after a valid parent (B8R10-02: "help deps bogus"
	// used to show the deps help and exit 0).
	rootCmd.SetHelpCommand(&cobra.Command{
		Use:     "help [command]",
		Short:   "Help about any command",
		GroupID: "system",
		Long: `Help provides help for any command in the application.
Simply type aixfy help [path to command] for full details.`,
		ValidArgsFunction: func(c *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
			cmd, _, e := c.Root().Find(args)
			if e != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			if cmd == nil {
				cmd = c.Root()
			}
			var completions []cobra.Completion
			for _, subCmd := range cmd.Commands() {
				if strings.HasPrefix(subCmd.Name(), toComplete) {
					completions = append(completions, cobra.CompletionWithDesc(subCmd.Name(), subCmd.Short))
				}
			}
			return completions, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(c *cobra.Command, args []string) error {
			cmd, leftovers, e := c.Root().Find(args)
			if cmd == nil || e != nil {
				return fmt.Errorf("unknown help topic %q — run `aixfy help` for the command list", strings.Join(args, " "))
			}
			// Find returns the deepest matched command plus the
			// args it could not match, without error — so a bogus
			// subtopic after a valid parent ("help deps bogus")
			// used to silently show the parent's help and exit 0
			// (B8R10-02). A trailing topic that is not one of the
			// parent's subcommands is an unknown topic too.
			// Flag-looking leftovers ("help build --help") are
			// not topics and stay ignored.
			var unknown []string
			for _, a := range leftovers {
				if !strings.HasPrefix(a, "-") {
					unknown = append(unknown, a)
				}
			}
			if len(unknown) > 0 {
				// At the root there is no parent command to point
				// at: "aixfy help aixfy" is not a valid topic (it
				// errors the same way), so suggest the command
				// list instead — the same wording the Find-error
				// branch above and the help-func root branch use.
				if cmd.Root() == cmd {
					return fmt.Errorf("unknown help topic %q for %q — run `aixfy help` for the command list", strings.Join(unknown, " "), cmd.CommandPath())
				}
				parent := strings.TrimPrefix(cmd.CommandPath(), "aixfy ")
				return fmt.Errorf("unknown help topic %q for %q — run `aixfy help %s` for its subcommands", strings.Join(unknown, " "), cmd.CommandPath(), parent)
			}
			cmd.InitDefaultHelpFlag()
			cmd.InitDefaultVersionFlag()
			return cmd.Help()
		},
	})

	// Register Subcommands
	registerSubcommands(rootCmd)

	// Cobra's default completion command carries Args: NoArgs but no
	// Run, so it is not runnable and `aixfy completion bogus` prints
	// help and exits 0 instead of failing (cobra returns ErrHelp for
	// a non-runnable command before validating args — same shape as
	// the `deps bogus` bug above). Giving it a Run that prints help
	// makes it runnable, so NoArgs is enforced: a bogus shell errors
	// loudly, bare `aixfy completion` still shows help, and the real
	// shell subcommands are unaffected (final CLI audit 2026-11-23).
	rootCmd.InitDefaultCompletionCmd()
	for _, sub := range rootCmd.Commands() {
		if sub.Name() == "completion" {
			// help and completion carry no group of their own, so
			// cobra would list them under a trailing "Additional
			// Commands:" heading — they belong with the system
			// commands instead. (help gets its GroupID on the
			// SetHelpCommand literal above.)
			sub.GroupID = "system"
			sub.Run = func(cmd *cobra.Command, args []string) {
				_ = cmd.Help()
			}
		}
	}

	// B8R11-01: reject a positional after --help/-h. Cobra prints
	// help and exits 0 as soon as the help flag is set, before
	// Args validation runs — so without this the junk is silently
	// dropped. B8R12-01 / D8R12-01 extended it to a positional
	// before the flag ("build bogus --help"), which helpFlagJunk
	// now validates against the resolved command's own Args
	// validator. The help func is the one hook Cobra calls with
	// the full arg list on that path (ExecuteC invokes it with
	// the resolved command and the original args on ErrHelp, and
	// Help() with empty args, which never trips the scan). On
	// junk it prints the error once — same wording as the
	// B8R10-02 help-topic error — records it in an annotation
	// for runRootCmd to turn into exit 1, and prints no help;
	// every clean help path delegates to the default help func
	// unchanged.
	defaultHelpFunc := rootCmd.HelpFunc()
	rootCmd.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if junk := helpFlagJunk(cmd, args); len(junk) > 0 {
			junkJoined := strings.Join(junk, " ")
			var msg string
			if cmd.Root() == cmd {
				msg = fmt.Sprintf("unknown help topic %q for %q — run `aixfy help` for the command list", junkJoined, cmd.CommandPath())
			} else {
				parent := strings.TrimPrefix(cmd.CommandPath(), "aixfy ")
				msg = fmt.Sprintf("unknown help topic %q for %q — run `aixfy help %s` for its subcommands", junkJoined, cmd.CommandPath(), parent)
			}
			fmt.Fprintln(cmd.ErrOrStderr(), "Error: "+msg)
			root := cmd.Root()
			if root.Annotations == nil {
				root.Annotations = map[string]string{}
			}
			root.Annotations["aixfy.helpJunk"] = msg
			return
		}
		defaultHelpFunc(cmd, args)
	})

	return rootCmd
}

// daemonLong is the shared help text for the five *-daemon
// commands: what the daemon buys, and the enablement rule
// (default-on everywhere since 2026-12-14, with the opt-outs
// named).
func daemonLong(benefit, envVar string) string {
	return benefit + " It is on by default on desktop and Android alike and starts itself when a build needs it (the Android app also warms it at launch). Run `aixfy daemon disable` to turn every daemon off persistently, set " + envVar + "=0 to turn just this one off per shell, or start it by hand with the start subcommand below. --no-daemon on a build (or AIXFY_NO_DAEMON=1) forces it off anywhere. It exits by itself after 1800s idle, and never breaks a build when it is unavailable (the build falls back to a cold run)."
}

// daemonStepStart/daemonStepDone bracket a daemon start/stop:
// the step line prints at once, the task heartbeat speaks if
// the step runs long (a warmup or a stop queued behind a
// compile can take minutes on a phone), and the caller's
// summary line carries the elapsed time. These phases used to
// be silent from invocation to done.
func daemonStepStart(lgr *services.Logger, title string) time.Time {
	lgr.StartTask(title)
	return time.Now()
}

func daemonStepDone(lgr *services.Logger, err error) {
	lgr.StopTask(err == nil)
}

func registerSubcommands(rootCmd *cobra.Command) {
	// Build Command
	var debugFlag bool
	var pgFlag bool
	var r8Flag bool
	var optimizeFlag bool
	var r8DexFlag bool
	var blocksFlag bool
	var docsFlag bool
	var dxFlag bool
	var gradleFlag bool
	var mavenFlag bool
	var minSdkFlag int
	var ktFlag bool
	var keepManifestFlag bool
	var versionedAixFlag bool
	var forceFlag bool
	var noDaemonFlag bool
	var alphabeticalFlag bool
	var againstFlag string
	var ymlFlag string

	var buildCmd = &cobra.Command{
		Use:   "build",
		Short: "Build the extension project in current working directory.",
		// No positionals: the build runs on the current directory,
		// with flags only. NoArgs makes a stray argument a loud
		// error instead of silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, ymlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			if dxFlag {
				r8DexFlag = true
			}
			// --r8-dex and --dx are deprecated aliases of --r8 (there
			// is no separate R8-dexer path): fold them into r8Flag so
			// all three fingerprint and behave identically. Run does
			// the same fold for direct callers. Warn here, at the
			// fold: by the time Run is called r8DexFlag is already
			// false, so a warning inside Run would never fire on
			// this path.
			if r8DexFlag {
				lgr.Warn("--r8-dex / --dx is deprecated: use --r8 instead — there is no separate R8-dexer path, both behave exactly like --r8")
				r8Flag = true
				r8DexFlag = false
			}

			if err := minSdkFlagError(cmd.Flags().Changed("minSdk"), minSdkFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			builder := NewBuildCommand(fs, lgr, lib)
			builder.docs = docsFlag
			builder.docsSet = cmd.Flags().Changed("docs")
			builder.versionedSet = cmd.Flags().Changed("versioned-aix")
			builder.forceRebuild = forceFlag
			builder.noDaemon = noDaemonFlag
			builder.againstAix = againstFlag
			os.Exit(builder.Run(debugFlag, pgFlag, r8Flag, optimizeFlag, r8DexFlag, blocksFlag, keepManifestFlag, gradleFlag, mavenFlag, minSdkFlag, ktFlag, versionedAixFlag, alphabeticalFlag))
		},
	}
	buildCmd.Flags().BoolVarP(&debugFlag, "debug", "d", false, "Debug build: keeps intermediate files (sources.jar, desugar output) and compiles Java with -g debug info, instead of stripping them.")
	buildCmd.Flags().BoolVarP(&pgFlag, "proguard", "r", false, "Release build: shrink and obfuscate with ProGuard for a smaller .aix. Cannot be combined with --r8.")
	buildCmd.Flags().BoolVarP(&r8Flag, "r8", "s", false, "Release build: shrink and obfuscate with R8 for a smaller .aix. Cannot be combined with --proguard.")
	buildCmd.Flags().BoolVarP(&optimizeFlag, "optimize", "o", false, "Make the .aix as small as possible: hardest zip compression, and drop entries nothing reads at runtime (Kotlin metadata files when kotlin-reflect is absent, module-info).")
	buildCmd.Flags().BoolVarP(&r8DexFlag, "r8-dex", "x", false, "Deprecated alias of --r8 (kept for compatibility). There is no separate R8-dexer path; --r8-dex behaves exactly like --r8 (passing it prints a deprecation warning).")
	buildCmd.Flags().BoolVarP(&blocksFlag, "blocks", "b", false, "Generate block images as PNGs into out/blocks/ (one per block, plus a combined image per platform and component).")
	buildCmd.Flags().BoolVar(&docsFlag, "docs", false, "Generate documentation (out/documentation.md) and block images for this build. Off by default so a plain build only builds the extension; set gen_docs: true in aixfy.yml to always generate them (--docs=false overrides that for one build).")
	buildCmd.Flags().BoolVar(&dxFlag, "dx", false, "Deprecated alias of --r8 (kept for compatibility). There is no separate R8-dexer path; --dx behaves exactly like --r8 (passing it prints a deprecation warning).")
	buildCmd.Flags().BoolVar(&gradleFlag, "gradle", false, "Resolve dependencies with Gradle.")
	buildCmd.Flags().BoolVar(&mavenFlag, "maven", false, "Resolve dependencies with Maven.")
	buildCmd.Flags().IntVar(&minSdkFlag, "minSdk", 0, "Override the minimum Android API level (1-37).")
	buildCmd.Flags().BoolVar(&ktFlag, "kt", false, "Treat the project as Kotlin: bundle the Kotlin standard library, keep its module and metadata while merging dependencies, and shrink with R8.")
	buildCmd.Flags().BoolVarP(&keepManifestFlag, "keep-manifest", "m", false, "Deprecated compatibility-only flag: manifest classes are always kept, so this flag no longer changes anything (passing it prints a deprecation warning).")
	buildCmd.Flags().BoolVar(&versionedAixFlag, "versioned-aix", false, "Name the output <package>-v<version>.aix instead of <package>.aix (also settable with 'versioned_aix: true' in aixfy.yml; --versioned-aix=false overrides that for one build).")
	buildCmd.Flags().BoolVarP(&forceFlag, "force", "f", false, "Ignore the incremental-build cache and rebuild everything from scratch.")
	buildCmd.Flags().BoolVar(&noDaemonFlag, "no-daemon", false, "Disable every warm daemon for this build and run each tool in a fresh JVM (also settable with AIXFY_NO_DAEMON=1).")
	buildCmd.Flags().BoolVarP(&alphabeticalFlag, "alphabetical", "a", false, "Order blocks alphabetically (A–Z) within each kind — methods, events and properties — instead of source-code order. Applies to the docs, the block images and the Designer flyout.")
	buildCmd.Flags().StringVar(&againstFlag, "against", "", "Compare the new build's blocks against this previous .aix for the version-bump guard (default: the last built .aix). Warns loudly when blocks changed without a @DesignerComponent version bump. A missing or unreadable file fails the build.")
	buildCmd.Flags().StringVar(&ymlFlag, "yml", "", "Load the build config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	// Clean Command
	var cleanAllFlag bool
	var cleanCmdYmlFlag string
	var cleanCmd = &cobra.Command{
		Use:   "clean",
		Short: "Delete old build files and caches.",
		// No positionals: clean works on the current directory.
		// NoArgs makes a stray argument a loud error instead of
		// silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, cleanCmdYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			cleaner := NewCleanCommand(fs, lgr)
			os.Exit(cleaner.Run(cleanAllFlag))
		},
	}
	cleanCmd.Flags().BoolVarP(&cleanAllFlag, "all", "x", false, "Delete the out/ directory as well.")
	cleanCmd.Flags().StringVar(&cleanCmdYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	// Uninstall Command
	var uninstallForceFlag bool
	var uninstallDryRunFlag bool
	var uninstallCmd = &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the entire Aixfy installation.",
		Long:  "Removes the whole Aixfy installation: the install dir (tool tree and binary), the per-user data dir, the Gradle module cache (~/.aixfy-gradle), a leftover <install dir>.tmp stage dir from an interrupted install, and the install dir's PATH entry.\n\nYour extension projects are never touched — their sources, .AIXFY/ and out/ stay exactly where they are; only the tool itself goes.\n\nAsks for confirmation (type yes) unless --force is given. --dry-run lists what would be removed without removing anything.\n\nIn the Aixfy Android app this opens the Android uninstall screen for the app instead — Android removes the app and its data, and your projects on shared storage stay.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			uninstaller := NewUninstallCommand(fs, lgr)
			os.Exit(uninstaller.Run(uninstallForceFlag, uninstallDryRunFlag))
		},
	}
	uninstallCmd.Flags().BoolVarP(&uninstallForceFlag, "force", "f", false, "Remove everything without asking for confirmation.")
	uninstallCmd.Flags().BoolVar(&uninstallDryRunFlag, "dry-run", false, "List what would be removed without removing anything.")

	// Kotlin daemon commands — the warm-JVM Kotlin compiler
	// (see kotlin_daemon.go). The daemon starts itself on the
	// first Kotlin build, exits by itself after 1800s idle, and
	// never breaks a build when it is unavailable. These three
	// subcommands are the manual controls: start it and warm it
	// up (the app calls this at launch, so the first build
	// compiles warm), stop it now (the app calls this when it
	// exits), or check whether it is alive.
	var kotlinDaemonCmd = &cobra.Command{
		Use:   "kotlin-daemon",
		Short: "Manage the warm Kotlin compiler daemon.",
		Long:  daemonLong("The Kotlin daemon keeps one JVM hot across builds so Kotlin compiles in ~1-2s instead of ~17s cold.", "AIXFY_KOTLIN_DAEMON"),
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			_ = cmd.Help()
		},
	}
	var kotlinDaemonStartCmd = &cobra.Command{
		Use:   "start",
		Short: "Start the warm Kotlin compiler daemon and warm it up.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			// Detached post-build warmer children wait for the
			// spawning build to finish first (no-op otherwise).
			waitForBuildLockRelease()
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			cp, err := lib.AixfycClasspath()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			bc := NewBuildCommand(fs, lgr, lib)
			major, err := bc.getJavaMajorVersionE()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newKotlinDaemonClient(fs, nil, nil, false, bc.javaExe(), major, cp)
			// A detached post-build warmer carries its spawn-time
			// stop-epoch snapshot; a stop issued after it was
			// queued cancels this start (no-op for explicit starts).
			client.startEpoch, client.startEpochSet = daemonWarmerEpoch()
			// The warmup compiles a trivial class: it still
			// resolves kotlin.Any, so the stdlib goes on its
			// classpath, and kapt runs stubs-only against the
			// processor jar, like a real build. A resolution
			// failure here is not fatal to starting — the
			// warmup then reports the compiler's own error.
			var stdlib []string
			if jars, err := lib.KotlinRuntimeJars(utils.DefaultKtVersion); err == nil {
				stdlib = jars
			}
			procJar, _ := lib.ProcessorJar()
			stepStart := daemonStepStart(lgr, "Starting the Kotlin daemon and warming it up")
			started, _, err := client.start(stdlib, procJar)
			daemonStepDone(lgr, err)
			if err != nil {
				if started {
					lgr.Err(fmt.Sprintf("Kotlin daemon started, but the warmup failed: %v — the daemon is running cold; a build will retry warming it in the background.", err))
				} else {
					lgr.Err(err.Error())
				}
				os.Exit(1)
			}
			if started {
				lgr.Info(fmt.Sprintf("Kotlin daemon started and warmed up — the first Kotlin build now compiles warm. (%.1fs)", time.Since(stepStart).Seconds()))
			} else {
				lgr.Info(fmt.Sprintf("Kotlin daemon already running and warm. (%.1fs)", time.Since(stepStart).Seconds()))
			}
		},
	}
	var kotlinDaemonStopCmd = &cobra.Command{
		Use:   "stop",
		Short: "Stop the warm Kotlin compiler daemon.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newKotlinDaemonClient(fs, nil, nil, false, "", 0, nil)
			stepStart := daemonStepStart(lgr, "Stopping the Kotlin daemon")
			stopErr := client.stop()
			daemonStepDone(lgr, stopErr)
			if stopErr != nil {
				lgr.Err(stopErr.Error())
				os.Exit(1)
			}
			lgr.Info(fmt.Sprintf("Kotlin daemon stopped. (%.1fs)", time.Since(stepStart).Seconds()))
		},
	}
	var kotlinDaemonStatusCmd = &cobra.Command{
		Use:   "status",
		Short: "Show whether the warm Kotlin compiler daemon is running.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			// Best-effort fingerprint inputs: when the compiler
			// jar or java cannot be resolved, status still
			// reports the daemon's liveness and says the
			// fingerprint is unknown instead of failing.
			client := newKotlinDaemonClient(fs, nil, nil, false, "", 0, nil)
			if lib, err := services.NewLibService(fs, lgr); err == nil {
				if cp, err := lib.AixfycClasspath(); err == nil {
					bc := NewBuildCommand(fs, lgr, lib)
					if major, err := bc.getJavaMajorVersionE(); err == nil {
						client = newKotlinDaemonClient(fs, nil, nil, false, bc.javaExe(), major, cp)
					}
				}
			}
			st, listening, fpKnown, fpMatches, err := client.status()
			if err != nil {
				lgr.Info("Kotlin daemon: not running.")
				os.Exit(0)
			}
			started := time.Unix(st.StartedUnix, 0).Format("2006-01-02 15:04:05")
			if !listening {
				lgr.Info(fmt.Sprintf("Kotlin daemon: recorded on port %d (pid %d, started %s) but not answering — it is stale; the next Kotlin build restarts it.", st.Port, st.PID, started))
				os.Exit(0)
			}
			fpNote := "unknown (could not check the compiler jar)"
			if fpKnown {
				if fpMatches {
					fpNote = "matches the current compiler jar"
				} else {
					fpNote = "does NOT match the current compiler jar — the next Kotlin build restarts the daemon"
				}
			}
			lgr.Info(fmt.Sprintf("Kotlin daemon: listening on 127.0.0.1:%d (pid %d, started %s). Compiler fingerprint: %s.", st.Port, st.PID, started, fpNote))
		},
	}
	kotlinDaemonCmd.AddCommand(kotlinDaemonStartCmd, kotlinDaemonStopCmd, kotlinDaemonStatusCmd)

	// Xtend daemon commands — the warm-JVM Xtend compiler
	// (see xtend_daemon.go). Same shape as kotlin-daemon: the
	// daemon starts itself on the first Xtend build, exits by
	// itself after 1800s idle, and never breaks a build when it
	// is unavailable. These three subcommands are the manual
	// controls: start it and warm it up (the app calls this at
	// launch, so the first build compiles warm), stop it now
	// (the app calls this when it exits), or check whether it
	// is alive.
	var xtendDaemonCmd = &cobra.Command{
		Use:   "xtend-daemon",
		Short: "Manage the warm Xtend compiler daemon.",
		Long:  daemonLong("The Xtend daemon keeps one JVM hot across builds so Xtend compiles in ~1s instead of ~4.5s cold.", "AIXFY_XTEND_DAEMON"),
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			_ = cmd.Help()
		},
	}
	var xtendDaemonStartCmd = &cobra.Command{
		Use:   "start",
		Short: "Start the warm Xtend compiler daemon and warm it up.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			// Detached post-build warmer children wait for the
			// spawning build to finish first (no-op otherwise).
			waitForBuildLockRelease()
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			cp, err := lib.AixfyXtendClasspath()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			bc := NewBuildCommand(fs, lgr, lib)
			major, err := bc.getJavaMajorVersionE()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newXtendDaemonClient(fs, nil, nil, false, bc.javaExe(), major, cp)
			// A detached post-build warmer carries its spawn-time
			// stop-epoch snapshot; a stop issued after it was
			// queued cancels this start (no-op for explicit starts).
			client.startEpoch, client.startEpochSet = daemonWarmerEpoch()
			// The warmup compiles a trivial class with one
			// string-template method: it still needs the two
			// Xtend runtime libraries on its classpath, like a
			// real build. A resolution failure here is not
			// fatal to starting — the warmup then reports the
			// compiler's own error.
			var runtimeJars []string
			if jars, err := lib.XtendRuntimeJars(); err == nil {
				runtimeJars = jars
			}
			stepStart := daemonStepStart(lgr, "Starting the Xtend daemon and warming it up")
			started, _, err := client.start(runtimeJars, "")
			daemonStepDone(lgr, err)
			if err != nil {
				if started {
					lgr.Err(fmt.Sprintf("Xtend daemon started, but the warmup failed: %v — the daemon is running cold; a build will retry warming it in the background.", err))
				} else {
					lgr.Err(err.Error())
				}
				os.Exit(1)
			}
			if started {
				lgr.Info(fmt.Sprintf("Xtend daemon started and warmed up — the first Xtend build now compiles warm. (%.1fs)", time.Since(stepStart).Seconds()))
			} else {
				lgr.Info(fmt.Sprintf("Xtend daemon already running and warm. (%.1fs)", time.Since(stepStart).Seconds()))
			}
		},
	}
	var xtendDaemonStopCmd = &cobra.Command{
		Use:   "stop",
		Short: "Stop the warm Xtend compiler daemon.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newXtendDaemonClient(fs, nil, nil, false, "", 0, nil)
			stepStart := daemonStepStart(lgr, "Stopping the Xtend daemon")
			stopErr := client.stop()
			daemonStepDone(lgr, stopErr)
			if stopErr != nil {
				lgr.Err(stopErr.Error())
				os.Exit(1)
			}
			lgr.Info(fmt.Sprintf("Xtend daemon stopped. (%.1fs)", time.Since(stepStart).Seconds()))
		},
	}
	var xtendDaemonStatusCmd = &cobra.Command{
		Use:   "status",
		Short: "Show whether the warm Xtend compiler daemon is running.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			// Best-effort fingerprint inputs: when the compiler
			// jar or java cannot be resolved, status still
			// reports the daemon's liveness and says the
			// fingerprint is unknown instead of failing.
			client := newXtendDaemonClient(fs, nil, nil, false, "", 0, nil)
			if lib, err := services.NewLibService(fs, lgr); err == nil {
				if cp, err := lib.AixfyXtendClasspath(); err == nil {
					bc := NewBuildCommand(fs, lgr, lib)
					if major, err := bc.getJavaMajorVersionE(); err == nil {
						client = newXtendDaemonClient(fs, nil, nil, false, bc.javaExe(), major, cp)
					}
				}
			}
			st, listening, fpKnown, fpMatches, err := client.status()
			if err != nil {
				lgr.Info("Xtend daemon: not running.")
				os.Exit(0)
			}
			started := time.Unix(st.StartedUnix, 0).Format("2006-01-02 15:04:05")
			if !listening {
				lgr.Info(fmt.Sprintf("Xtend daemon: recorded on port %d (pid %d, started %s) but not answering — it is stale; the next Xtend build restarts it.", st.Port, st.PID, started))
				os.Exit(0)
			}
			fpNote := "unknown (could not check the compiler jar)"
			if fpKnown {
				if fpMatches {
					fpNote = "matches the current compiler jar"
				} else {
					fpNote = "does NOT match the current compiler jar — the next Xtend build restarts the daemon"
				}
			}
			lgr.Info(fmt.Sprintf("Xtend daemon: listening on 127.0.0.1:%d (pid %d, started %s). Compiler fingerprint: %s.", st.Port, st.PID, started, fpNote))
		},
	}
	xtendDaemonCmd.AddCommand(xtendDaemonStartCmd, xtendDaemonStopCmd, xtendDaemonStatusCmd)

	// Javac daemon commands — the warm-JVM javac compiler (see
	// javac_daemon.go). Same shape as kotlin-daemon /
	// xtend-daemon: the daemon starts itself on the first Java
	// build, exits by itself after 1800s idle, and never breaks a
	// build when it is unavailable. These three subcommands are
	// the manual controls: start it and warm it up (the app
	// calls this at launch, so the first build compiles warm),
	// stop it now (the app calls this when it exits), or check
	// whether it is alive.
	var javacDaemonCmd = &cobra.Command{
		Use:   "javac-daemon",
		Short: "Manage the warm javac compiler daemon.",
		Long:  daemonLong("The javac daemon keeps one JVM hot across builds so both javac passes (pre-pass and annotation processor) run in ~100ms instead of ~1.5s cold each.", "AIXFY_JAVAC_DAEMON"),
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			_ = cmd.Help()
		},
	}
	var javacDaemonStartCmd = &cobra.Command{
		Use:   "start",
		Short: "Start the warm javac compiler daemon and warm it up.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			// Detached post-build warmer children wait for the
			// spawning build to finish first (no-op otherwise).
			waitForBuildLockRelease()
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			jar, err := lib.DaemonToolsJar()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			bc := NewBuildCommand(fs, lgr, lib)
			major, err := bc.getJavaMajorVersionE()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			// The daemon is project-independent: each
			// build request carries its own env sidecar
			// (see javac_daemon.go), so start needs no
			// project env at all.
			client := newJavacDaemonClient(fs, nil, lgr.Dbg, verboseFlag, bc.javaExe(), major, jar)
			// A detached post-build warmer carries its spawn-time
			// stop-epoch snapshot; a stop issued after it was
			// queued cancels this start (no-op for explicit starts).
			client.startEpoch, client.startEpochSet = daemonWarmerEpoch()
			// An explicit start (the app's prewarm) runs the
			// deep warmup, like a build's in-process
			// background starter (see
			// javacDaemonWarmupExtraArgs).
			client.deepWarmup = true
			stepStart := daemonStepStart(lgr, "Starting the javac daemon and warming it up")
			started, _, err := client.start(nil, "")
			daemonStepDone(lgr, err)
			if err != nil {
				if started {
					lgr.Err(fmt.Sprintf("javac daemon started, but the warmup failed: %v — the daemon is running cold; a build will retry warming it in the background.", err))
				} else {
					lgr.Err(err.Error())
				}
				os.Exit(1)
			}
			if started {
				lgr.Info(fmt.Sprintf("javac daemon started and warmed up — the first Java build now compiles warm. (%.1fs)", time.Since(stepStart).Seconds()))
			} else {
				lgr.Info(fmt.Sprintf("javac daemon already running and warm. (%.1fs)", time.Since(stepStart).Seconds()))
			}
		},
	}
	var javacDaemonStopCmd = &cobra.Command{
		Use:   "stop",
		Short: "Stop the warm javac compiler daemon.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newJavacDaemonClient(fs, nil, nil, false, "", 0, "")
			stepStart := daemonStepStart(lgr, "Stopping the javac daemon")
			stopErr := client.stop()
			daemonStepDone(lgr, stopErr)
			if stopErr != nil {
				lgr.Err(stopErr.Error())
				os.Exit(1)
			}
			lgr.Info(fmt.Sprintf("javac daemon stopped. (%.1fs)", time.Since(stepStart).Seconds()))
		},
	}
	var javacDaemonStatusCmd = &cobra.Command{
		Use:   "status",
		Short: "Show whether the warm javac compiler daemon is running.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			// Best-effort fingerprint inputs: when the compiler
			// jar or java cannot be resolved,
			// status still reports the daemon's liveness and
			// says the fingerprint is unknown instead of failing.
			client := newJavacDaemonClient(fs, nil, nil, false, "", 0, "")
			if lib, err := services.NewLibService(fs, lgr); err == nil {
				if jar, err := lib.DaemonToolsJar(); err == nil {
					bc := NewBuildCommand(fs, lgr, lib)
					if major, err := bc.getJavaMajorVersionE(); err == nil {
						client = newJavacDaemonClient(fs, nil, nil, false, bc.javaExe(), major, jar)
					}
				}
			}
			st, listening, fpKnown, fpMatches, err := client.status()
			if err != nil {
				lgr.Info("javac daemon: not running.")
				os.Exit(0)
			}
			started := time.Unix(st.StartedUnix, 0).Format("2006-01-02 15:04:05")
			if !listening {
				lgr.Info(fmt.Sprintf("javac daemon: recorded on port %d (pid %d, started %s) but not answering — it is stale; the next Java build restarts it.", st.Port, st.PID, started))
				os.Exit(0)
			}
			fpNote := "unknown (could not check the compiler jar)"
			if fpKnown {
				if fpMatches {
					fpNote = "matches the current compiler jar"
				} else {
					fpNote = "does NOT match the current compiler jar — the next Java build restarts the daemon"
				}
			}
			lgr.Info(fmt.Sprintf("javac daemon: listening on 127.0.0.1:%d (pid %d, started %s). Compiler fingerprint: %s.", st.Port, st.PID, started, fpNote))
		},
	}
	javacDaemonCmd.AddCommand(javacDaemonStartCmd, javacDaemonStopCmd, javacDaemonStatusCmd)

	// D8 daemon commands — the warm-JVM D8 dexer (see
	// d8_daemon.go). Same shape as javac-daemon: the daemon
	// starts itself on the first dex run, exits by itself after
	// 1800s idle, and never breaks a build when it is
	// unavailable. These three subcommands are the manual
	// controls: start it and warm it up (the app calls this at
	// launch, so the first build dexes warm), stop it now (the
	// app calls this when it exits), or check whether it is
	// alive.
	var d8DaemonCmd = &cobra.Command{
		Use:   "d8-daemon",
		Short: "Manage the warm D8 dexer daemon.",
		Long:  daemonLong("The D8 daemon keeps one JVM hot across builds so dex runs take ~100ms instead of ~1.3s cold.", "AIXFY_D8_DAEMON"),
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			_ = cmd.Help()
		},
	}
	var d8DaemonStartCmd = &cobra.Command{
		Use:   "start",
		Short: "Start the warm D8 dexer daemon and warm it up.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			// Detached post-build warmer children wait for the
			// spawning build to finish first (no-op otherwise).
			waitForBuildLockRelease()
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			jar, err := lib.DaemonToolsJar()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			d8Jar, err := lib.R8Jar()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			bc := NewBuildCommand(fs, lgr, lib)
			major, err := bc.getJavaMajorVersionE()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			androidJar, err := lib.AndroidJarPath()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newD8DaemonClient(fs, nil, nil, false, bc.javaExe(), major, jar, d8Jar)
			// A detached post-build warmer carries its spawn-time
			// stop-epoch snapshot; a stop issued after it was
			// queued cancels this start (no-op for explicit starts).
			client.startEpoch, client.startEpochSet = daemonWarmerEpoch()
			stepStart := daemonStepStart(lgr, "Starting the D8 daemon and warming it up")
			started, _, err := client.start([]string{androidJar}, "")
			daemonStepDone(lgr, err)
			if err != nil {
				if started {
					lgr.Err(fmt.Sprintf("D8 daemon started, but the warmup failed: %v — the daemon is running cold; a build will retry warming it in the background.", err))
				} else {
					lgr.Err(err.Error())
				}
				os.Exit(1)
			}
			if started {
				lgr.Info(fmt.Sprintf("D8 daemon started and warmed up — the first dex run now runs warm. (%.1fs)", time.Since(stepStart).Seconds()))
			} else {
				lgr.Info(fmt.Sprintf("D8 daemon already running and warm. (%.1fs)", time.Since(stepStart).Seconds()))
			}
		},
	}
	var d8DaemonStopCmd = &cobra.Command{
		Use:   "stop",
		Short: "Stop the warm D8 dexer daemon.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newD8DaemonClient(fs, nil, nil, false, "", 0, "", "")
			stepStart := daemonStepStart(lgr, "Stopping the D8 daemon")
			stopErr := client.stop()
			daemonStepDone(lgr, stopErr)
			if stopErr != nil {
				lgr.Err(stopErr.Error())
				os.Exit(1)
			}
			lgr.Info(fmt.Sprintf("D8 daemon stopped. (%.1fs)", time.Since(stepStart).Seconds()))
		},
	}
	var d8DaemonStatusCmd = &cobra.Command{
		Use:   "status",
		Short: "Show whether the warm D8 dexer daemon is running.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			// Best-effort fingerprint inputs: when the compiler
			// jars or java cannot be resolved, status still
			// reports the daemon's liveness and says the
			// fingerprint is unknown instead of failing.
			client := newD8DaemonClient(fs, nil, nil, false, "", 0, "", "")
			if lib, err := services.NewLibService(fs, lgr); err == nil {
				if jar, err := lib.DaemonToolsJar(); err == nil {
					if d8Jar, err := lib.R8Jar(); err == nil {
						bc := NewBuildCommand(fs, lgr, lib)
						if major, err := bc.getJavaMajorVersionE(); err == nil {
							client = newD8DaemonClient(fs, nil, nil, false, bc.javaExe(), major, jar, d8Jar)
						}
					}
				}
			}
			st, listening, fpKnown, fpMatches, err := client.status()
			if err != nil {
				lgr.Info("D8 daemon: not running.")
				os.Exit(0)
			}
			started := time.Unix(st.StartedUnix, 0).Format("2006-01-02 15:04:05")
			if !listening {
				lgr.Info(fmt.Sprintf("D8 daemon: recorded on port %d (pid %d, started %s) but not answering — it is stale; the next dex run restarts it.", st.Port, st.PID, started))
				os.Exit(0)
			}
			fpNote := "unknown (could not check the compiler jars)"
			if fpKnown {
				if fpMatches {
					fpNote = "matches the current compiler jars"
				} else {
					fpNote = "does NOT match the current compiler jars — the next dex run restarts the daemon"
				}
			}
			lgr.Info(fmt.Sprintf("D8 daemon: listening on 127.0.0.1:%d (pid %d, started %s). Compiler fingerprint: %s.", st.Port, st.PID, started, fpNote))
		},
	}
	d8DaemonCmd.AddCommand(d8DaemonStartCmd, d8DaemonStopCmd, d8DaemonStatusCmd)

	// R8 daemon commands — the warm-JVM R8 shrinker (see
	// r8_daemon.go). Same shape as d8-daemon: the daemon starts
	// itself on the first cache-miss shrink, exits by itself
	// after 1800s idle, and never breaks a build when it is
	// unavailable. These three subcommands are the manual
	// controls: start it and warm it up (the app calls this at
	// launch, so the first shrink runs warm), stop it now (the
	// app calls this when it exits), or check whether it is
	// alive.
	var r8DaemonCmd = &cobra.Command{
		Use:   "r8-daemon",
		Short: "Manage the warm R8 shrinker daemon.",
		Long:  daemonLong("The R8 daemon keeps one JVM hot across builds so a cache-miss shrink runs with R8's code already loaded and JIT-compiled instead of paying a cold JVM start.", "AIXFY_R8_DAEMON"),
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			_ = cmd.Help()
		},
	}
	var r8DaemonStartCmd = &cobra.Command{
		Use:   "start",
		Short: "Start the warm R8 shrinker daemon and warm it up.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			// Detached post-build warmer children wait for the
			// spawning build to finish first (no-op otherwise).
			waitForBuildLockRelease()
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			jar, err := lib.DaemonToolsJar()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			r8Jar, err := lib.R8Jar()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			androidJar, err := lib.AndroidJarPath()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			bc := NewBuildCommand(fs, lgr, lib)
			major, err := bc.getJavaMajorVersionE()
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newR8DaemonClient(fs, nil, nil, false, bc.javaExe(), major, jar, r8Jar)
			// A detached post-build warmer carries its spawn-time
			// stop-epoch snapshot; a stop issued after it was
			// queued cancels this start (no-op for explicit starts).
			client.startEpoch, client.startEpochSet = daemonWarmerEpoch()
			stepStart := daemonStepStart(lgr, "Starting the R8 daemon and warming it up")
			started, _, err := client.start([]string{androidJar}, "")
			daemonStepDone(lgr, err)
			if err != nil {
				if started {
					lgr.Err(fmt.Sprintf("R8 daemon started, but the warmup failed: %v — the daemon is running cold; a build will retry warming it in the background.", err))
				} else {
					lgr.Err(err.Error())
				}
				os.Exit(1)
			}
			if started {
				lgr.Info(fmt.Sprintf("R8 daemon started and warmed up — the first shrink now runs warm. (%.1fs)", time.Since(stepStart).Seconds()))
			} else {
				lgr.Info(fmt.Sprintf("R8 daemon already running and warm. (%.1fs)", time.Since(stepStart).Seconds()))
			}
		},
	}
	var r8DaemonStopCmd = &cobra.Command{
		Use:   "stop",
		Short: "Stop the warm R8 shrinker daemon.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			client := newR8DaemonClient(fs, nil, nil, false, "", 0, "", "")
			stepStart := daemonStepStart(lgr, "Stopping the R8 daemon")
			stopErr := client.stop()
			daemonStepDone(lgr, stopErr)
			if stopErr != nil {
				lgr.Err(stopErr.Error())
				os.Exit(1)
			}
			lgr.Info(fmt.Sprintf("R8 daemon stopped. (%.1fs)", time.Since(stepStart).Seconds()))
		},
	}
	var r8DaemonStatusCmd = &cobra.Command{
		Use:   "status",
		Short: "Show whether the warm R8 shrinker daemon is running.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			fs, err := services.NewFileService(getCwd(), lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			// Best-effort fingerprint inputs: when the compiler
			// jars or java cannot be resolved, status still
			// reports the daemon's liveness and says the
			// fingerprint is unknown instead of failing.
			client := newR8DaemonClient(fs, nil, nil, false, "", 0, "", "")
			if lib, err := services.NewLibService(fs, lgr); err == nil {
				if jar, err := lib.DaemonToolsJar(); err == nil {
					if r8Jar, err := lib.R8Jar(); err == nil {
						bc := NewBuildCommand(fs, lgr, lib)
						if major, err := bc.getJavaMajorVersionE(); err == nil {
							client = newR8DaemonClient(fs, nil, nil, false, bc.javaExe(), major, jar, r8Jar)
						}
					}
				}
			}
			st, listening, fpKnown, fpMatches, err := client.status()
			if err != nil {
				lgr.Info("R8 daemon: not running.")
				os.Exit(0)
			}
			started := time.Unix(st.StartedUnix, 0).Format("2006-01-02 15:04:05")
			if !listening {
				lgr.Info(fmt.Sprintf("R8 daemon: recorded on port %d (pid %d, started %s) but not answering — it is stale; the next shrink restarts it.", st.Port, st.PID, started))
				os.Exit(0)
			}
			fpNote := "unknown (could not check the compiler jars)"
			if fpKnown {
				if fpMatches {
					fpNote = "matches the current compiler jars"
				} else {
					fpNote = "does NOT match the current compiler jars — the next shrink restarts the daemon"
				}
			}
			lgr.Info(fmt.Sprintf("R8 daemon: listening on 127.0.0.1:%d (pid %d, started %s). Compiler fingerprint: %s.", st.Port, st.PID, started, fpNote))
		},
	}
	r8DaemonCmd.AddCommand(r8DaemonStartCmd, r8DaemonStopCmd, r8DaemonStatusCmd)

	// Create Command
	var packageOpt string
	var languageOpt string
	var authorOpt string
	var ideOpt string
	var caseSensitiveOpt bool
	var allOpt bool
	var createCmd = &cobra.Command{
		Use:   "create [name]",
		Short: "Scaffold a new extension project in the current working directory.",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {

			// --ide maps to the editor value CreateCommand.Run expects:
			// 0=intellij, 1=eclipse, 3=vscode, 4=all three — the same
			// mapping parseIdeEditor implements for `aixfy ide`.
			editor, err := parseIdeEditor(ideOpt)
			if err != nil {
				// Errors go to stderr with the cobra-style prefix
				// (P2-11): this used to print to stdout, so scripts
				// capturing stderr missed the reason.
				fmt.Fprintln(os.Stderr, "Error: "+err.Error()+".")
				os.Exit(1)
			}

			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			// Resolve the name, package, author and language:
			// flags win and never prompt; on a terminal the rest
			// are asked with the derived values as defaults; in
			// scripts the derivable values are derived and
			// anything still missing fails naming the flag.
			// This reverses the zero-questions change of 8421bf7
			// — the user ordered the questions back.
			inputs, err := resolveCreateInputs(args, packageOpt, authorOpt, languageOpt, os.Stdin, stdinIsTerminal(), caseSensitiveOpt)
			if err != nil {
				fmt.Fprintln(os.Stderr, err.Error())
				os.Exit(1)
			}

			scaffolder := NewCreateCommand(fs, lgr, lib)
			os.Exit(scaffolder.Run(inputs.name, inputs.packageName, inputs.author, inputs.language, editor, caseSensitiveOpt, allOpt))
		},
	}
	createCmd.Flags().StringVarP(&packageOpt, "package", "p", "", "Package prefix in reverse-domain notation (e.g. com.example).")
	createCmd.Flags().StringVarP(&authorOpt, "author", "a", "", "Your name, as the extension author.")
	createCmd.Flags().StringVarP(&languageOpt, "language", "l", "", "Starter template language: Java, Kotlin or Xtend (default Java).")
	createCmd.Flags().StringVar(&ideOpt, "ide", "all", "Which editor configs to generate: intellij, eclipse, vscode or all.")
	createCmd.Flags().BoolVar(&caseSensitiveOpt, "case-sensitive", false, "Keep the typed case in the project and package names instead of normalising them (mixed-case package segments are valid Java, just unconventional). The validity checks still apply.")
	createCmd.Flags().BoolVar(&allOpt, "all", false, "Write the full aixfy.yml key set with defaults instead of the starter set (aixfy's own key set — Fast's -all output is not public).")

	// Deps Command Router
	var depsCmd = &cobra.Command{
		Use:   "deps",
		Short: "Work with project dependencies.",
		// No Run used to mean cobra printed help and exited 0 for ANY
		// argument, so `aixfy deps bogus` looked like success (a
		// non-runnable command returns ErrHelp before arg validation).
		// RunE keeps bare `aixfy deps` as help (exit 0) but fails
		// loudly on an unknown subcommand (final CLI audit 2026-11-23).
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q — run `aixfy deps --help` for the command list", args[0], cmd.CommandPath())
			}
			return cmd.Help()
		},
	}

	var devDepsFlag bool
	var projectDepsFlag bool
	var forceDepsFlag bool
	var gradleSyncFlag bool
	var mavenSyncFlag bool
	var noUpgradeCheckFlag bool
	var syncSelfFlag bool
	var syncManifestFlag bool
	var syncDelRemoteFlag bool
	var syncDelLocalFlag bool
	var syncNoSourcesFlag bool
	var syncYmlFlag string
	var syncCmd = &cobra.Command{
		Use:   "sync",
		Short: "Sync dev and project dependencies.",
		// No positionals: sync works on the current project, with
		// flags only. NoArgs makes a stray argument a loud error
		// instead of silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, syncYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			deps := NewDepsCommand(fs, lgr, lib)
			code := deps.RunSyncWithOptions(devDepsFlag, projectDepsFlag, forceDepsFlag, gradleSyncFlag, mavenSyncFlag, SyncOptions{
				Self:      syncSelfFlag,
				Manifest:  syncManifestFlag,
				DelRemote: syncDelRemoteFlag,
				DelLocal:  syncDelLocalFlag,
				NoSources: syncNoSourcesFlag,
			})
			// After a successful sync, quietly say when a newer
			// AIXFY version is out — only when the user opted in
			// with AIXFY_UPGRADE_CHECK=1 (zero-download fresh
			// setup: by default sync touches no network for a
			// version notice; `aixfy upgrade` is the explicit
			// check). The check never fails the sync and never
			// downloads anything; --no-upgrade-check (or
			// AIXFY_NO_UPGRADE_CHECK=1) keeps it off. In -v mode the
			// outcome is logged, so up-to-date and check-failed
			// stop looking identical. In --format=json mode the
			// notice stays silent: it is a plain-text line on
			// stdout, and printing it there would corrupt the
			// one-JSON-object-per-line contract.
			if code == 0 && !jsonEnabled() {
				notifyUpgradeCheck(os.Stdout, verboseFlag, noUpgradeCheckFlag, lgr.Dbg, upgradeCheckCachePath(fs))
			}
			os.Exit(code)
		},
	}
	syncCmd.Flags().BoolVarP(&devDepsFlag, "dev-deps", "d", false, "Sync only the dev-dependencies.")
	syncCmd.Flags().BoolVarP(&projectDepsFlag, "project-deps", "p", false, "Sync only the project dependencies.")
	syncCmd.Flags().BoolVarP(&forceDepsFlag, "force", "f", false, "Re-sync every dependency, ignoring the cache.")
	syncCmd.Flags().BoolVar(&gradleSyncFlag, "gradle", false, "Resolve dependencies with Gradle.")
	syncCmd.Flags().BoolVar(&mavenSyncFlag, "maven", false, "Resolve dependencies with Maven.")
	syncCmd.Flags().BoolVar(&noUpgradeCheckFlag, "no-upgrade-check", false, "Skip the check for a newer AIXFY version after syncing. The check is off by default (opt in with AIXFY_UPGRADE_CHECK=1); this flag is accepted for compatibility and keeps it off.")
	syncCmd.Flags().BoolVar(&syncSelfFlag, "self", false, "Sync only the tool's own jars (android.jar, resolvers, compilers). Works outside any project, with no aixfy.yml; without it, sync outside a project fails naming the missing aixfy.yml.")
	syncCmd.Flags().BoolVar(&syncManifestFlag, "manifest", false, "Merge src/AndroidManifest.xml with the dependency manifests after syncing, writing .AIXFY/build/files/AndroidManifest.xml (the same file a build writes).")
	syncCmd.Flags().BoolVar(&syncDelRemoteFlag, "del-remote", false, "Remove this project's remote dependencies from the resolver cache, then stop (no sync runs). Run 'aixfy sync' again to download them.")
	syncCmd.Flags().BoolVar(&syncDelLocalFlag, "del-local", false, "Remove this project's locally parsed AARs (the extracted copies under .AIXFY/build/extracted-aars/) from the cache, then stop (no sync runs). The AAR files in deps/ are never touched.")
	syncCmd.Flags().BoolVar(&syncNoSourcesFlag, "no-sources", false, "Skip downloading -sources.jar artifacts while resolving. Sources already on disk stay attached in the editor files.")
	syncCmd.Flags().StringVar(&syncYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	// `aixfy sync build` — the combined command: exactly `aixfy sync`
	// followed by `aixfy build`, in one invocation. It carries the
	// build command's flags (same names and shorthands — this is a
	// separate command, so they do not collide with sync's own -d/-p/-f)
	// and the resolver flags, which apply to both steps. --force forces
	// both steps: a full re-sync and a rebuild ignoring the
	// incremental-build cache.
	var sbDebugFlag bool
	var sbPgFlag bool
	var sbR8Flag bool
	var sbOptimizeFlag bool
	var sbR8DexFlag bool
	var sbBlocksFlag bool
	var sbDocsFlag bool
	var sbDxFlag bool
	var sbGradleFlag bool
	var sbMavenFlag bool
	var sbMinSdkFlag int
	var sbKtFlag bool
	var sbKeepManifestFlag bool
	var sbVersionedAixFlag bool
	var sbForceFlag bool
	var sbAlphabeticalFlag bool
	var sbAgainstFlag string
	var sbNoUpgradeCheckFlag bool
	var sbNoDaemonFlag bool
	var sbYmlFlag string
	var sbSelfFlag bool
	var sbManifestFlag bool
	var sbDelRemoteFlag bool
	var sbDelLocalFlag bool
	var sbNoSourcesFlag bool
	var sbDevDepsFlag bool
	var sbProjectDepsFlag bool
	var syncBuildCmd = &cobra.Command{
		Use:   "build",
		Short: "Sync dependencies, then build the extension project in the current working directory.",
		// No positionals: sync build works on the current project,
		// with flags only. NoArgs makes a stray argument a loud
		// error instead of silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, sbYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			if sbDxFlag {
				sbR8DexFlag = true
			}
			// Same fold as the build command: --r8-dex and --dx are
			// deprecated aliases of --r8. Warn here, at the fold —
			// see the build command above for why.
			if sbR8DexFlag {
				lgr.Warn("--r8-dex / --dx is deprecated: use --r8 instead — there is no separate R8-dexer path, both behave exactly like --r8")
				sbR8Flag = true
				sbR8DexFlag = false
			}

			if err := minSdkFlagError(cmd.Flags().Changed("minSdk"), sbMinSdkFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			if msg := syncBuildSyncFlagsError(sbSelfFlag, sbDelRemoteFlag, sbDelLocalFlag); msg != "" {
				lgr.Err(msg)
				os.Exit(1)
			}

			deps := NewDepsCommand(fs, lgr, lib)
			builder := NewBuildCommand(fs, lgr, lib)
			builder.docs = sbDocsFlag
			builder.docsSet = cmd.Flags().Changed("docs")
			builder.versionedSet = cmd.Flags().Changed("versioned-aix")
			builder.forceRebuild = sbForceFlag
			builder.noDaemon = sbNoDaemonFlag
			builder.againstAix = sbAgainstFlag
			// The build step's own auto-sync honours the same
			// scope (P2-03): without this the build re-synced
			// everything the sync step had just scoped out.
			builder.syncOnlyDev = sbDevDepsFlag
			builder.syncOnlyProject = sbProjectDepsFlag
			// B3-L6: one lock across the sync+build sequence.
			// The sync step used to release the lock on return
			// and the build step took it again, so a concurrent
			// clean/outdated/ide could interleave between the
			// two steps of what presents as one atomic command.
			// Both steps are told the lock is already held
			// (LockHeld / lockHeld) so neither takes it again —
			// the lock file is not re-entrant. Only inside a
			// project: outside one the sync fails on the
			// missing aixfy.yml, and taking a lock there would
			// create a stray .AIXFY dir in the cwd (the same
			// rule RunSyncWithOptions applies).
			var sbUnlock func()
			if _, statErr := os.Stat(fs.ConfigFile()); statErr == nil {
				var sbLockErr error
				sbUnlock, sbLockErr = acquireBuildLock(fs)
				if sbLockErr != nil {
					lgr.Err(sbLockErr.Error())
					os.Exit(1)
				}
				builder.lockHeld = true
			}
			sbCode := runSyncThenBuild(
				func() int {
					code := deps.RunSyncWithOptions(sbDevDepsFlag, sbProjectDepsFlag, sbForceFlag, sbGradleFlag, sbMavenFlag, SyncOptions{
						Self:      sbSelfFlag,
						Manifest:  sbManifestFlag,
						DelRemote: sbDelRemoteFlag,
						DelLocal:  sbDelLocalFlag,
						NoSources: sbNoSourcesFlag,
						LockHeld:  true,
					})
					// Same upgrade notice as `aixfy sync`: only
					// after the sync itself succeeded, never
					// failing the sync or the build that follows.
					// Silent in --format=json mode, like the sync
					// one: a plain-text stdout line would corrupt
					// the one-JSON-object-per-line contract.
					if code == 0 && !jsonEnabled() {
						notifyUpgradeCheck(os.Stdout, verboseFlag, sbNoUpgradeCheckFlag, lgr.Dbg, upgradeCheckCachePath(fs))
					}
					return code
				},
				func() int {
					return builder.Run(sbDebugFlag, sbPgFlag, sbR8Flag, sbOptimizeFlag, sbR8DexFlag, sbBlocksFlag, sbKeepManifestFlag, sbGradleFlag, sbMavenFlag, sbMinSdkFlag, sbKtFlag, sbVersionedAixFlag, sbAlphabeticalFlag)
				},
			)
			if sbUnlock != nil {
				sbUnlock()
			}
			os.Exit(sbCode)
		},
	}
	syncBuildCmd.Flags().BoolVarP(&sbDebugFlag, "debug", "d", false, "Debug build: keeps intermediate files (sources.jar, desugar output) and compiles Java with -g debug info, instead of stripping them.")
	syncBuildCmd.Flags().BoolVarP(&sbPgFlag, "proguard", "r", false, "Release build: shrink and obfuscate with ProGuard for a smaller .aix. Cannot be combined with --r8.")
	syncBuildCmd.Flags().BoolVarP(&sbR8Flag, "r8", "s", false, "Release build: shrink and obfuscate with R8 for a smaller .aix. Cannot be combined with --proguard.")
	syncBuildCmd.Flags().BoolVarP(&sbOptimizeFlag, "optimize", "o", false, "Make the .aix as small as possible: hardest zip compression, and drop entries nothing reads at runtime (Kotlin metadata files when kotlin-reflect is absent, module-info).")
	syncBuildCmd.Flags().BoolVarP(&sbR8DexFlag, "r8-dex", "x", false, "Deprecated alias of --r8 (kept for compatibility). There is no separate R8-dexer path; --r8-dex behaves exactly like --r8 (passing it prints a deprecation warning).")
	syncBuildCmd.Flags().BoolVarP(&sbBlocksFlag, "blocks", "b", false, "Generate block images as PNGs into out/blocks/ (one per block, plus a combined image per platform and component).")
	syncBuildCmd.Flags().BoolVar(&sbDocsFlag, "docs", false, "Generate documentation (out/documentation.md) and block images for this build. Off by default so a plain build only builds the extension; set gen_docs: true in aixfy.yml to always generate them (--docs=false overrides that for one build).")
	syncBuildCmd.Flags().BoolVar(&sbDxFlag, "dx", false, "Deprecated alias of --r8 (kept for compatibility). There is no separate R8-dexer path; --dx behaves exactly like --r8 (passing it prints a deprecation warning).")
	syncBuildCmd.Flags().BoolVar(&sbGradleFlag, "gradle", false, "Resolve dependencies with Gradle, for both the sync and the build.")
	syncBuildCmd.Flags().BoolVar(&sbMavenFlag, "maven", false, "Resolve dependencies with Maven, for both the sync and the build.")
	syncBuildCmd.Flags().IntVar(&sbMinSdkFlag, "minSdk", 0, "Override the minimum Android API level (1-37).")
	syncBuildCmd.Flags().BoolVar(&sbKtFlag, "kt", false, "Treat the project as Kotlin: bundle the Kotlin standard library, keep its module and metadata while merging dependencies, and shrink with R8.")
	syncBuildCmd.Flags().BoolVarP(&sbKeepManifestFlag, "keep-manifest", "m", false, "Deprecated compatibility-only flag: manifest classes are always kept, so this flag no longer changes anything (passing it prints a deprecation warning).")
	syncBuildCmd.Flags().BoolVar(&sbVersionedAixFlag, "versioned-aix", false, "Name the output <package>-v<version>.aix instead of <package>.aix (also settable with 'versioned_aix: true' in aixfy.yml; --versioned-aix=false overrides that for one build).")
	syncBuildCmd.Flags().BoolVarP(&sbForceFlag, "force", "f", false, "Re-sync every dependency and rebuild from scratch, ignoring both caches.")
	syncBuildCmd.Flags().BoolVarP(&sbAlphabeticalFlag, "alphabetical", "a", false, "Order blocks alphabetically (A–Z) within each kind — methods, events and properties — instead of source-code order. Applies to the docs, the block images and the Designer flyout.")
	// --against is a build flag like the rest (C-R2): `sync build`
	// used to be the one build invocation that could not pick the
	// version-bump guard's comparison target, although the README
	// said it takes the build command's flags.
	syncBuildCmd.Flags().StringVar(&sbAgainstFlag, "against", "", "Compare the new build's blocks against this previous .aix for the version-bump guard (default: the last built .aix). Warns loudly when blocks changed without a @DesignerComponent version bump. A missing or unreadable file fails the build.")
	syncBuildCmd.Flags().BoolVar(&sbNoDaemonFlag, "no-daemon", false, "Disable every warm daemon for the build step and run each tool in a fresh JVM (also settable with AIXFY_NO_DAEMON=1).")
	syncBuildCmd.Flags().BoolVar(&sbNoUpgradeCheckFlag, "no-upgrade-check", false, "Skip the check for a newer AIXFY version after syncing. The check is off by default (opt in with AIXFY_UPGRADE_CHECK=1); this flag is accepted for compatibility and keeps it off.")
	syncBuildCmd.Flags().StringVar(&sbYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml, for both the sync and the build (e.g. --yml alt.yml). Relative to the project directory, or absolute.")
	// No backticks in these usage strings: pflag renders a backquoted
	// span as the flag's value name in --help, so `aixfy sync --self`
	// used to show up as "--self aixfy sync --self" (final CLI audit
	// 2026-11-23). Plain text keeps the flag column clean.
	syncBuildCmd.Flags().BoolVar(&sbSelfFlag, "self", false, "Not supported on sync build (the build that follows would auto-sync the project dependencies anyway) — run plain aixfy sync --self instead.")
	syncBuildCmd.Flags().BoolVar(&sbManifestFlag, "manifest", false, "Merge src/AndroidManifest.xml with the dependency manifests after syncing, writing .AIXFY/build/files/AndroidManifest.xml (the same file a build writes).")
	syncBuildCmd.Flags().BoolVar(&sbDelRemoteFlag, "del-remote", false, "Not supported on sync build (the build that follows would re-download what was just deleted) — run plain aixfy sync --del-remote instead.")
	syncBuildCmd.Flags().BoolVar(&sbDelLocalFlag, "del-local", false, "Not supported on sync build (the build that follows would re-extract what was just deleted) — run plain aixfy sync --del-local instead.")
	syncBuildCmd.Flags().BoolVar(&sbNoSourcesFlag, "no-sources", false, "Skip downloading -sources.jar artifacts while resolving. Sources already on disk stay attached in the editor files.")
	// --dev-deps takes no shorthand here: -d is the build's --debug
	// on this command. --project-deps keeps -p, as on `aixfy sync`.
	// Both scope the build step's own auto-sync too: the build
	// fails loudly instead of re-syncing the skipped side (P2-03).
	syncBuildCmd.Flags().BoolVar(&sbDevDepsFlag, "dev-deps", false, "Sync only the dev-dependencies in the sync step (and in the build step's own auto-sync). The build fails loudly if the project dependencies still need syncing — drop the flag or run a plain aixfy sync first.")
	syncBuildCmd.Flags().BoolVarP(&sbProjectDepsFlag, "project-deps", "p", false, "Sync only the project dependencies in the sync step (and in the build step's own auto-sync). The build fails loudly if the dev dependencies still need syncing — drop the flag or run a plain aixfy sync first.")
	syncCmd.AddCommand(syncBuildCmd)

	var treeYmlFlag string
	var treeCmd = &cobra.Command{
		Use:   "tree",
		Short: "Print the dependency graph of this project.",
		// No positionals: tree works on the current project. NoArgs
		// makes a stray argument a loud error instead of silently
		// ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, treeYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			deps := NewDepsCommand(fs, lgr, lib)
			os.Exit(deps.RunTree())
		},
	}

	treeCmd.Flags().StringVar(&treeYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	depsCmd.AddCommand(treeCmd)

	var updateOutdatedFlag bool
	var outdatedYmlFlag string
	var outdatedCmd = &cobra.Command{
		Use:   "outdated",
		Short: "List dependencies with newer versions available, and updates them with --update.",
		// No positionals: outdated works on the current project,
		// with flags only. NoArgs makes a stray argument a loud
		// error instead of silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, outdatedYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			deps := NewDepsCommand(fs, lgr, lib)
			os.Exit(deps.RunOutdated(updateOutdatedFlag))
		},
	}
	outdatedCmd.Flags().BoolVarP(&updateOutdatedFlag, "update", "u", false, "Rewrite aixfy.yml with the latest versions and sync.")
	outdatedCmd.Flags().StringVar(&outdatedYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). With --update, that file is the one rewritten. Relative to the project directory, or absolute.")
	depsCmd.AddCommand(outdatedCmd)

	var dryRunCleanFlag bool
	var cleanYmlFlag string
	var depsCleanCmd = &cobra.Command{
		Use:   "clean",
		Short: "Prunes unreferenced files from the shared dependency store.",
		Long: `Prunes the shared dependency store (the Maven-layout cache under the install root) of files no box references anymore: losing versions a resolution downloaded, versions a bump superseded, orphaned sources jars and POMs.

Kept: every file this project's box and the two shared dev boxes still reference, the newest version directory of each group:artifact (a safety net for other projects on this machine, whose boxes this run cannot see), and maven-metadata files. A removed file re-downloads on the next sync, so a project pinned to a removed version needs the network for that sync.`,
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, cleanYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			deps := NewDepsCommand(fs, lgr, lib)
			os.Exit(deps.RunDepsClean(dryRunCleanFlag))
		},
	}
	depsCleanCmd.Flags().BoolVar(&dryRunCleanFlag, "dry-run", false, "Show what would be removed without deleting anything.")
	depsCleanCmd.Flags().StringVar(&cleanYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")
	depsCmd.AddCommand(depsCleanCmd)

	// Upgrade Command
	var forceUpgradeFlag bool
	var accessTokenOpt string
	var upgradeToFlag string
	var upgradeCmd = &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade AIXFY to the latest available version, or to a specific version with --to.",
		Long: `Upgrades AIXFY to the latest available version.

Use --to to install a specific version instead, e.g. "aixfy upgrade --to 1.0.1"
(or "--to v1.0.1" — the leading "v" is optional). If that version does not
exist, the upgrade fails without changing anything. Installing the version
you already have is refused unless --force is given, and the refusal exits
non-zero so scripts do not mistake it for an install. A bare "upgrade" that
finds you already on the latest version is a successful no-op (exit 0).

In the Aixfy Android app this downloads the new app APK from the same
release, verifies its checksum, and opens the Android installer.`,
		// No positionals: upgrade takes flags only. NoArgs makes a
		// stray argument a loud error instead of silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			upgrader := NewUpgradeCommand(fs, lgr)
			os.Exit(upgrader.Run(forceUpgradeFlag, accessTokenOpt, upgradeToFlag))
		},
	}
	upgradeCmd.Flags().BoolVarP(&forceUpgradeFlag, "force", "f", false, "Upgrade even when already on the latest version.")
	upgradeCmd.Flags().StringVarP(&accessTokenOpt, "access-token", "t", "", "Your GitHub access token. When empty, GH_TOKEN (then GITHUB_TOKEN) is used when set.")
	// No pflag shorthand (shorthands are a single character), but
	// "-to" still works: normalizeArgs in this package rewrites a
	// single-dash arg naming a known long flag to its "--" form,
	// and "to" is in knownLongFlags.
	upgradeCmd.Flags().StringVar(&upgradeToFlag, "to", "", "Upgrade to a specific version instead of the latest (e.g. --to 1.0.1 or --to v1.0.1).")

	// Migrate Command
	var minSdkOverride int
	var inPlaceFlag bool

	var migrateCmd = &cobra.Command{
		Use:   "migrate [build-xml-path/rush-yml-path] [extension-aix-path]",
		Short: "Migrate a legacy extension project to the AIXFY layout.",
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			migrator := NewMigrateCommand(fs, lgr, lib)

			// Explicit arguments always win over the current
			// directory (pickMigrateTarget); a fast.yml/rush.yml
			// sitting in cwd must not swallow an explicit target.
			// The --in-place flag applies to every form, including
			// a bare fast.yml/rush.yml path (it used to be
			// hardcoded to out-of-place there).
			switch target := pickMigrateTarget(cwd, args); target.kind {
			case "fast":
				os.Exit(migrator.RunFast(target.path, inPlaceFlag, minSdkOverride))
			case "rush":
				os.Exit(migrator.RunRush(target.path, inPlaceFlag, minSdkOverride))
			case "template":
				os.Exit(migrator.RunTemplate(target.path, target.aix, inPlaceFlag, minSdkOverride))
			case "ai2":
				os.Exit(migrator.RunAI2(target.path, target.aix, inPlaceFlag, minSdkOverride))
			default:
				// No target matched: help alone is not an answer —
				// a mistyped target used to print help and exit 0,
				// so doing nothing looked like success (P2-03).
				fmt.Fprintln(os.Stderr, "Error: "+migrateNoTargetError(args))
				os.Exit(1)
			}
		},
	}
	migrateCmd.PersistentFlags().BoolVarP(&inPlaceFlag, "in-place", "i", true, "Migrate in place, backing up old folders (pass --in-place=false to migrate into a new folder).")
	migrateCmd.PersistentFlags().IntVarP(&minSdkOverride, "min-sdk", "m", 0, "Override the minimum Android API level.")

	var migrateRushCmd = &cobra.Command{
		Use:   "rush [project-dir]",
		Short: "Migrates a Rush project to AIXFY.",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			projectDir := cwd
			if len(args) > 0 {
				projectDir = args[0]
			}

			migrator := NewMigrateCommand(fs, lgr, lib)
			os.Exit(migrator.RunRush(projectDir, inPlaceFlag, minSdkOverride))
		},
	}

	var migrateTemplateCmd = &cobra.Command{
		Use:   "template <build-xml-path> <extension-aix-path>",
		Short: "Migrates a legacy template project to AIXFY.",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			migrator := NewMigrateCommand(fs, lgr, lib)
			os.Exit(migrator.RunTemplate(args[0], args[1], inPlaceFlag, minSdkOverride))
		},
	}

	var migrateAI2Cmd = &cobra.Command{
		Use:   "ai2 <build-xml-path> <extension-aix-path>",
		Short: "Migrates an App Inventor 2 source project to AIXFY.",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			migrator := NewMigrateCommand(fs, lgr, lib)
			os.Exit(migrator.RunAI2(args[0], args[1], inPlaceFlag, minSdkOverride))
		},
	}

	var migrateFastCmd = &cobra.Command{
		Use:   "fast [project-dir]",
		Short: "Migrates a FAST-CLI project to AIXFY.",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			projectDir := cwd
			if len(args) > 0 {
				projectDir = args[0]
			}

			migrator := NewMigrateCommand(fs, lgr, lib)
			os.Exit(migrator.RunFast(projectDir, inPlaceFlag, minSdkOverride))
		},
	}

	migrateCmd.AddCommand(migrateRushCmd, migrateTemplateCmd, migrateAI2Cmd, migrateFastCmd)

	// Jetify Command
	var jetifyGradleFlag bool
	var jetifyMavenFlag bool
	var jetifyYmlFlag string
	var jetifyCmd = &cobra.Command{
		Use:   "jetify",
		Short: "Migrate support libraries in dependencies to AndroidX.",
		// No positionals: jetify works on the current project, with
		// flags only. NoArgs makes a stray argument a loud error
		// instead of silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, jetifyYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			jetifier := NewJetifyCommand(fs, lgr, lib)
			os.Exit(jetifier.Run(jetifyGradleFlag, jetifyMavenFlag))
		},
	}
	jetifyCmd.Flags().BoolVar(&jetifyGradleFlag, "gradle", false, "Use Gradle to resolve project dependencies for jetification.")
	jetifyCmd.Flags().BoolVar(&jetifyMavenFlag, "maven", false, "Use Maven to resolve project dependencies for jetification.")
	jetifyCmd.Flags().StringVar(&jetifyYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	// Classes Command — lists the classes inside a jar, an AAR or
	// a built .aix, so a developer writing a manifest (or an
	// @UsesActivities / @UsesServices / ... annotation) can look
	// up the exact fully-qualified name a jar carries instead of
	// guessing it. Needs no project and no sync: the file is read
	// as-is. See classes.go.
	var classesCmd = &cobra.Command{
		Use:   "classes <file> [filter]",
		Short: "List the classes inside a jar, AAR or built .aix — the exact names a manifest may declare.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return fmt.Errorf("want `aixfy classes <file> [filter]` — file is a .jar, .aar or .aix; filter is a case-insensitive substring")
			}
			return nil
		},
		Run: func(cmd *cobra.Command, args []string) {
			filter := ""
			if len(args) == 2 {
				filter = args[1]
			}
			os.Exit(runClassesCommand(args[0], filter))
		},
	}

	// Check Command — validates a built .aix the way the MIT
	// Designer and build server would read it, before upload.
	// See check.go.
	var checkCmd = &cobra.Command{
		Use:   "check [file.aix]",
		Short: "Validate a built .aix the way the Designer would — descriptor, build info, classes, size — before you upload it.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return fmt.Errorf("want `aixfy check [file.aix]` — at most one .aix path; with no argument the .aix in out/ is checked")
			}
			return nil
		},
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			os.Exit(runCheckCommand(args, lgr))
		},
	}

	// Apk Command — builds a signed test APK for the extension
	// in out/, so it can be installed on a phone without the
	// Designer. See apk.go.
	var apkBuildFlag bool
	var apkOutputFlag string
	var apkYmlFlag string
	var apkCmd = &cobra.Command{
		Use:   "apk [file.aix]",
		Short: "Build a signed test APK for the extension, so you can install it on a phone without opening the Designer.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return fmt.Errorf("want `aixfy apk [file.aix]` — at most one .aix path; with no argument the .aix in out/ is packaged")
			}
			return nil
		},
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, apkYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			os.Exit(runApkCommand(fs, lgr, lib, args, apkOptions{buildFirst: apkBuildFlag, output: apkOutputFlag}))
		},
	}

	apkCmd.Flags().BoolVar(&apkBuildFlag, "build", false, "Build the extension first, even when a .aix is already in out/.")
	apkCmd.Flags().StringVarP(&apkOutputFlag, "output", "o", "", "Write the APK to this path instead of out/<project>-test.apk.")
	apkCmd.Flags().StringVar(&apkYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml for the extension build (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	// Size Command — breaks a built .aix down by group and
	// biggest class, so the author can see where the bytes went
	// against the 4 MB Designer limit. Read-only. See size.go.
	// --verbose is the global -v flag: with it, every entry is
	// listed, largest first.
	var sizeCmd = &cobra.Command{
		Use:   "size [file.aix]",
		Short: "Show where a built .aix spends its bytes — groups and biggest classes against the 4 MB Designer limit.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return fmt.Errorf("want `aixfy size [file.aix]` — at most one .aix path; with no argument the .aix in out/ is sized")
			}
			return nil
		},
		Run: func(cmd *cobra.Command, args []string) {
			os.Exit(runSizeCommand(args))
		},
	}

	// Retrace Command — maps an obfuscated stack trace back to the
	// original class and method names, using the mapping file a
	// shrunk build saved next to the .aix. R8's own Retrace does
	// the mapping; see retrace.go.
	var retraceMappingFlag string
	var retraceCmd = &cobra.Command{
		Use:   "retrace [trace-file] [--mapping file.mapping.txt]",
		Short: "Map an obfuscated stack trace back to the original class and method names, using the mapping a shrunk build saved next to the .aix.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return fmt.Errorf("want `aixfy retrace [trace-file]` — at most one stack-trace file; with no argument the trace is read from stdin (piped, not a terminal)")
			}
			return nil
		},
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			os.Exit(runRetraceCommand(fs, lib, args, retraceMappingFlag, os.Stdin, stdinIsTerminal()))
		},
	}

	retraceCmd.Flags().StringVar(&retraceMappingFlag, "mapping", "", "Use this mapping file instead of the one in out/ (a shrunk build saves out/<name>.mapping.txt next to the .aix).")

	// Diff Command — compares two built .aix files and prints a
	// readable summary: components, blocks, classes, sizes.
	// Read-only. See diff.go.
	var diffCmd = &cobra.Command{
		Use:   "diff <old.aix> <new.aix>",
		Short: "Compare two built .aix files — components, blocks, classes, sizes — and prints a readable summary.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 2 {
				return fmt.Errorf("want `aixfy diff <old.aix> <new.aix>` — exactly two .aix paths")
			}
			return nil
		},
		Run: func(cmd *cobra.Command, args []string) {
			os.Exit(runDiffCommand(args))
		},
	}

	// Doctor Command — checks the machine and the install for everything a
	// build needs, and says exactly what is broken and how to fix it.
	var doctorYmlFlag string
	var doctorCmd = &cobra.Command{
		Use:   "doctor",
		Short: "Check your setup (JDK, jars, config, network) and reports problems with fixes.",
		// No positionals: doctor checks this machine and install.
		// NoArgs makes a stray argument a loud error instead of
		// silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, doctorYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			doctor := NewDoctorCommand(fs, lgr, lib)
			os.Exit(doctor.Run())
		},
	}

	doctorCmd.Flags().StringVar(&doctorYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	var copyComponentFlag, copyTypeFlag string
	var copyPrintFlag bool
	var copyCmd = &cobra.Command{
		Use:   "copy",
		Short: "Copy a component's blocks to the clipboard as Blockly XML, ready to paste into the Blocks editor.",
		// No positionals: the component comes from --component, never
		// from an argument. Without this, `copy -c X` silently
		// mis-parses (-c is the root's persistent --color flag, so X
		// lands as an ignored positional) and falls through to the
		// interactive picker. NoArgs makes it a loud error instead.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			copy := NewCopyCommand(fs, lgr)
			os.Exit(copy.Run(copyComponentFlag, copyTypeFlag, copyPrintFlag))
		},
	}
	// NOTE: no "-c" shorthand here: the root command already owns "-c" for
	// its persistent --color flag, and pflag panics when a subcommand
	// redefines a shorthand its parent already uses (cobra merges the
	// parent's persistent flags into every subcommand). --component
	// stays available as a long flag.
	copyCmd.Flags().StringVar(&copyComponentFlag, "component", "", "Component to copy blocks for (asks when omitted).")
	copyCmd.Flags().StringVarP(&copyTypeFlag, "type", "t", "", "Block type: event, method, getter, setter or all (asks when omitted).")
	copyCmd.Flags().BoolVarP(&copyPrintFlag, "print", "p", false, "Print the blocks XML instead of copying it to the clipboard.")

	// Add Command
	var addYmlFlag string
	var addCmd = &cobra.Command{
		Use:   "add <ComponentName>",
		Short: "Add a new component to this project, in the same package and language as the existing one.",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			if err := applyYmlFlag(fs, addYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			add := NewAddCommand(fs, lgr)
			os.Exit(add.Run(args[0]))
		},
	}

	addCmd.Flags().StringVar(&addYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	// Test Command
	var testFilterFlag string
	var testInitFlag, testNoBuildFlag, testListFlag, testRobolectricFlag bool
	var testYmlFlag string
	var testCmd = &cobra.Command{
		Use:   "test [filter]",
		Short: "Run the project's JUnit tests (test/*Test.java or *Test.kt; components may be Java, Kotlin or Xtend) on a plain JVM — no phone needed.",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, testYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			filter, err := resolveTestFilter(testFilterFlag, args)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			test := NewTestCommand(fs, lgr, lib)
			os.Exit(test.Run(filter, testInitFlag, testNoBuildFlag, testListFlag, testRobolectricFlag))
		},
	}
	testCmd.Flags().StringVarP(&testFilterFlag, "filter", "f", "", "Only run tests whose class name contains this text. Cannot be combined with a positional filter argument.")
	testCmd.Flags().BoolVar(&testInitFlag, "init", false, "Scaffold a first test for every component and exit (components that already have a test are skipped).")
	testCmd.Flags().BoolVar(&testNoBuildFlag, "no-build", false, "Skip compiling the extension; use the classes from the last build.")
	testCmd.Flags().BoolVar(&testListFlag, "list", false, "List the discovered tests and exit.")
	testCmd.Flags().BoolVar(&testRobolectricFlag, "robolectric", false, "Put Robolectric on the test classpath so android.* shadows run on the JVM.")
	var testCoverageFlag bool
	testCmd.Flags().BoolVar(&testCoverageFlag, "coverage", false, "Collect JaCoCo coverage into .AIXFY/jacoco.exec.")
	testCmd.PreRun = func(cmd *cobra.Command, args []string) {
		if testCoverageFlag {
			os.Setenv("AIXFY_TEST_COVERAGE", "1")
		}
	}
	testCmd.Flags().StringVar(&testYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	// CI Command — generates the GitHub Actions workflow for the
	// current project (gap 21). Explicit and opt-in: generation is
	// NOT default-on at `create`.
	var ciForceFlag, ciDryRunFlag bool
	var ciYmlFlag string
	var ciCmd = &cobra.Command{
		Use:   "ci",
		Short: "Generate a GitHub Actions workflow (.github/workflows/build.yml) that builds this extension in CI.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, ciYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			ci := NewCICommand(fs, lgr)
			os.Exit(ci.RunCI(ciForceFlag, ciDryRunFlag))
		},
	}
	ciCmd.Flags().BoolVar(&ciForceFlag, "force", false, "Overwrite an existing .github/workflows/build.yml.")
	ciCmd.Flags().BoolVar(&ciDryRunFlag, "dry-run", false, "Print the workflow to stdout instead of writing it.")
	ciCmd.Flags().StringVar(&ciYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")

	// IDE Command — regenerates the editor files for the current project.
	var ideCmd = newIdeCmd()

	// Version Command — prints the version, same string as --version/-V.
	var versionCmd = &cobra.Command{
		Use:   "version",
		Short: "Print the version and exit.",
		// No positionals: version prints and exits. NoArgs makes a
		// stray argument a loud error instead of silently ignoring it.
		Args: noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			printVersion()
		},
	}

	// Command groups order the root help: cobra renders each group
	// in AddGroup order, and the commands inside a group in
	// AddCommand order — but only because command sorting is off
	// (cobra sorts alphabetically by default, which would put add
	// before create and scramble the logical order inside every
	// group). The list a user sees starts with create, then the
	// rest in the order they are used: build and verify, project
	// tooling, system. Every command keeps its name, flags and
	// behaviour; only the listing order changes.
	cobra.EnableCommandSorting = false
	rootCmd.AddGroup(
		&cobra.Group{ID: "project", Title: "Project:"},
		&cobra.Group{ID: "build", Title: "Build & verify:"},
		&cobra.Group{ID: "tooling", Title: "Project tooling:"},
		&cobra.Group{ID: "system", Title: "System:"},
	)
	createCmd.GroupID = "project"
	addCmd.GroupID = "project"
	buildCmd.GroupID = "build"
	checkCmd.GroupID = "build"
	apkCmd.GroupID = "build"
	testCmd.GroupID = "build"
	sizeCmd.GroupID = "build"
	retraceCmd.GroupID = "build"
	diffCmd.GroupID = "build"
	classesCmd.GroupID = "build"
	cleanCmd.GroupID = "build"
	syncCmd.GroupID = "tooling"
	depsCmd.GroupID = "tooling"
	ideCmd.GroupID = "tooling"
	ciCmd.GroupID = "tooling"
	doctorCmd.GroupID = "tooling"
	jetifyCmd.GroupID = "tooling"
	kotlinDaemonCmd.GroupID = "tooling"
	xtendDaemonCmd.GroupID = "tooling"
	javacDaemonCmd.GroupID = "tooling"
	d8DaemonCmd.GroupID = "tooling"
	r8DaemonCmd.GroupID = "tooling"
	migrateCmd.GroupID = "tooling"
	copyCmd.GroupID = "tooling"
	upgradeCmd.GroupID = "system"
	uninstallCmd.GroupID = "system"
	versionCmd.GroupID = "system"
	daemonCmd := newDaemonConfigCmd()
	daemonCmd.GroupID = "tooling"
	rootCmd.AddCommand(createCmd, addCmd, buildCmd, checkCmd, apkCmd, newPackageApkCmd(), testCmd, sizeCmd, retraceCmd, diffCmd, classesCmd, cleanCmd, syncCmd, depsCmd, ideCmd, ciCmd, doctorCmd, jetifyCmd, migrateCmd, copyCmd, upgradeCmd, uninstallCmd, versionCmd, daemonCmd, kotlinDaemonCmd, xtendDaemonCmd, javacDaemonCmd, d8DaemonCmd, r8DaemonCmd, newGitCmd())
	registerProposalCommands(rootCmd)
}

// migrateTarget is one migration the `aixfy migrate` dispatcher can
// pick: which migrator runs, and on which path. kind is "fast",
// "rush", "template", "ai2", or "" (nothing matched — the caller
// prints help). path is the project dir (fast/rush) or the build.xml
// path (template/ai2); aix is the .aix path (template/ai2 only).
type migrateTarget struct {
	kind string
	path string
	aix  string
}

// resolveTestFilter picks the test filter: --filter or a
// positional argument, never both — a positional used to
// silently overwrite --filter (P2-07), so `test Foo --filter
// Bar` ran Foo without a word about Bar.
func resolveTestFilter(flag string, args []string) (string, error) {
	if len(args) == 1 && flag != "" {
		return "", fmt.Errorf("--filter %q cannot be combined with a positional filter argument %q: pass one filter only", flag, args[0])
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return flag, nil
}

// syncBuildSyncFlagsError rejects sync-step flags whose meaning
// breaks on `aixfy sync build` (P2-04): --del-remote/--del-local
// delete the cache and "then stop", but the build that follows
// re-syncs and re-downloads what was just deleted; --self syncs
// only the tool's own jars, but the build's own auto-sync then
// syncs the project deps it was meant to skip. Those belong on
// plain `aixfy sync`. Empty means the flags are fine.
func syncBuildSyncFlagsError(self, delRemote, delLocal bool) string {
	switch {
	case delRemote:
		return "--del-remote is not supported on `aixfy sync build`: it deletes the remote cache and then stops, but the build that follows re-syncs and re-downloads what was just deleted — run plain `aixfy sync --del-remote` instead"
	case delLocal:
		return "--del-local is not supported on `aixfy sync build`: it deletes the extracted local AARs and then stops, but the build that follows re-syncs and re-extracts what was just deleted — run plain `aixfy sync --del-local` instead"
	case self:
		return "--self is not supported on `aixfy sync build`: it syncs only the tool's own jars, but the build that follows auto-syncs the project dependencies it was meant to skip — run plain `aixfy sync --self` instead"
	default:
		return ""
	}
}

// migrateNoTargetError explains a `migrate` run that matched no
// migration target: no arguments (and nothing auto-detected in
// the current directory) or an argument that is none of the
// accepted forms. Kept as a helper so the wording is testable
// without going through the Run closure (which exits).
func migrateNoTargetError(args []string) string {
	const forms = "pass a fast.yml/rush.yml path, a build.xml + .aix pair, or a migrate subcommand (rush, fast, template, ai2)"
	if len(args) == 0 {
		return "migrate: no migration target found — " + forms
	}
	return fmt.Sprintf("migrate: %q is not a migration target — %s", strings.Join(args, " "), forms)
}

// pickMigrateTarget decides which migration `aixfy migrate` runs.
// Explicit arguments always win over the current directory: a cwd
// that happens to hold a fast.yml/rush.yml used to swallow an
// explicit target entirely, so the argument forms are checked first
// and the cwd auto-detection only runs when no argument was given
// at all — an unmatched explicit argument (a typo, a lone build.xml)
// used to fall through to the auto-detection and migrate the cwd
// project instead of failing (P1-03).
func pickMigrateTarget(cwd string, args []string) migrateTarget {
	// 1. An explicit target: a directory holding fast.yml/rush.yml.
	if len(args) >= 1 {
		if info, err := os.Stat(args[0]); err == nil && info.IsDir() {
			if _, err := os.Stat(filepath.Join(args[0], "fast.yml")); err == nil {
				return migrateTarget{kind: "fast", path: args[0]}
			}
			if _, err := os.Stat(filepath.Join(args[0], "rush.yml")); err == nil {
				return migrateTarget{kind: "rush", path: args[0]}
			}
		}
	}

	// 2. An explicit target: a fast.yml/rush.yml file path.
	// Basename match, not a suffix (A-P2-12): HasSuffix let
	// "myrush.yml" pass as a rush config.
	if len(args) >= 1 {
		base := filepath.Base(strings.ToLower(args[0]))
		if base == "rush.yml" {
			return migrateTarget{kind: "rush", path: args[0]}
		}
		if base == "fast.yml" {
			return migrateTarget{kind: "fast", path: args[0]}
		}
	}

	// 3. An explicit template/AI2 pair: build.xml + .aix. The
	// second argument must name an .aix file (A-P2-12): any second
	// argument used to be accepted as the .aix path.
	if len(args) >= 2 && strings.HasSuffix(strings.ToLower(args[0]), "build.xml") && strings.HasSuffix(strings.ToLower(args[1]), ".aix") {
		absBuildXml, err := filepath.Abs(args[0])
		if err != nil {
			absBuildXml = args[0]
		}
		parent := filepath.Dir(absBuildXml)

		_, errLib := os.Stat(filepath.Join(parent, "lib", "appinventor"))
		_, errComp := os.Stat(filepath.Join(parent, "components", "build.xml"))
		_, errMeta := os.Stat(filepath.Join(parent, "src", "META-INF", "services"))

		// Template legacy has runtime, but not components/build.xml or src/META-INF/services
		if errLib == nil && os.IsNotExist(errComp) && os.IsNotExist(errMeta) {
			return migrateTarget{kind: "template", path: args[0], aix: args[1]}
		}
		return migrateTarget{kind: "ai2", path: args[0], aix: args[1]}
	}

	// 4. No arguments at all: auto-detect fast.yml/rush.yml in cwd.
	// Any argument that reached here matched no migration form, so
	// it must fail loudly in the caller (migrateNoTargetError)
	// instead of migrating whatever happens to sit in cwd.
	if len(args) == 0 {
		if _, err := os.Stat(filepath.Join(cwd, "fast.yml")); err == nil {
			return migrateTarget{kind: "fast", path: cwd}
		}
		if _, err := os.Stat(filepath.Join(cwd, "rush.yml")); err == nil {
			return migrateTarget{kind: "rush", path: cwd}
		}
	}
	return migrateTarget{}
}

// The interactive menu box: every line the same visible width.
// The old box padded with %-65s over strings that already
// carried ANSI colour codes (counted as width) and emoji, so
// the right border wandered line by line. menuBoxLine pads by
// visible width — ANSI stripped, wide runes counted double —
// to menuBoxInner, and the borders are built to match.
const menuBoxInner = 51

func menuBoxBorder(left, right string) string {
	return "  " + left + strings.Repeat("─", menuBoxInner) + right
}

func menuBoxLine(content string) string {
	// Plain over-wide content truncates; coloured content is
	// the caller's to size (formatRow truncates its value),
	// since cutting mid-escape would corrupt the colour.
	if visibleWidth(content) > menuBoxInner-2 && !strings.Contains(content, "\x1b") {
		content = truncateVisible(content, menuBoxInner-2)
	}
	return "  │ " + padVisible(content, menuBoxInner-2) + " │"
}

func padVisible(s string, width int) string {
	if w := visibleWidth(s); w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

// visibleWidth is the terminal cell width of s: ANSI colour
// escapes count nothing, emoji and other wide runes count two
// cells, everything else one.
func visibleWidth(s string) int {
	w := 0
	inEsc := false
	for _, r := range s {
		if inEsc {
			if r == 'm' {
				inEsc = false
			}
			continue
		}
		if r == '\x1b' {
			inEsc = true
			continue
		}
		if r >= 0x1100 && (r <= 0x115F || r >= 0x2E80) {
			w += 2
		} else {
			w++
		}
	}
	return w
}

// truncateVisible cuts plain text to width cells, ending with
// an ellipsis when it had to cut.
func truncateVisible(s string, width int) string {
	if visibleWidth(s) <= width {
		return s
	}
	out := ""
	for _, r := range s {
		if visibleWidth(out)+1 > width-1 {
			break
		}
		out += string(r)
	}
	return out + "…"
}

func printLogo() {
	line1 := color.New(color.FgCyan, color.Bold).Sprint(`    ___    _         __`)
	line2 := color.New(color.FgCyan, color.Bold).Sprint(`   /   |  (_)  _  __/ /_  __`)
	line3 := color.New(color.FgBlue, color.Bold).Sprint(`  / /| | / /  | |/_/ __/ / / /`)
	line4 := color.New(color.FgBlue, color.Bold).Sprint(` / ___ |/ /  _>  </ /_/ /_/ /`)
	line5 := color.New(color.FgMagenta, color.Bold).Sprint(`/_/  |_/_/  /_/|_|\__/\__, /`)
	line6 := color.New(color.FgMagenta, color.Bold).Sprint(`                     /____/`)

	fmt.Println()
	fmt.Printf("  %s\n", line1)
	fmt.Printf("  %s\n", line2)
	fmt.Printf("  %s\n", line3)
	fmt.Printf("  %s\n", line4)
	fmt.Printf("  %s\n", line5)
	fmt.Printf("  %s\n", line6)
	fmt.Println(color.New(color.FgHiBlack).Sprint("  ◆═════════════════════════════════════════════════════◆"))
	fmt.Printf("  │ %s │\n", color.New(color.FgCyan, color.Bold).Sprintf("   AIXFY Extension Builder CLI - Version %-10s", utils.PackageVersion))
	fmt.Println(color.New(color.FgHiBlack).Sprint("  ◆═════════════════════════════════════════════════════◆"))
	fmt.Println()
}

// menuLibraryCount is the "Libraries" row of the interactive menu's
// project summary: every section that ships libraries into the
// build, not just dependencies and provided_dependencies. An
// `override:` replacement is a library the project ships (it
// resolves and is substituted into the classpath), and with
// `xtend: true` the two injected runtime libs
// (XtendRuntimeLibCoords) are compile deps too — neither was
// counted, so a project with 3 dependencies + 1 override + Xtend
// reported "3 package(s)" for a 6-library classpath (B2-L10).
//
// But an override whose target is already declared in one of the
// lists (B3-L7) must not be counted twice: ValidateOverrides
// requires the overridden library to stay declared (or be a
// bundled runtime jar), so the common override — a provided gson
// 2.10.1 replaced by an override gson 2.11.0 — is one library on
// the classpath, not two. Only overrides whose target is NOT
// declared (a bundled runtime jar) add one, and the same rule
// applies to the injected Xtend libs when the user already lists
// one of them explicitly. An entry that does not parse as a
// coordinate (and is not a local file) cannot match a declared
// target, so it still counts — a malformed entry fails loudly
// elsewhere, and the count must not silently drop it here.
func menuLibraryCount(cfg *config.Config) int {
	declared := make(map[string]bool)
	declaredFiles := make(map[string]bool)
	// B4-L4: an entry that parses as neither a coordinate nor a
	// local file still counts (it fails loudly elsewhere, and the
	// count must not silently drop it) — but once, per distinct
	// spelling, not once per duplicated line.
	unparseable := make(map[string]bool)
	for _, dep := range append(append(append(append([]string(nil), cfg.Dependencies...), cfg.SharedDeps...), cfg.ProvidedDependencies...), cfg.CompileTime...) {
		if services.HasExtFold(dep, ".jar") || services.HasExtFold(dep, ".aar") {
			declaredFiles[filepath.Base(dep)] = true
			continue
		}
		if c, err := resolver.ParseArtifactCoordinate(dep); err == nil {
			declared[c.GroupID+":"+c.ArtifactID] = true
		} else {
			unparseable[dep] = true
		}
	}
	// B4-L4: the base count is the deduped declared set, not the
	// raw length sum of the four lists — a coordinate in both
	// dependencies: and shared_deps: is one library on the
	// classpath, and a duplicated line in one list is one library
	// too. (B3-L7 deduped overrides and injected Xtend libs
	// against this set but left the base sum raw.)
	n := len(declared) + len(declaredFiles) + len(unparseable)
	for _, ov := range cfg.Override {
		if services.HasExtFold(ov, ".jar") || services.HasExtFold(ov, ".aar") {
			if declaredFiles[filepath.Base(ov)] {
				continue
			}
		} else if c, err := resolver.ParseArtifactCoordinate(ov); err == nil {
			if declared[c.GroupID+":"+c.ArtifactID] {
				continue
			}
		}
		n++
	}
	if cfg.Xtend {
		for _, coord := range services.XtendRuntimeLibCoords() {
			if c, err := resolver.ParseArtifactCoordinate(coord); err == nil && declared[c.GroupID+":"+c.ArtifactID] {
				continue
			}
			n++
		}
	}
	return n
}

// menuLanguageLabel is the "Language" row of the interactive menu's
// project summary. Kotlin and Xtend can both be on, so the label
// names both — an Xtend-only project used to read "Java" here
// because cfg.Xtend was never consulted.
func menuLanguageLabel(cfg *config.Config) string {
	// B2-L9: Kotlin is on when enabled, version pin or not — a
	// project with `kotlin: {enabled: true}` and no version is
	// valid (the build compiles it with the default version), but
	// the old check required a non-empty CompilerVersion, so it
	// read "Java" (or "Xtend" when both were on). The version
	// suffix stays conditional: "Kotlin" with no pin.
	kotlin := cfg.Kotlin.Enabled
	kotlinLabel := "Kotlin"
	if cfg.Kotlin.CompilerVersion != "" {
		kotlinLabel = "Kotlin (" + cfg.Kotlin.CompilerVersion + ")"
	}
	switch {
	case kotlin && cfg.Xtend:
		return kotlinLabel + " + Xtend"
	case kotlin:
		return kotlinLabel
	case cfg.Xtend:
		return "Xtend"
	default:
		return "Java"
	}
}

// menuObfuscationLabel is the "Obfuscation" row of the interactive
// menu's project summary. R8 is a shrinker too — a project with
// `R8: true` used to read "Disabled" here because only ProGuard
// was checked — so the label names which one is on.
func menuObfuscationLabel(cfg *config.Config) string {
	proguard := cfg.Proguard != nil && *cfg.Proguard
	switch {
	case cfg.R8 && proguard:
		return "Enabled (R8 + ProGuard)"
	case cfg.R8:
		return "Enabled (R8)"
	case proguard:
		return "Enabled (ProGuard)"
	default:
		return "Disabled"
	}
}

func runInteractiveMenu(fs *services.FileService, lgr *services.Logger, lib *services.LibService) {
	hasConfig := false
	if _, err := os.Stat(fs.ConfigFile()); err == nil {
		hasConfig = true
	}

	var cfg *config.Config
	var cfgErr error
	if hasConfig {
		cfg, cfgErr = config.LoadConfig(fs.ConfigFile())
	}

	if cfg != nil {
		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxBorder("╭", "╮")))
		fmt.Println(menuBoxLine(color.New(color.FgCyan, color.Bold).Sprint("📂 Project Summary")))
		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxLine(strings.Repeat("─", menuBoxInner-2))))

		formatRow := func(label, val string, colorFn func(string) string) {
			lbl := "  • " + label + ": "
			val = truncateVisible(val, menuBoxInner-2-visibleWidth(lbl))
			fmt.Println(menuBoxLine(color.New(color.FgHiBlack).Sprint(lbl) + colorFn(val)))
		}

		formatRow("Directory", filepath.Base(fs.Cwd), func(s string) string { return color.New(color.FgCyan, color.Bold).Sprint(s) })
		formatRow("Version", cfg.Version, func(s string) string { return color.GreenString(s) })
		formatRow("Min SDK", strconv.Itoa(cfg.MinSDK), func(s string) string { return color.MagentaString(s) })
		lang := menuLanguageLabel(cfg)
		formatRow("Language", lang, func(s string) string { return color.CyanString(s) })
		libCount := menuLibraryCount(cfg)
		formatRow("Libraries", strconv.Itoa(libCount)+" package(s)", func(s string) string { return color.BlueString(s) })

		obfuscation := menuObfuscationLabel(cfg)
		formatRow("Obfuscation", obfuscation, func(s string) string {
			if strings.HasPrefix(s, "Enabled") {
				return color.GreenString(s)
			}
			return color.RedString(s)
		})

		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxBorder("╰", "╯")))
	} else if hasConfig {
		// aixfy.yml exists but does not load: say so, with the
		// error, instead of claiming this is not a project at
		// all — the old box sent the user off to create a new
		// project when the real problem was a typo in theirs.
		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxBorder("╭", "╮")))
		fmt.Println(menuBoxLine(color.New(color.FgRed, color.Bold).Sprint("⚠ aixfy.yml could not be loaded")))
		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxLine(strings.Repeat("─", menuBoxInner-2))))
		fmt.Println(menuBoxLine(color.New(color.FgHiBlack).Sprint("  Fix the file, then run aixfy again.")))
		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxBorder("╰", "╯")))
		lgr.Err(fmt.Sprintf("Invalid aixfy.yml: %v", cfgErr))
	} else {
		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxBorder("╭", "╮")))
		fmt.Println(menuBoxLine(color.New(color.FgYellow, color.Bold).Sprint("💡 Getting Started")))
		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxLine(strings.Repeat("─", menuBoxInner-2))))
		fmt.Println(menuBoxLine(color.New(color.FgHiBlack).Sprint("  You are not currently in an AIXFY project folder.")))
		fmt.Println(menuBoxLine(color.New(color.FgHiBlack).Sprint("  Select 'Create new extension project' to begin!")))
		fmt.Println(color.New(color.FgHiBlack).Sprint(menuBoxBorder("╰", "╯")))
	}
	fmt.Println()

	// The menu lists Create first, like the `aixfy --help` command
	// list: starting a new project is the first thing a user
	// here wants, and the old order (Build, Clean, Create) buried
	// it third. The switch cases below follow this order.
	options := []string{
		"✨  Create new extension project",
		"🛠️  Build extension project",
		"🧹  Clean build files and caches",
		"📦  Work with project dependencies",
		"🚀  Upgrade AIXFY CLI",
		"📖  Show usage help",
		"❌  Exit",
	}

	// A-IMP-5: the menu loops: showing the usage help returns to
	// the menu instead of falling out of the function (and out of
	// the program). Every other choice still ends the process with
	// os.Exit, as before.
	reader := bufio.NewReader(os.Stdin)
	for {
		fmt.Println("Select a command to execute:")
		for i, opt := range options {
			fmt.Printf("  [%d] %s\n", i+1, opt)
		}
		fmt.Println()

		var choice int
		for {
			fmt.Print("Enter selection (1-7): ")
			input, err := reader.ReadString('\n')
			if err != nil {
				menuInputError()
			}
			input = strings.TrimSpace(input)
			val, err := strconv.Atoi(input)
			if err == nil && val >= 1 && val <= 7 {
				choice = val - 1
				break
			}
			fmt.Println(color.RedString("Invalid selection. Try again."))
		}

		switch choice {
		case 1: // Build
			fmt.Println("\nSelect build mode:")
			fmt.Println("  [1] ⚡ Standard Build")
			fmt.Println("  [2] 🔒 Optimized Build (shrinks & obfuscates using ProGuard)")
			var optChoice int
			for {
				fmt.Print("Enter selection (1-2): ")
				input, err := reader.ReadString('\n')
				if err != nil {
					menuInputError()
				}
				input = strings.TrimSpace(input)
				val, err := strconv.Atoi(input)
				if err == nil && val >= 1 && val <= 2 {
					optChoice = val - 1
					break
				}
				fmt.Println(color.RedString("Invalid selection. Try again."))
			}

			fmt.Println("\nEnable verbose logging?")
			fmt.Println("  [1] No (standard logs)")
			fmt.Println("  [2] Yes (detailed/debug logs)")
			var verboseChoice int
			for {
				fmt.Print("Enter selection (1-2): ")
				input, err := reader.ReadString('\n')
				if err != nil {
					menuInputError()
				}
				input = strings.TrimSpace(input)
				val, err := strconv.Atoi(input)
				if err == nil && val >= 1 && val <= 2 {
					verboseChoice = val - 1
					break
				}
				fmt.Println(color.RedString("Invalid selection. Try again."))
			}

			lgr.Debug = verboseChoice == 1
			builder := NewBuildCommand(fs, lgr, lib)
			os.Exit(builder.Run(false, optChoice == 1, false, optChoice == 1, false, false, false, false, false, 0, false, false, false))

		case 2: // Clean
			fmt.Println("\nSelect clean mode:")
			fmt.Println("  [1] 🧹 Standard Clean (deletes only build cache)")
			fmt.Println("  [2] 🗑️  Deep Clean (deletes build cache and out directory)")
			var cleanChoice int
			for {
				fmt.Print("Enter selection (1-2): ")
				input, err := reader.ReadString('\n')
				if err != nil {
					menuInputError()
				}
				input = strings.TrimSpace(input)
				val, err := strconv.Atoi(input)
				if err == nil && val >= 1 && val <= 2 {
					cleanChoice = val - 1
					break
				}
				fmt.Println(color.RedString("Invalid selection. Try again."))
			}

			cleaner := NewCleanCommand(fs, lgr)
			os.Exit(cleaner.Run(cleanChoice == 1))

		case 0: // Create
			fmt.Print("\nEnter your extension name: ")
			nameInput, err := reader.ReadString('\n')
			if err != nil {
				menuInputError()
			}
			name := strings.TrimSpace(nameInput)

			// The package and author are asked the same way the
			// `create` command asks them — with the derived value
			// shown as the default, so Enter accepts it and typing
			// replaces it. An empty package used to be a hard error
			// after four prompts, and an empty author silently
			// became "AIXFY" instead of the git name.
			var pkg string
			if def, ok := defaultPackageFor(name); ok {
				pkg, err = promptWithDefault(reader, "Package name", def)
			} else {
				pkg, err = promptWithDefault(reader, "Package name (e.g. com.example)", "")
			}
			if err != nil {
				menuInputError()
			}

			var authorName string
			authorName, err = promptWithDefault(reader, "Author name", gitUserName())
			if err != nil {
				menuInputError()
			}

			fmt.Println("\nLanguage:")
			fmt.Println("  [1] Java")
			fmt.Println("  [2] Kotlin")
			fmt.Println("  [3] Xtend")
			var langChoice string
			for {
				fmt.Print("Enter selection (1-3): ")
				input, err := reader.ReadString('\n')
				if err != nil {
					menuInputError()
				}
				input = strings.TrimSpace(input)
				if input == "1" {
					langChoice = "Java"
					break
				} else if input == "2" {
					langChoice = "Kotlin"
					break
				} else if input == "3" {
					langChoice = "Xtend"
					break
				}
				fmt.Println(color.RedString("Invalid selection. Try again."))
			}

			fmt.Println("\nKeep the typed case in the project and package names?")
			fmt.Println("  [1] No (normalise: lower-case package, PascalCase class)")
			fmt.Println("  [2] Yes (keep the typed case)")
			var caseChoice int
			for {
				fmt.Print("Enter selection (1-2): ")
				input, err := reader.ReadString('\n')
				if err != nil {
					menuInputError()
				}
				input = strings.TrimSpace(input)
				val, err := strconv.Atoi(input)
				if err == nil && val >= 1 && val <= 2 {
					caseChoice = val - 1
					break
				}
				fmt.Println(color.RedString("Invalid selection. Try again."))
			}

			fmt.Println("\nWrite the full aixfy.yml key set?")
			fmt.Println("  [1] No (starter set)")
			fmt.Println("  [2] Yes (full key set with defaults)")
			var allChoice int
			for {
				fmt.Print("Enter selection (1-2): ")
				input, err := reader.ReadString('\n')
				if err != nil {
					menuInputError()
				}
				input = strings.TrimSpace(input)
				val, err := strconv.Atoi(input)
				if err == nil && val >= 1 && val <= 2 {
					allChoice = val - 1
					break
				}
				fmt.Println(color.RedString("Invalid selection. Try again."))
			}

			scaffolder := NewCreateCommand(fs, lgr, lib)
			// Editor 4 is "all three", the same default the `create`
			// command uses: 2 is IntelliJ+Eclipse only, which used to
			// silently skip the VS Code files here.
			os.Exit(scaffolder.Run(name, pkg, authorName, langChoice, 4, caseChoice == 1, allChoice == 1))

		case 3: // Deps
			fmt.Println("\nChoose dependencies action:")
			fmt.Println("  [1] 🔄 Sync - Synchronize dependencies")
			fmt.Println("  [2] 🌳 Tree - Show dependency tree")
			var actionChoice int
			for {
				fmt.Print("Enter selection (1-2): ")
				input, err := reader.ReadString('\n')
				if err != nil {
					menuInputError()
				}
				input = strings.TrimSpace(input)
				if input == "1" || input == "2" {
					actionChoice, _ = strconv.Atoi(input)
					break
				}
				fmt.Println(color.RedString("Invalid selection. Try again."))
			}

			deps := NewDepsCommand(fs, lgr, lib)
			if actionChoice == 1 {
				os.Exit(deps.RunSync(false, false, false, false, false))
			} else {
				os.Exit(deps.RunTree())
			}

		case 4: // Upgrade
			upgrader := NewUpgradeCommand(fs, lgr)
			os.Exit(upgrader.Run(false, "", ""))

		case 5: // Usage
			fmt.Println("\nRun the tool with individual commands to see specific options:")
			fmt.Println("  aixfy create --help")
			fmt.Println("  aixfy build --help")
			fmt.Println("  aixfy clean --help")
			fmt.Println("  aixfy deps --help")
			fmt.Println("  aixfy sync --help")
			fmt.Println("  aixfy sync build --help")
			fmt.Println("  aixfy upgrade --help")
			fmt.Println()
			continue // back to the menu

		case 6: // Exit
			fmt.Println(color.New(color.FgHiBlack).Sprint("Goodbye!"))
			os.Exit(0)
		}
	}
}

// menuInputError ends the interactive menu when stdin closes or a
// read fails: the menu did nothing, so it must not report success
// (exit 0) the way it used to when stdin was piped or closed.
func menuInputError() {
	fmt.Fprintln(os.Stderr, "Input closed — exiting.")
	os.Exit(1)
}
