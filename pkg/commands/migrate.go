package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

type MigrateCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
	// warned is the set of warning texts this command has already
	// logged (see warnOnce) — the same shape as IdeCommand.warned
	// and DepsCommand.warned: getProvidedDeps and the editor
	// refresh below warn about the same stale jar, so one
	// `aixfy migrate` run used to print it up to four times
	// (B8R4-01).
	warned map[string]bool
}

func NewMigrateCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *MigrateCommand {
	return &MigrateCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

// warnOnce logs a warning at most once per command run, keyed by
// its exact text (A3-L4) — the same shape as IdeCommand.warnOnce
// and DepsCommand.warnOnce.
func (m *MigrateCommand) warnOnce(msg string) {
	if m.warned == nil {
		m.warned = make(map[string]bool)
	}
	if m.warned[msg] {
		return
	}
	m.warned[msg] = true
	if m.lgr != nil {
		m.lgr.Warn(msg)
	}
}

// minSdkOverrideError validates an explicitly passed --min-sdk value
// for migrate: the flag defaults to 0 ("not passed"), and the utils
// treat any value <= 0 as unset. An out-of-range value used to be
// written verbatim into the migrated aixfy.yml while the migration
// still reported success — the failure only surfaced at the next
// `aixfy build` (P2-01). Same 1–37 range and message as build
// --minSdk (minSdkFlagError).
func minSdkOverrideError(value int) error {
	if value != 0 && (value < 1 || value > 37) {
		return fmt.Errorf("--min-sdk %d is out of range (1-37): pass an API level 1–37 or omit the flag", value)
	}
	return nil
}

// getProvidedDeps resolves compiler and runtime dependencies provided by App Inventor
func (m *MigrateCommand) getProvidedDeps() ([]string, []string) {
	artifacts, err := m.lib.ProvidedDependencies(nil)
	var providedDepJars []string
	var providedDepSources []string
	if err != nil {
		// A broken/absent tool tree used to fail silently here and
		// scaffold editor files with no provided jars at all
		// behind a "MIGRATED SUCCESSFULLY!" banner.
		m.lgr.Warn(fmt.Sprintf("Could not resolve provided dependencies: %v — editor files will omit provided libraries; run `aixfy ide` after fixing the toolchain.", err))
		return providedDepJars, providedDepSources
	}
	for _, art := range artifacts {
		jarOK := false
		jar, err := art.ClassesJar()
		if err == nil {
			// B8R3-01: same guard as create (B8-03) — a
			// stale box entry must not land in the
			// migrated project's editor files, and its
			// sources jar must not be attached to a
			// skipped binary (the attach below runs only
			// when the binary survived this check).
			// B8R4-01: warn through m.warnOnce, not raw
			// m.lgr.Warn — the editor refresh below warns
			// the identical text, and one migrate run
			// must print it once, not four times.
			if checkEditorJar(art.Coordinate, jar, true, m.warnOnce) {
				providedDepJars = append(providedDepJars, jar)
				jarOK = true
			}
		} else {
			// A provided artifact whose classes jar cannot be
			// resolved used to be skipped silently, so the editor
			// files quietly omitted a library the build expects.
			m.lgr.Warn(fmt.Sprintf("Could not resolve classes jar for provided dependency %s: %v — editor files will omit it.", art.Coordinate, err))
		}
		// B8R4-02: attach the sources jar only when it exists
		// on disk (same guard as create, B8-03) — a live binary
		// with a dead sources jar used to land in the migrated
		// project's editor files as a dead <SOURCES>/sourcepath
		// entry with no warning. The refresh writers below warn
		// the identical text through the shared warnOnce map
		// (B8R4-01), so one migrate run still prints it once.
		if jarOK && art.SourcesJar != "" && checkEditorSourcesJar(art.Coordinate, art.SourcesJar, true, m.warnOnce) {
			providedDepSources = append(providedDepSources, art.SourcesJar)
		}
	}
	// The annotation processor jar is a build tool, not a compile
	// dependency, so it is deliberately NOT in any editor list (same
	// as `aixfy create`).
	return providedDepJars, providedDepSources
}

// refreshMigratedEditorFiles regenerates the editor files for a
// freshly migrated project: ScaffoldConfigs writes the IntelliJ and
// Eclipse files but no VS Code files, so run the same create-missing
// step + VS Code refresh `aixfy ide` runs. It returns false when the
// editor files could not be refreshed — the migration itself already
// succeeded, but the caller says so in its banner instead of printing
// "MIGRATED SUCCESSFULLY!" as if everything were fine.
func (m *MigrateCommand) refreshMigratedEditorFiles(destDir string) bool {
	fail := func(format string, args ...any) bool {
		m.lgr.Warn(fmt.Sprintf(format, args...))
		return false
	}
	fs2, err := services.NewFileService(destDir, m.lgr)
	if err != nil {
		return fail("Could not refresh editor files for the migrated project: %v", err)
	}
	lib2, err := services.NewLibService(fs2, m.lgr)
	if err != nil {
		return fail("Could not refresh editor files for the migrated project: %v", err)
	}
	cfg, err := config.LoadConfig(fs2.ConfigFile())
	if err != nil {
		return fail("Could not refresh editor files for the migrated project: %v", err)
	}
	fs2.SetJavaHome(cfg.JavaHome)
	provided, err := lib2.ProvidedDependencies(cfg)
	if err != nil {
		return fail("Could not refresh editor files for the migrated project: %v", err)
	}
	ext, err := lib2.ExtensionDependencies(cfg, false, true, true)
	if err != nil {
		return fail("Could not refresh editor files for the migrated project: %v", err)
	}
	// B8R4-01: the refresh shares this command's warned map
	// (see warnOnce): ensureEditorFiles warns about a stale jar
	// through DepsCommand.warnOnce and refreshIDEFiles through
	// m.warnOnce, and both must dedup against the same set —
	// a fresh DepsCommand printed the identical warning again.
	deps := NewDepsCommand(fs2, m.lgr, lib2)
	if m.warned == nil {
		m.warned = make(map[string]bool)
	}
	deps.warned = m.warned
	if err := deps.ensureEditorFiles(provided, ext, editorAll); err != nil {
		return fail("Could not refresh editor files for the migrated project: %v", err)
	}
	if err := refreshIDEFiles(fs2, lib2, cfg, m.warnOnce); err != nil {
		return fail("Could not refresh editor files for the migrated project: %v", err)
	}
	return true
}

// lockInPlaceDest takes the build lock on destDir for an in-place
// migration (B3-L4): the migration rewrites the live project
// directory — aixfy.yml, sources, editor files — while a
// concurrent `aixfy build` on the same project reads exactly
// those files under its own lock, so an unlocked in-place migrate
// races the build the same way an unlocked sync used to (B2-L1).
// A fresh-directory migration writes a directory no build can be
// running in, so it stays unlocked. The lock is taken before any
// file is written and held for the whole migration, including the
// editor refresh (which never takes the lock itself, so there is
// no re-entrancy). It returns the unlock func, or false when the
// lock could not be taken (the error is already logged).
func (m *MigrateCommand) lockInPlaceDest(destDir string, inPlace bool) (func(), bool) {
	if !inPlace {
		return nil, true
	}
	fs2, err := services.NewFileService(destDir, m.lgr)
	if err != nil {
		m.lgr.Err(fmt.Sprintf("Could not open the migrated project directory: %v", err))
		return nil, false
	}
	unlock, err := acquireBuildLock(fs2)
	if err != nil {
		m.lgr.Err(err.Error())
		return nil, false
	}
	return unlock, true
}

// relOrAbs returns destDir relative to cwd when possible, otherwise
// the path itself: filepath.Rel fails cross-volume (e.g. different
// Windows drives) and the old code ignored that error, so the
// success banner printed an empty directory.
func relOrAbs(cwd, destDir string) string {
	if rel, err := filepath.Rel(cwd, destDir); err == nil && rel != "" {
		return rel
	}
	return destDir
}

// printMigrateBanner prints the success banner after a migration.
// The "cd into <dir>" step only makes sense when the migrated
// project is NOT the current directory: an in-place migration
// (relDir ".") used to print a pointless "cd into ." step, and
// the Fast path printed a dangling "2." with no "1.". The build
// step is numbered to follow the steps actually shown.
func printMigrateBanner(title, relDir string) {
	rule := color.New(color.FgHiBlack).Sprint(strings.Repeat("─", 56))
	fmt.Println()
	fmt.Println(rule)
	fmt.Println(color.GreenString("✓") + " " + color.New(color.Bold).Sprint(title))
	fmt.Printf("  %s%s\n", color.New(color.FgHiBlack).Sprint("Directory   "), color.BlueString(relDir))
	fmt.Println("  Next steps:")
	step := 1
	if relDir != "." && relDir != "" {
		fmt.Printf("    %d. %s into %s\n", step, color.YellowString("cd"), color.BlueString(relDir))
		step++
	}
	fmt.Printf("    %d. Run %s to build your migrated extension\n", step, color.YellowString("aixfy build"))
	fmt.Println(rule)
}

// editorFilesNote prints the banner footnote used when the migration
// succeeded but its editor files did not refresh.
func editorFilesNote() {
	fmt.Println("  ⚠ Editor files could not be fully refreshed — run `aixfy ide` in the new project.")
	fmt.Println()
}

// findMigrateYML resolves a Rush/Fast project argument — a
// directory or the config file itself — to the config path.
// Both rush.yml and rush.yaml (likewise fast) are accepted, in
// any capitalisation, matching what those tools read; a file
// merely ending in the name (myrush.yml) is not a config, and
// a directory holding both spellings is ambiguous and fails
// loudly instead of silently picking one.
func findMigrateYML(projectDir, base string) (string, error) {
	if strings.EqualFold(filepath.Base(projectDir), base+".yml") ||
		strings.EqualFold(filepath.Base(projectDir), base+".yaml") {
		if _, err := os.Stat(projectDir); err != nil {
			return "", fmt.Errorf("%s file not found in: %s", base+".yml", filepath.Dir(projectDir))
		}
		return projectDir, nil
	}
	entries, err := os.ReadDir(projectDir)
	if err != nil {
		return "", fmt.Errorf("%s file not found in: %s", base+".yml", projectDir)
	}
	var found []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(e.Name(), base+".yml") || strings.EqualFold(e.Name(), base+".yaml") {
			found = append(found, filepath.Join(projectDir, e.Name()))
		}
	}
	if len(found) == 0 {
		return "", fmt.Errorf("%s file not found in: %s", base+".yml", projectDir)
	}
	if len(found) > 1 {
		return "", fmt.Errorf("both %s and %s exist in %s — keep one config file", filepath.Base(found[0]), filepath.Base(found[1]), projectDir)
	}
	return found[0], nil
}

