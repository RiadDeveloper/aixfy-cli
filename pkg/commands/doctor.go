package commands

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

	"github.com/fatih/color"
)

// DoctorCommand checks the machine and the Aixfy install for everything a
// build needs, and tells the developer exactly what is broken and how to
// fix it — the same idea as `flutter doctor` or `brew doctor`.
type DoctorCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
}

func NewDoctorCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *DoctorCommand {
	return &DoctorCommand{fs: fs, lgr: lgr, lib: lib}
}

type doctorCheck struct {
	name   string
	status string // "ok", "warn", "fail"
	detail string
	fix    string
}

func (d *DoctorCommand) Run() int {
	d.lgr.Log("")
	d.lgr.Log(color.CyanString("🩺 AIXFY Doctor — checking your setup"))
	d.lgr.Log("")

	checks := []doctorCheck{
		d.checkJava(),
	}
	checks = append(checks, d.checkToolJars()...)
	checks = append(checks, d.checkConfig())
	checks = append(checks, d.checkEditorFiles())
	checks = append(checks, d.checkGitLFS())
	checks = append(checks, d.checkNetwork())
	checks = append(checks, d.checkWritable())

	fails, warns := 0, 0
	for _, c := range checks {
		switch c.status {
		case "ok":
			d.lgr.Log("  " + color.GreenString("✓ ") + c.name + detailSuffix(c.detail))
		case "warn":
			warns++
			d.lgr.Log("  " + color.YellowString("⚠ ") + c.name + detailSuffix(c.detail))
			if c.fix != "" {
				d.lgr.Log("      " + color.New(color.FgHiBlack).Sprint("Fix: ") + c.fix)
			}
		case "fail":
			fails++
			d.lgr.Log("  " + color.RedString("✗ ") + c.name + detailSuffix(c.detail))
			if c.fix != "" {
				d.lgr.Log("      " + color.New(color.FgHiBlack).Sprint("Fix: ") + c.fix)
			}
		}
	}

	d.lgr.Log("")
	if fails == 0 && warns == 0 {
		d.lgr.Log(color.GreenString("  All checks passed — you're good to build. 🎉"))
		return 0
	}
	if fails > 0 {
		d.lgr.Log(fmt.Sprintf("  %d problem(s) found. Fix them above, then run `aixfy doctor` again.", fails))
		return 1
	}
	d.lgr.Log(fmt.Sprintf("  %d warning(s) — builds may still work, but check the notes above.", warns))
	return 0
}

func detailSuffix(detail string) string {
	if detail == "" {
		return ""
	}
	return " — " + detail
}

var javacVersionRe = regexp.MustCompile(`javac (\d+)`)

// checkJava requires javac (JDK 11+; 17+ recommended) from the JDK the
// build actually uses: a project's `java_home` wins over PATH, so
// doctor checks that JDK's javac when one is configured instead of
// passing on PATH while the build fails (or vice versa).
//
// (There is no Go check: building an extension never invokes Go — the
// old "Go >= 1.26" requirement failed users who only ever run the
// prebuilt binary.)
func (d *DoctorCommand) checkJava() doctorCheck {
	name := "JDK (javac)"
	javacPath := ""
	if cfgFile := d.fs.ConfigFile(); cfgFile != "" {
		if cfg, err := config.LoadConfig(cfgFile); err == nil && cfg.JavaHome != "" {
			d.fs.SetJavaHome(cfg.JavaHome)
			jh, err := d.fs.JavaHomeDir()
			if err != nil {
				return doctorCheck{"JDK (java_home)", "fail", err.Error(), "Point java_home at a real JDK directory, or remove it to use the system JDK."}
			}
			name = "JDK (java_home)"
			javacPath = filepath.Join(jh, "bin", "javac")
			if runtime.GOOS == "windows" {
				javacPath += ".exe"
			}
		}
	}
	if javacPath == "" {
		path, err := exec.LookPath("javac")
		if err != nil {
			return doctorCheck{name, "fail", "not found on PATH", "Install a JDK 17+ (Temurin: https://adoptium.net/) and make sure `javac` is on PATH."}
		}
		javacPath = path
	}
	// javac prints its version to stderr.
	out, err := exec.Command(javacPath, "-version").CombinedOutput()
	if err != nil {
		return doctorCheck{name, "fail", "could not run `" + javacPath + " -version`", "Reinstall a JDK 17+."}
	}
	m := javacVersionRe.FindStringSubmatch(string(out))
	if m == nil {
		return doctorCheck{name, "warn", "could not parse version: " + strings.TrimSpace(string(out)), ""}
	}
	major, _ := strconv.Atoi(m[1])
	ver := "javac " + m[1]
	if major < 11 {
		return doctorCheck{name, "fail", ver + " (need JDK 11 or newer)", "Install a JDK 17+ (Temurin: https://adoptium.net/)."}
	}
	if major < 17 {
		return doctorCheck{name, "warn", ver + " (17+ recommended)", "JDK 17+ is recommended — some tools need it."}
	}
	javaExe := filepath.Join(filepath.Dir(filepath.Dir(javacPath)), "bin", "java")
	if runtime.GOOS == "windows" {
		javaExe += ".exe"
	}
	if _, err := os.Stat(javaExe); err != nil {
		return doctorCheck{name, "warn", ver + " but `java` is missing", "Your JDK install looks incomplete — reinstall it."}
	}
	return doctorCheck{name, "ok", ver, ""}
}

