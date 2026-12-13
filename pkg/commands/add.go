package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"aixfy/pkg/services"
)

// aixfy add scaffolds one more component inside an existing project.
//
// The build already handles several components in one project: the
// annotation processor emits one components.json entry per
// @SimpleObject class, the build infos list them all, and the .aix
// carries every component's blocks. What was missing was a way to
// create the second component — until now the only option was writing
// the file by hand. `aixfy add <Name>` writes the same starter
// template `aixfy create` uses, in the same package and language as
// the project's existing component, so the new component builds with
// no config change.
//
// Usage: run it inside the project directory:
//
//	aixfy add Helper

type AddCommand struct {
	fs  *services.FileService
	lgr *services.Logger
}

func NewAddCommand(fs *services.FileService, lgr *services.Logger) *AddCommand {
	return &AddCommand{fs: fs, lgr: lgr}
}

// iconNamePattern matches the iconName member of a scaffolded
// @DesignerComponent annotation, e.g. iconName = "myicon.png".
var iconNamePattern = regexp.MustCompile(`iconName\s*=\s*"([^"]+)"`)

// projectIconName returns the icon file name an added component
// should declare, or "" when the project has no usable icon.
//
// B8R9-01: a directory at assets/icon.png is not an icon — the
// stat must prove a regular file, or the build ships a dangling
// aiwebres/icon.png reference that `check` passes too.
// B8R9-02: the project icon may be named something else
// (myicon.png) — copy the name an existing component already
// declares, but only when that file really exists under assets/.
// A sibling naming an icon that is missing (or a directory) does
// not count, and only a plain file name under assets/ is accepted.
func (c *AddCommand) projectIconName() string {
	assetsDir := filepath.Join(c.fs.Cwd, "assets")
	if info, err := os.Stat(filepath.Join(assetsDir, "icon.png")); err == nil && info.Mode().IsRegular() {
		return "icon.png"
	}
	var found string
	srcDir := filepath.Join(c.fs.Cwd, "src")
	_ = filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if found != "" || err != nil || d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".java" && ext != ".kt" && ext != ".xtend" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		if !strings.Contains(string(data), "@DesignerComponent") &&
			!strings.Contains(string(data), "@Component") {
			return nil
		}
		m := iconNamePattern.FindSubmatch(data)
		if m == nil {
			return nil
		}
		name := string(m[1])
		if name == "" || filepath.Base(name) != name {
			return nil
		}
		if info, err := os.Stat(filepath.Join(assetsDir, name)); err == nil && info.Mode().IsRegular() {
			found = name
		}
		return nil
	})
	return found
}

// packageLine matches a package declaration with or without the
// trailing ';' — Kotlin package lines have none, so the old regex
// (which required ';') made `aixfy add` fail on every Kotlin project.
var packageLine = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)\s*;?`)

// findComponentPackage reads the package (and language) of the
// project's component source under src/. It is the package every new
// component in this project belongs to. The package is taken from the
// file carrying @DesignerComponent (or its short alias @Component) —
// not from the lexically-first source file, which may be a helper in
// a different package.
func (c *AddCommand) findComponentPackage() (string, string, error) {
	srcDir := filepath.Join(c.fs.Cwd, "src")
	var found, foundLang string
	var first, firstLang string
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".java" && ext != ".kt" && ext != ".xtend" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		m := packageLine.FindSubmatch(data)
		if m == nil {
			return nil
		}
		pkg := string(m[1])
		lang := "java"
		switch ext {
		case ".kt":
			lang = "kotlin"
		case ".xtend":
			// Xtend uses the same `package` declaration as
			// Java/Kotlin (no trailing ';', like Kotlin), so
			// the shared packageLine regex already matches.
			lang = "xtend"
		}
		if first == "" {
			first, firstLang = pkg, lang
		}
		if strings.Contains(string(data), "@DesignerComponent") ||
			strings.Contains(string(data), "@Component") {
			found, foundLang = pkg, lang
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if found != "" {
		return found, foundLang, nil
	}
	if first != "" {
		return first, firstLang, nil
	}
	return "", "", fmt.Errorf("no component source found under src/ — is this an aixfy project?")
}

func (c *AddCommand) Run(name string) int {
	// The config file is whatever --yml named, or the default
	// search (aixfy.yml/.yaml, either case) — not a hard-coded
	// aixfy.yml, which refused projects using the other names.
	if _, err := os.Stat(c.fs.ConfigFile()); err != nil {
		c.lgr.Err(fmt.Sprintf("No %s here — run `aixfy add` inside an extension project.", filepath.Base(c.fs.ConfigFile())))
		return 1
	}

	// B4-L8: take the build lock like every other project mutator
	// (build/test/clean/sync/ide/migrate). os.WriteFile below
	// truncates then writes, so a build compiling at that instant
	// could read the new source file half-written; the lock makes
	// a concurrent build fail loudly instead, as `ide` does.
	unlock, err := acquireBuildLock(c.fs)
	if err != nil {
		c.lgr.Err(err.Error())
		return 1
	}
	defer unlock()

	pascalName := toPascalCase(name)
	if pascalName == "" || !regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`).MatchString(pascalName) {
		c.lgr.Err(fmt.Sprintf("'%s' is not a valid component name — use letters and digits, starting with a letter.", name))
		return 1
	}

	pkg, lang, err := c.findComponentPackage()
	if err != nil {
		c.lgr.Err(err.Error())
		return 1
	}

	extPath := filepath.Join(c.fs.Cwd, "src")
	for _, p := range strings.Split(pkg, ".") {
		extPath = filepath.Join(extPath, p)
	}

	var fileName, content string
	switch lang {
	case "kotlin":
		fileName = pascalName + ".kt"
		content = getExtensionTempKt(pascalName, pkg)
	case "xtend":
		fileName = pascalName + ".xtend"
		content = getExtensionTempXtend(pascalName, pkg)
	default:
		fileName = pascalName + ".java"
		content = getExtensionTempJava(pascalName, pkg)
	}
	target := filepath.Join(extPath, fileName)
	if _, err := os.Stat(target); err == nil {
		c.lgr.Err(fmt.Sprintf("Component %s already exists.", pascalName))
		return 1
	}

	// B8R8-01 / B8R9-01 / B8R9-02: the templates always declare
	// iconName = "icon.png", but the project may have no icon
	// (B8R8-01), a directory at the icon path (B8R9-01), or an
	// icon under a different name (B8R9-02). Keep the template
	// member only for a real assets/icon.png; otherwise carry
	// the project's actual icon name when a sibling declares
	// one whose file exists, else strip the member like
	// `create` does — a declared icon with no file behind it
	// breaks the next build (or, for a directory, ships a
	// dangling reference no tool flags).
	switch icon := c.projectIconName(); {
	case icon == "icon.png":
		// Keep the template member as rendered.
	case icon != "":
		content = strings.Replace(content, `iconName = "icon.png"`, `iconName = "`+icon+`"`, 1)
	default:
		content = stripScaffoldIconName(content)
	}

	if err := os.MkdirAll(extPath, 0755); err != nil {
		c.lgr.Err(err.Error())
		return 1
	}
	if err := os.WriteFile(target, []byte(content), 0644); err != nil {
		c.lgr.Err(err.Error())
		return 1
	}

	c.lgr.Info(fmt.Sprintf("Added component %s (%s) to %s.", pascalName, lang, target))
	c.lgr.Info("Run `aixfy build` — the new component ships in the same .aix, no config change needed.")
	return 0
}