// RunRush migrates a Rush project to AIXFY
func (m *MigrateCommand) RunRush(projectDir string, inPlace bool, minSdkOverride int) int {
	if err := minSdkOverrideError(minSdkOverride); err != nil {
		m.lgr.Err(err.Error())
		return 1
	}
	rushYmlPath, err := findMigrateYML(projectDir, "rush")
	if err != nil {
		m.lgr.Err(err.Error())
		return 1
	}
	projectDir = filepath.Dir(rushYmlPath)

	// B3-L4: lock the live project before rewriting it.
	unlock, ok := m.lockInPlaceDest(projectDir, inPlace)
	if !ok {
		return 1
	}
	if unlock != nil {
		defer unlock()
	}

	m.lgr.StartTaskWhy("Migrate", "converting your Rush project to Aixfy")

	providedJars, providedSources := m.getProvidedDeps()

	destDir, err := utils.MigrateRush(rushYmlPath, inPlace, minSdkOverride, m.fs.Cwd, providedJars, providedSources)
	if err != nil {
		m.lgr.StopTask(false)
		m.lgr.Err(fmt.Sprintf("Migration failed: %v", err))
		return 1
	}

	editorOK := m.refreshMigratedEditorFiles(destDir)

	m.lgr.StopTask(true)

	relDir := relOrAbs(m.fs.Cwd, destDir)
	printMigrateBanner("Rush project migrated", relDir)
	if !editorOK {
		editorFilesNote()
	}

	return 0
}

