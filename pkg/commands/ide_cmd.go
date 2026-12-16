package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

	"github.com/spf13/cobra"
)

// IdeCommand regenerates editor files for the current project from
// the dependencies as resolved right now — for old projects created
// before VS Code support, or after hand-editing the editor files.
// Editor selects which editors to regenerate (see editorAll below);
// the default regenerates all three, exactly as before.
type IdeCommand struct {
	fs     *services.FileService
	lgr    *services.Logger
	lib    *services.LibService
	editor int
	// warned is the set of warning texts this command has already
	// logged (see warnOnce) — the same shape as DepsCommand.warned:
	// the stdlib collapse is recomputed by the editor-lists step
	// and again inside refreshIDEFiles, so one `aixfy ide` run
	// with a stdlib skew would otherwise warn twice.
	warned map[string]bool
}

func NewIdeCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *IdeCommand {
	return &IdeCommand{fs: fs, lgr: lgr, lib: lib, editor: editorAll}
}

// warnOnce logs a warning at most once per command run, keyed by
// its exact text (A3-L4) — the same shape as DepsCommand.warnOnce
// and BuildCommand.warnOnce.
func (c *IdeCommand) warnOnce(msg string) {
	if c.warned == nil {
		c.warned = make(map[string]bool)
	}
	if c.warned[msg] {
		return
	}
	c.warned[msg] = true
	if c.lgr != nil {
		c.lgr.Warn(msg)
	}
}

// Editor values for `aixfy ide --ide` — the same mapping `aixfy
// create --ide` uses (0=intellij, 1=eclipse, 3=vscode, 4=all three).
const (
	editorIntellij = 0
	editorEclipse  = 1
	editorVSCode   = 3
	editorAll      = 4
)

// parseIdeEditor maps an --ide value to its editor number, like the
// --ide switch in the create command.
func parseIdeEditor(ideOpt string) (int, error) {
	switch strings.ToLower(ideOpt) {
	case "all":
		return editorAll, nil
	case "intellij":
		return editorIntellij, nil
	case "eclipse":
		return editorEclipse, nil
	case "vscode":
		return editorVSCode, nil
	default:
		return 0, fmt.Errorf("invalid --ide value %q: expected intellij, eclipse, vscode or all", ideOpt)
	}
}

// ideEditorNames names the editors an --ide value regenerates, for
// the final log line.
func ideEditorNames(editor int) string {
	switch editor {
	case editorIntellij:
		return "IntelliJ"
	case editorEclipse:
		return "Eclipse"
	case editorVSCode:
		return "VS Code"
	default:
		return "IntelliJ, Eclipse and VS Code"
	}
}

