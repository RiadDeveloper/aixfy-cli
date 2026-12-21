package commands

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The bundled default icon, embedded so the substitution works
// on every install — the release bundle/tools zip never shipped
// icon.png at the install root (found 2026-12-21), so reading
// AIXFY_HOME/icon.png alone would fail on a fresh phone install.
//
//go:embed default_icon.png
var defaultIconPNG []byte

// Missing-icon preflight (phone log 2026-12-21): a project whose
// @DesignerComponent names an icon that is not in assets/ used to
// download every library first, then die in Compile when the
// annotation processor tried to copy the icon into aiwebres/
// (FileNotFoundException: "The source file doesn't exist").
// A missing icon must never cost that download, and however the
// project is built it should still build: when the named icon is
// a plain .png under assets/ and Aixfy's bundled default icon is
// available, the default is placed at assets/<icon> with a loud
// warning and the build proceeds — components.json then points
// at a real aiwebres/<icon> file, exactly as with a project icon.
// Anything else (non-png icon, no default icon available) fails
// here, in Prepare, before any download, naming the file and
// what to do. Declared `assets:` entries are already validated
// up front by ValidateAssets in the same block.

var extensionIconPattern = regexp.MustCompile(`@Extension\s*\([^)]*?\bicon\s*=\s*"([^"]+)"`)

// declaredIcons returns the distinct icon names the project's
// sources declare via iconName = "..." (@DesignerComponent) or
// @Extension(icon = "..."), in first-seen order.
func declaredIcons(projectDir string) []string {
	seen := map[string]bool{}
	var icons []string
	srcDir := filepath.Join(projectDir, "src")
	_ = filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".java", ".kt", ".xtend":
		default:
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		for _, re := range []*regexp.Regexp{iconNamePattern, extensionIconPattern} {
			for _, m := range re.FindAllSubmatch(data, -1) {
				name := strings.TrimSpace(string(m[1]))
				if name != "" && !seen[name] {
					seen[name] = true
					icons = append(icons, name)
				}
			}
		}
		return nil
	})
	return icons
}

// ensureDeclaredIcons makes every declared icon exist under
// assets/ before the build downloads anything, substituting the
// bundled default icon (warned) for a missing .png. warn may be
// nil. A returned error is a fail-fast Prepare error.
func (bc *BuildCommand) ensureDeclaredIcons(warn func(string)) error {
	assetsDir := filepath.Join(bc.fs.Cwd, "assets")
	for _, icon := range declaredIcons(bc.fs.Cwd) {
		if strings.HasPrefix(icon, "http://") || strings.HasPrefix(icon, "https://") {
			continue // URL icon: processor emits it as-is
		}
		// Absolute or escaping paths are the processor's loud
		// error to give; do not substitute over them here.
		clean := filepath.Clean(filepath.FromSlash(icon))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			continue
		}
		dest := filepath.Join(assetsDir, clean)
		if info, err := os.Stat(dest); err == nil && info.Mode().IsRegular() {
			continue
		}
		if !strings.EqualFold(filepath.Ext(clean), ".png") {
			return fmt.Errorf("icon %q declared in your component is missing from assets/ — put the file at assets/%s, or change iconName to an icon that exists", icon, filepath.ToSlash(clean))
		}
		// Prefer a user-placed default at the install root,
		// else the embedded one.
		data, err := os.ReadFile(filepath.Join(bc.fs.AIXFYHomeDir, "icon.png"))
		if err != nil || len(data) == 0 {
			data = defaultIconPNG
		}
		if len(data) == 0 {
			return fmt.Errorf("icon %q declared in your component is missing from assets/ — put an icon at assets/%s, or change iconName to an icon that exists", icon, filepath.ToSlash(clean))
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return fmt.Errorf("icon %q is missing from assets/ and the default icon could not be placed there: %w", icon, err)
		}
		if err := os.WriteFile(dest, data, 0644); err != nil {
			return fmt.Errorf("icon %q is missing from assets/ and the default icon could not be placed there: %w", icon, err)
		}
		if warn != nil {
			warn(fmt.Sprintf("icon %q was missing from assets/ — Aixfy's default icon was placed at assets/%s so the build can finish; replace it with your own icon when ready", icon, filepath.ToSlash(clean)))
		}
	}
	return nil
}