// RunTemplate migrates a legacy extension template project to AIXFY
func (m *MigrateCommand) RunTemplate(buildXmlPath, extensionAixPath string, inPlace bool, minSdkOverride int) int {
	if err := minSdkOverrideError(minSdkOverride); err != nil {
		m.lgr.Err(err.Error())
		return 1
	}
	if _, err := os.Stat(buildXmlPath); err != nil {
		m.lgr.Err(fmt.Sprintf("build.xml file not found at: %s", buildXmlPath))
		return 1
	}
	if _, err := os.Stat(extensionAixPath); err != nil {
		m.lgr.Err(fmt.Sprintf("extension aix file not found at: %s", extensionAixPath))
		return 1
	}

	// B3-L4: lock the live project before rewriting it. In
	// place, the destination is the build.xml directory.
	unlock, ok := m.lockInPlaceDest(filepath.Dir(buildXmlPath), inPlace)
	if !ok {
		return 1
	}
	if unlock != nil {
		defer unlock()
	}

	m.lgr.StartTaskWhy("Migrate", "converting your legacy template project to Aixfy")

	providedJars, providedSources := m.getProvidedDeps()

	destDir, err := utils.MigrateTemplateLegacy(buildXmlPath, extensionAixPath, inPlace, minSdkOverride, m.fs.Cwd, providedJars, providedSources)
	if err != nil {
		m.lgr.StopTask(false)
		m.lgr.Err(fmt.Sprintf("Migration failed: %v", err))
		return 1
	}

	editorOK := m.refreshMigratedEditorFiles(destDir)

	m.lgr.StopTask(true)

	relDir := relOrAbs(m.fs.Cwd, destDir)
	printMigrateBanner("Template project migrated", relDir)
	if !editorOK {
		editorFilesNote()
	}

	return 0
}