// ideSyncDrift describes how aixfy.yml's dependency lists differ from
// the last sync recorded in .AIXFY/last_sync.json, or "" when they
// match. A missing last_sync.json also yields "" — a fresh project
// has no box yet, so there is nothing stale to warn about. A file
// that exists but is unreadable or unparseable yields a warning
// naming it instead (B5-L5): the sync state is unknown, and
// silently reporting "no drift" would let `aixfy ide` write editor
// files from the stale box with no warning at all.
// dependency added to or removed from aixfy.yml is invisible to it
// until the next sync; the caller warns with this instead of silently
// writing editor files for the old set.
func ideSyncDrift(fs *services.FileService, cfg *config.Config) string {
	metaPath := filepath.Join(fs.DotAIXFYDir(), "last_sync.json")
	metaBytes, err := os.ReadFile(metaPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		// B5-L5: the file exists but cannot be read — say so
		// instead of silently reporting no drift and letting
		// `ide` write editor files from the stale box.
		return fmt.Sprintf("last_sync.json is unreadable (%v) — the last sync state is unknown, run `aixfy sync` first", err)
	}
	var lastMeta SyncMetadata
	if err := json.Unmarshal(metaBytes, &lastMeta); err != nil {
		// B5-L5: same for a torn file — a kill mid-write used to
		// leave exactly this behind (saveSyncMetadata now writes
		// atomically, but a file torn by an older build, or by
		// hand, must still warn rather than read as "in sync").
		return fmt.Sprintf("last_sync.json is unreadable (%v) — the last sync state is unknown, run `aixfy sync` first", err)
	}
	var parts []string
	diff := func(label string, now, was []string) {
		added, removed := listDiff(now, was)
		if len(added) > 0 {
			parts = append(parts, label+" added: "+strings.Join(added, ", "))
		}
		if len(removed) > 0 {
			parts = append(parts, label+" removed: "+strings.Join(removed, ", "))
		}
	}
	diff("dependencies", cfg.Dependencies, lastMeta.Dependencies)
	diff("shared_deps", cfg.SharedDeps, lastMeta.SharedDeps)
	diff("provided_dependencies", cfg.ProvidedDependencies, lastMeta.ProvidedDependencies)
	diff("compile_time", cfg.CompileTime, lastMeta.CompileTime)
	diff("override", cfg.Override, lastMeta.Overrides)
	// The same ten sync inputs doProjectDepsNeedSync compares
	// (B2-L8): the five dep lists above were the only ones
	// diffed, so an excludes:/repositories: edit, a Kotlin or
	// Xtend flip, or a resolver change wrote editor files from
	// the stale box with no warning at all — while a one-word
	// dependency edit warned loudly. The scalar fields name the
	// changed input instead of listing values.
	diff("excludes", cfg.Excludes, lastMeta.Excludes)
	diff("repositories", cfg.Repositories, lastMeta.Repositories)
	if cfg.Kotlin.Enabled != lastMeta.KotlinEnabled {
		parts = append(parts, "kotlin enabled changed")
	}
	if cfg.Kotlin.CompilerVersion != lastMeta.KotlinVersion {
		parts = append(parts, "kotlin version changed")
	}
	if cfg.Xtend != lastMeta.XtendEnabled {
		parts = append(parts, "xtend enabled changed")
	}
	// B4-L1: compare like with like. The recorded Resolver is the
	// EFFECTIVE resolver of the last sync — including a CLI
	// --maven/--gradle flag — while cfg.Resolver is the yml value,
	// so comparing them directly warns "resolver changed" on every
	// `aixfy ide` run after any flagged sync, and re-syncing never
	// clears it (the sync re-records the flagged resolver). The
	// M-1 fix only skipped the comparison when `resolver:` is
	// unset; an explicitly set key still compared the wrong two
	// things. Warn only when the yml value changed since the last
	// sync: against YmlResolver when the metadata records it,
	// against the effective Resolver for metadata written before
	// that field existed (the old behaviour, which at least clears
	// after a flag-free sync).
	if cfg.ResolverSet {
		was := lastMeta.YmlResolver
		if was == "" {
			was = lastMeta.Resolver
		}
		if cfg.Resolver != was {
			parts = append(parts, "resolver changed")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ")
}

// listDiff returns the multiset differences between two string
// lists: order does not matter, but duplicates do — like
// slicesEqual, which doProjectDepsNeedSync uses for the same ten
// sync inputs. The old set diff missed duplicate-only changes
// (now=[a, a], was=[a] reported no drift), so a duplicated
// coordinate line in aixfy.yml triggered a re-sync at build time
// while `aixfy ide` wrote editor files from the stale box with no
// warning at all. An entry that appears once more in `now` than
// in `was` is listed once per excess copy in `added` (and
// symmetrically for `removed`), in first-appearance order.
func listDiff(now, was []string) (added, removed []string) {
	wasCounts := make(map[string]int, len(was))
	for _, s := range was {
		wasCounts[s]++
	}
	for _, s := range now {
		if wasCounts[s] > 0 {
			wasCounts[s]--
			continue
		}
		added = append(added, s)
	}
	nowCounts := make(map[string]int, len(now))
	for _, s := range now {
		nowCounts[s]++
	}
	for _, s := range was {
		if nowCounts[s] > 0 {
			nowCounts[s]--
			continue
		}
		removed = append(removed, s)
	}
	return added, removed
}

func newIdeCmd() *cobra.Command {
	var ideOpt string
	var ideYmlFlag string
	var ideCmd = &cobra.Command{
		Use:   "ide",
		Short: "Regenerate the IntelliJ, Eclipse and VS Code editor files for this project.",
		// No positionals: ide works on the current project. NoArgs
		// makes a stray argument a loud error instead of silently
		// ignoring it.
		Args: noPositionalArgs,
		Long: `Regenerates editor files for the current project from the resolved
dependencies: IntelliJ (.idea/libraries), Eclipse (.classpath) and
VS Code (.vscode/settings.json).

Useful for old projects created before VS Code support, or after
hand-editing the editor files. With --ide all (default) or --ide
vscode, the VS Code files are created; IntelliJ and Eclipse files
are created when missing and refreshed when present. Pass --ide
intellij|eclipse|vscode|all (default all)
to regenerate only one editor's files.

The files reflect the last sync, not aixfy.yml as edited: run
aixfy sync (or build) first after changing dependencies, or
aixfy ide warns that the yml changed since the last sync and
names the added/removed dependencies.

The IntelliJ and Eclipse files also wire in the category check:
a wrong category in @DesignerComponent is flagged as you type
in Eclipse and VS Code, and at IntelliJ's compile step, with
the same error the build reports. (Kotlin
sources have no typing-time check — the build still catches a
wrong category there.)

VS Code notes: open the project folder root in VS Code (not a
subfolder), and use the Hybrid or Standard Java language server mode —
dependency completion does not work in LightWeight mode.`,
		Run: func(cmd *cobra.Command, args []string) {
			editor, err := parseIdeEditor(ideOpt)
			if err != nil {
				// Errors go to stderr with the cobra-style prefix
				// (P2-11): this used to print to stdout, so scripts
				// capturing stderr missed the reason.
				fmt.Fprintln(os.Stderr, "Error: "+err.Error()+".")
				os.Exit(1)
			}

			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, ideYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			ide := NewIdeCommand(fs, lgr, lib)
			ide.editor = editor
			os.Exit(ide.Run())
		},
	}
	ideCmd.Flags().StringVar(&ideOpt, "ide", "all", "Which editor configs to regenerate: intellij, eclipse, vscode or all.")
	ideCmd.Flags().StringVar(&ideYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")
	return ideCmd
}

func (c *IdeCommand) Run() int {
	cfg, err := config.LoadConfig(c.fs.ConfigFile())
	if err != nil {
		c.lgr.Err("Not in an AIXFY project: " + err.Error())
		return 1
	}
	c.fs.SetJavaHome(cfg.JavaHome)
	// Fail fast on a bad `java_home` instead of silently falling back
	// to the system JDK — but only when java_home is explicitly
	// configured (R2-N8). With no java_home set, JavaHomeDir also
	// errors on a JDK-less machine (no JAVA_HOME, no java on PATH),
	// and `aixfy ide` used to fail outright blaming java_home for a
	// JDK that was never configured — even though the VS Code path
	// tolerates no JDK (refreshIDEFiles warns and continues with an
	// empty java.home). With no explicit java_home, warn and carry
	// on instead; the editor files are still generated, just without
	// a java.home setting.
	if _, err := c.fs.JavaHomeDir(); err != nil {
		// On Android java_home is ignored entirely (the bundled JDK
		// is the JDK), so a set java_home must never hard-fail `ide`
		// there -- warn and carry on like the unset case.
		if runtime.GOOS != "android" && strings.TrimSpace(cfg.JavaHome) != "" {
			c.lgr.Err(c.fs.JavaHomeErrorText(err))
			return 1
		}
		c.lgr.Warn("No JDK found (" + err.Error() + ") — editor files will be generated without a java.home setting.")
	}

	// B2-L1: take the build lock, like build/clean/test do. `ide`
	// rewrites the same .idea/.classpath/.vscode files a locked
	// build regenerates, and reads the cached box a concurrent
	// sync may be rewriting.
	unlock, err := acquireBuildLock(c.fs)
	if err != nil {
		c.lgr.Err(err.Error())
		return 1
	}
	defer unlock()

	c.lgr.StartTaskWhy("Editor files", "telling your editor where the libraries are")

	// Resolve both lists up front and abort on any failure BEFORE
	// touching the IDE files: updateIntellijLibIndex prunes stale
	// library files and rewrites provided-deps.xml, and
	// updateEclipseClasspath rewrites .classpath, so a half-resolved
	// list would wipe good files and only fail afterwards.
	providedList, err := c.lib.ProvidedDependencies(cfg)
	if err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to resolve provided dependencies: %v", err))
		return 1
	}
	extDeps, err := c.lib.ExtensionDependencies(cfg, false, true, true)
	if err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to resolve project dependencies: %v", err))
		return 1
	}
	// B8R4-01: one shared warned map for the whole run. The
	// stale-jar warning fires from several writers with
	// identical text — the IntelliJ/Eclipse refresh through
	// DepsCommand.warnOnce, the VS Code refresh through
	// IdeCommand.warnOnce — and two separate maps printed it
	// twice per `ide` run (four times under `migrate
	// template`). Construct the DepsCommand once, up front,
	// and point it at this command's map, so every warnOnce in
	// the run dedups against the same set.
	deps := NewDepsCommand(c.fs, c.lgr, c.lib)
	if c.warned == nil {
		c.warned = make(map[string]bool)
	}
	deps.warned = c.warned

	// Stdlib version collapse (F6), same as the compile classpath:
	// the editor lists must never show a provided stdlib version
	// the build does not compile against.
	providedList = collapseProvidedStdlib(c.lib, cfg, providedList, c.warnOnce)

	var projectAars []string
	for _, art := range extDeps {
		if services.HasExtFold(art.ArtifactFile, ".aar") {
			projectAars = append(projectAars, art.ArtifactFile)
		}
	}
	if len(projectAars) > 0 {
		if _, err := c.lib.ExtractAars(projectAars); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to extract project AARs: %v", err))
			return 1
		}
	}

	// --ide filters which editors regenerate: IntelliJ and Eclipse
	// share ensureEditorFiles (it takes the same editor value), VS
	// Code is refreshIDEFiles on its own.
	wantIntellij := c.editor == editorIntellij || c.editor == editorAll
	wantEclipse := c.editor == editorEclipse || c.editor == editorAll
	wantVSCode := c.editor == editorVSCode || c.editor == editorAll

	// The DepsCommand was constructed (and its warned map shared)
	// above, before the stdlib collapse, so the IntelliJ/Eclipse
	// writers below dedup against the same map as the VS Code
	// refresh (B8R4-01).

	// A refused check jar strips its stale wiring from BOTH
	// editor files whatever --ide says (B-R1): --ide vscode never
	// calls ensureEditorFiles, and --ide intellij / --ide eclipse
	// only regenerate one editor's files — but the refused jar
	// must stop running in the editors that were NOT regenerated
	// too. The helper no-ops when the jar resolves fine, and the
	// ensure/update calls below would strip the same files again
	// (finding nothing left to do) if it already ran.
	deps.stripStaleCheckJarWiring()

	// `aixfy ide` regenerates from the last synced resolution, not
	// from aixfy.yml as edited: a dependency removed from (or added
	// to) aixfy.yml stays in (or out of) the editor files until the
	// next sync, because ExtensionDependencies reads the cached box
	// — and the Gradle-shaped branch collects the whole box. Say so
	// loudly instead of silently writing stale files; a build syncs
	// when it needs to, so building clears this too.
	if drift := ideSyncDrift(c.fs, cfg); drift != "" {
		c.lgr.Warn("aixfy.yml changed since the last sync (" + drift + ") — run `aixfy sync` (or build) first: these editor files still reflect the last sync.")
	}

	if wantIntellij || wantEclipse {
		if err := deps.ensureEditorFiles(providedList, extDeps, c.editor); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to create editor files: %v", err))
			return 1
		}
	}

	if wantIntellij {
		if err := deps.updateIntellijLibIndex(providedList, extDeps); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to update IntelliJ library files: %v", err))
			return 1
		}
	}

	if wantEclipse {
		if err := deps.updateEclipseClasspath(providedList, extDeps); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to update Eclipse classpath: %v", err))
			return 1
		}
	}

	if wantVSCode {
		if err := refreshIDEFiles(c.fs, c.lib, cfg, c.warnOnce); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to regenerate editor files: %v", err))
			return 1
		}
	}

	c.lgr.StopTask(true)
	c.lgr.Log("Editor files regenerated — " + ideEditorNames(c.editor) + " (created when missing, refreshed when present).")
	return 0
}
