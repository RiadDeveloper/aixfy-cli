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
	if _, err := os.Stat(filepath.Join(c.fs.Cwd, "aixfy.yml")); err != nil {
		c.lgr.Err("No aixfy.yml here — run `aixfy add` inside an extension project.")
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

	// B8R8-01: the templates always declare iconName = "icon.png",
	// but the project may have no assets/icon.png — `create` ships
	// icon-less projects exactly like that (B8R5-02), and an added
	// component declaring the missing icon breaks the next build.
	// Apply the same strip `create` uses, against the *project's*
	// icon (the home icon is irrelevant here — the project already
	// exists); with a real assets/icon.png the member is kept.
	if _, err := os.Stat(filepath.Join(c.fs.Cwd, "assets", "icon.png")); err != nil {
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