// RunAI2 migrates an AI2 source-style project using target mappings
func (m *MigrateCommand) RunAI2(buildXmlPath, extensionAixPath string, inPlace bool, minSdkOverride int) int {
	if err := minSdkOverrideError(minSdkOverride); err != nil {
		m.lgr.Err(err.Error())
		return 1
	}
	if _, err := os.Stat(buildXmlPath); err != nil {
		m.lgr.Err(fmt.Sprintf("build.xml file not found at: %s", buildXmlPath))
		return 1
	}
	if _, err := os.Stat(extensionAixPath); err != nil {
		m.lgr.Err(fmt.Sprintf("extension aix file not found at: %s", extensionAixPath))
		return 1
	}

	// B3-L4: lock the live project before rewriting it. In
	// place, the destination is the build.xml directory.
	unlock, ok := m.lockInPlaceDest(filepath.Dir(buildXmlPath), inPlace)
	if !ok {
		return 1
	}
	if unlock != nil {
		defer unlock()
	}

	m.lgr.StartTaskWhy("Migrate", "converting your AI2 source project to Aixfy")

	providedJars, providedSources := m.getProvidedDeps()

	destDir, err := utils.MigrateTemplateAI2(buildXmlPath, extensionAixPath, inPlace, minSdkOverride, m.fs.Cwd, providedJars, providedSources)
	if err != nil {
		m.lgr.StopTask(false)
		m.lgr.Err(fmt.Sprintf("Migration failed: %v", err))
		return 1
	}

	editorOK := m.refreshMigratedEditorFiles(destDir)

	m.lgr.StopTask(true)

	relDir := relOrAbs(m.fs.Cwd, destDir)
	printMigrateBanner("AI2 source project migrated", relDir)
	if !editorOK {
		editorFilesNote()
	}

	return 0
}

// RunFast migrates a FAST-CLI project to AIXFY
func (m *MigrateCommand) RunFast(projectDir string, inPlace bool, minSdkOverride int) int {
	if err := minSdkOverrideError(minSdkOverride); err != nil {
		m.lgr.Err(err.Error())
		return 1
	}
	fastYmlPath, err := findMigrateYML(projectDir, "fast")
	if err != nil {
		m.lgr.Err(err.Error())
		return 1
	}
	projectDir = filepath.Dir(fastYmlPath)

	// B3-L4: lock the live project before rewriting it.
	unlock, ok := m.lockInPlaceDest(projectDir, inPlace)
	if !ok {
		return 1
	}
	if unlock != nil {
		defer unlock()
	}

	m.lgr.StartTaskWhy("Migrate", "converting your FAST-CLI project to Aixfy")

	providedJars, providedSources := m.getProvidedDeps()

	destDir, err := utils.MigrateFast(fastYmlPath, inPlace, minSdkOverride, m.fs.Cwd, providedJars, providedSources)
	if err != nil {
		m.lgr.StopTask(false)
		m.lgr.Err(fmt.Sprintf("Migration failed: %v", err))
		return 1
	}

	editorOK := m.refreshMigratedEditorFiles(destDir)

	m.lgr.StopTask(true)

	relDir := relOrAbs(m.fs.Cwd, destDir)
	printMigrateBanner("FAST project migrated", relDir)
	if !editorOK {
		editorFilesNote()
	}

	return 0
}