// checkToolJars verifies every bundled jar the build pipeline needs: it
// must exist and be a real jar (not a Git LFS pointer or a broken file).
func (d *DoctorCommand) checkToolJars() []doctorCheck {
	type jarCheck struct {
		name    string
		resolve func() (string, error)
		fix     string
	}
	jars := []jarCheck{
		{"Annotation processor jar", d.lib.ProcessorJar, "Rebuild it: ./package.sh (or restore lib/tools/aixfy-processor.jar from git)."},
		{"Desugar jar", d.lib.DesugarJar, "Rebuild it: ./package.sh (or restore lib/tools/aixfy-desugar.jar from git)."},
		{"Relocator jar", d.lib.RelocatorJar, "Rebuild it: cd aixfy-relocator && ./gradlew copyRelocatorJar (or restore lib/tools/aixfy-relocator.jar from git)."},
		{"R8/D8 jar", d.lib.R8Jar, "Restore lib/tools/d8.jar from git."},
		{"Jetifier jar", d.lib.JetifierJar, "Restore lib/tools/jetifier.jar from git."},
		{"AixfyC Kotlin compiler jar", d.lib.AixfycJar, "Rebuild it: ./package.sh (or restore lib/kotlin-compiler/ from git)."},
		{"Android runtime jar", d.lib.AndroidJarPath, "Restore lib/ from git."},
	}

	var checks []doctorCheck
	for _, j := range jars {
		path, err := j.resolve()
		if err != nil {
			checks = append(checks, doctorCheck{j.name, "fail", "missing: " + err.Error(), j.fix})
			continue
		}
		checks = append(checks, d.checkJarFile(j.name, path, j.fix))
	}

	// ProGuard ships as several jars in lib/proguard/.
	if pgJars, err := d.lib.PgJars(); err != nil || len(pgJars) == 0 {
		checks = append(checks, doctorCheck{"ProGuard jars", "fail", "none found", "Restore lib/proguard/ from git."})
	} else {
		bad := false
		for _, p := range pgJars {
			if !isValidJarFile(p) {
				checks = append(checks, doctorCheck{"ProGuard jars", "fail", filepath.Base(p) + " is not a valid jar", "Restore lib/proguard/ from git."})
				bad = true
				break
			}
		}
		if !bad {
			checks = append(checks, doctorCheck{"ProGuard jars", "ok", fmt.Sprintf("%d jar(s)", len(pgJars)), ""})
		}
	}

	// Gradle launcher jar: the one file that is a Git LFS pointer in a
	// fresh clone. Maven covers sync without it, so this is a
	// warning, not a failure.
	if gradleJar, err := d.fs.ResolveFilePath("tools", "aixfy-gradle-9.9.1.jar"); err != nil {
		checks = append(checks, doctorCheck{"Gradle launcher jar", "warn", "not found", "Run `git lfs pull` to download it, or keep using Maven (the default fallback)."})
	} else if isLFSpointerFile(gradleJar) {
		checks = append(checks, doctorCheck{"Gradle launcher jar", "warn", "is a Git LFS pointer, not the real jar", "Run `git lfs pull` to download it, or keep using Maven (the default fallback)."})
	} else if !isValidJarFile(gradleJar) {
		checks = append(checks, doctorCheck{"Gradle launcher jar", "warn", "is not a valid jar file", "Run `git lfs pull` to re-download it."})
	} else {
		checks = append(checks, doctorCheck{"Gradle launcher jar", "ok", "140 MB launcher present", ""})
	}

	return checks
}

