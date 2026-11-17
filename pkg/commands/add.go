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

var packageLine = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)\s*;`)

// findComponentPackage reads the package (and language) of the first
// component source under src/. It is the package every new component
// in this project belongs to.
func (c *AddCommand) findComponentPackage() (string, string, error) {
	srcDir := filepath.Join(c.fs.Cwd, "src")
	var found string
	var lang string
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || found != "" {
			return err
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".java" && ext != ".kt" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if m := packageLine.FindSubmatch(data); m != nil {
			found = string(m[1])
			if ext == ".kt" {
				lang = "kotlin"
			} else {
				lang = "java"
			}
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if found == "" {
		return "", "", fmt.Errorf("no component source found under src/ — is this an aixfy project?")
	}
	return found, lang, nil
}

func (c *AddCommand) Run(name string) int {
	if _, err := os.Stat(filepath.Join(c.fs.Cwd, "aixfy.yml")); err != nil {
		c.lgr.Err("No aixfy.yml here — run `aixfy add` inside an extension project.")
		return 1
	}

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
	if lang == "kotlin" {
		fileName = pascalName + ".kt"
		content = getExtensionTempKt(pascalName, pkg)
	} else {
		fileName = pascalName + ".java"
		content = getExtensionTempJava(pascalName, pkg)
	}
	target := filepath.Join(extPath, fileName)
	if _, err := os.Stat(target); err == nil {
		c.lgr.Err(fmt.Sprintf("Component %s already exists.", pascalName))
		return 1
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