func (d *DoctorCommand) checkJarFile(name, path, fix string) doctorCheck {
	if isLFSpointerFile(path) {
		return doctorCheck{name, "fail", filepath.Base(path) + " is a Git LFS pointer, not the real jar", "Run `git lfs pull` to download it."}
	}
	if !isValidJarFile(path) {
		return doctorCheck{name, "fail", filepath.Base(path) + " is not a valid jar file", fix}
	}
	info, err := os.Stat(path)
	size := ""
	if err == nil {
		size = fmt.Sprintf(" (%.1f KB)", float64(info.Size())/1024)
	}
	return doctorCheck{name, "ok", filepath.Base(path) + size, ""}
}

// checkConfig validates the project config when run inside a project.
func (d *DoctorCommand) checkConfig() doctorCheck {
	cfgFile := d.fs.ConfigFile()
	if _, err := os.Stat(cfgFile); os.IsNotExist(err) {
		return doctorCheck{"Project config (aixfy.yml)", "ok", "no aixfy.yml here — toolchain checks only", ""}
	}
	cfg, err := config.LoadConfig(cfgFile)
	if err != nil {
		return doctorCheck{"Project config (aixfy.yml)", "fail", "cannot parse: " + err.Error(), "Fix the YAML syntax in aixfy.yml."}
	}
	detail := "valid"
	if cfg.Version != "" {
		detail = "valid (version " + cfg.Version + ")"
	}
	return doctorCheck{"Project config (aixfy.yml)", "ok", detail, ""}
}

// checkEditorFiles verifies the editor files in the current project dir
// still point at jars that exist on disk. It stays quiet (ok) when the
// project has no editor files at all — those are optional. No network,
// no builds, no dependency resolution.
func (d *DoctorCommand) checkEditorFiles() doctorCheck {
	name := "Editor files (.idea, .classpath, .vscode)"

	files := 0
	settingsPath := filepath.Join(d.fs.Cwd, ".vscode", "settings.json")
	if _, err := os.Stat(settingsPath); err == nil {
		files++
	}
	classpathPath := filepath.Join(d.fs.Cwd, ".classpath")
	if _, err := os.Stat(classpathPath); err == nil {
		files++
	}
	libsDir := filepath.Join(d.fs.Cwd, ".idea", "libraries")
	libFiles, _ := filepath.Glob(filepath.Join(libsDir, "*.xml"))
	files += len(libFiles)

	if files == 0 {
		return doctorCheck{name, "ok", "", ""}
	}

	var missing []string
	if data, err := os.ReadFile(settingsPath); err == nil {
		missing = append(missing, d.missingVSCodeLibs(data)...)
	}
	missing = append(missing, d.missingEclipseLibs(classpathPath)...)
	for _, f := range libFiles {
		missing = append(missing, d.missingIdeaLibs(f)...)
	}

	if len(missing) == 0 {
		return doctorCheck{name, "ok", fmt.Sprintf("%d file(s) checked, all paths exist", files), ""}
	}
	shown := missing
	if len(shown) > 3 {
		shown = shown[:3]
	}
	detail := fmt.Sprintf("%d stale path(s): %s", len(missing), strings.Join(shown, ", "))
	if len(missing) > 3 {
		detail += fmt.Sprintf(" (+%d more)", len(missing)-3)
	}
	return doctorCheck{name, "warn", detail, "Run `aixfy ide` to regenerate the editor files."}
}

// missingVSCodeLibs returns the entries in
// java.project.referencedLibraries.include that do not exist on disk.
// Glob entries count as missing when they match nothing. Unparseable
// settings are skipped, not reported.
func (d *DoctorCommand) missingVSCodeLibs(data []byte) []string {
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil
	}
	var includes []any
	switch libs := settings["java.project.referencedLibraries"].(type) {
	case map[string]any:
		includes, _ = libs["include"].([]any)
	case []any:
		includes = libs
	}
	var missing []string
	for _, inc := range includes {
		p, ok := inc.(string)
		if !ok || p == "" {
			continue
		}
		p = strings.ReplaceAll(p, "${workspaceFolder}", d.fs.Cwd)
		if strings.ContainsAny(p, "*?[") {
			matches, _ := filepath.Glob(p)
			if len(matches) == 0 {
				missing = append(missing, p)
			}
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(d.fs.Cwd, p)
		}
		if _, err := os.Stat(p); err != nil {
			missing = append(missing, p)
		}
	}
	return missing
}

// missingEclipseLibs returns the kind="lib" paths in .classpath that do
// not exist on disk. A missing .classpath is not an error — the project
// simply has no Eclipse files.
func (d *DoctorCommand) missingEclipseLibs(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var missing []string
	dec := xml.NewDecoder(f)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "classpathentry" {
			continue
		}
		kind, p := "", ""
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "kind":
				kind = a.Value
			case "path":
				p = a.Value
			}
		}
		if kind != "lib" || p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(d.fs.Cwd, p)
		}
		if _, err := os.Stat(p); err != nil {
			missing = append(missing, p)
		}
	}
	return missing
}

// missingIdeaLibs returns the jar:// root paths in one
// .idea/libraries/*.xml file that do not exist on disk.
func (d *DoctorCommand) missingIdeaLibs(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var missing []string
	dec := xml.NewDecoder(f)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "root" {
			continue
		}
		for _, a := range se.Attr {
			if a.Name.Local != "url" || !strings.HasPrefix(a.Value, "jar://") {
				continue
			}
			p := strings.TrimPrefix(a.Value, "jar://")
			if i := strings.Index(p, "!/"); i >= 0 {
				p = p[:i]
			}
			p = strings.ReplaceAll(p, "$PROJECT_DIR$", d.fs.Cwd)
			if _, err := os.Stat(p); err != nil {
				missing = append(missing, p)
			}
		}
	}
	return missing
}

// checkGitLFS only matters when a jar is an LFS pointer, but it is cheap to
// report up front so the fix is obvious.
func (d *DoctorCommand) checkGitLFS() doctorCheck {
	if _, err := exec.LookPath("git"); err != nil {
		return doctorCheck{"Git", "warn", "not found on PATH", "Install Git to use `git lfs pull` for the Gradle launcher jar."}
	}
	if _, err := exec.LookPath("git-lfs"); err != nil {
		if err := exec.Command("git", "lfs", "version").Run(); err != nil {
			return doctorCheck{"Git LFS", "warn", "not installed", "Install Git LFS (https://git-lfs.com/) so `git lfs pull` can download the Gradle launcher jar."}
		}
	}
	return doctorCheck{"Git LFS", "ok", "installed", ""}
}

// checkNetwork probes the two hosts a build needs. Offline is not fatal —
// cached dependencies still build — so this is a warning at most.
func (d *DoctorCommand) checkNetwork() doctorCheck {
	client := &http.Client{Timeout: 5 * time.Second}
	mavenOK := urlReachable(client, "https://repo.maven.apache.org/maven2/")
	githubOK := urlReachable(client, "https://api.github.com/")
	switch {
	case mavenOK && githubOK:
		return doctorCheck{"Network (Maven Central, GitHub)", "ok", "reachable", ""}
	case !mavenOK && !githubOK:
		return doctorCheck{"Network (Maven Central, GitHub)", "warn", "unreachable", "Dependency sync and `aixfy upgrade` need network. Builds with cached dependencies still work."}
	case !mavenOK:
		return doctorCheck{"Network (Maven Central, GitHub)", "warn", "Maven Central unreachable", "Dependency sync needs Maven Central. Builds with cached dependencies still work."}
	default:
		return doctorCheck{"Network (Maven Central, GitHub)", "warn", "GitHub unreachable", "`aixfy upgrade` needs GitHub. Builds still work."}
	}
}

func urlReachable(client *http.Client, url string) bool {
	resp, err := client.Head(url)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 500
}

// checkWritable makes sure the current directory can hold build output.
func (d *DoctorCommand) checkWritable() doctorCheck {
	tmp, err := os.CreateTemp(d.fs.Cwd, ".aixfy-doctor-*")
	if err != nil {
		return doctorCheck{"Working directory writable", "fail", "cannot create files here: " + err.Error(), "Check the folder permissions."}
	}
	tmp.Close()
	os.Remove(tmp.Name())
	return doctorCheck{"Working directory writable", "ok", "", ""}
}
