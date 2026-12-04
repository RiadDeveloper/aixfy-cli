// Version-bump guard: after a build, diff the new build's blocks
// against the previous .aix and warn LOUDLY when blocks changed but
// the component version did not bump. A warning only — never a build
// failure.
//
// Why this matters (grounded in MIT's own code, appinventor-sources):
// the Designer upgrades a component in an old project only when the
// version in the new components.json is HIGHER than the $Version the
// project stored for it (YoungAndroidFormUpgrader.upgradeFile: it
// reads "$Version" from the project's component properties and
// compares it against the system component version from the
// component database — "when a component changes, increment the
// component's version"). So a developer who adds a block without
// bumping @DesignerComponent(version) ships an .aix whose new block
// never appears in any old project: the stored version equals the
// new one, no upgrade runs, and the block silently does not exist
// there.
//
// Source of truth: the per-component "version" in components.json,
// which the annotation processor writes from @DesignerComponent
// (version) (emit/Docs.kt: .put("version", ext.version.toString())).
// The "versionName" in the same file is the aixfy.yml package
// version (Docs.kt: ext.versionName.ifBlank { yaml.version }) — it
// is NOT what the Designer upgrades on, so the guard never reads
// it, and neither does it read cfg.Version. The version is a JSON
// string in real builds ("version": "1"), a number in hand-written
// files — both parse.
//
// A "block change" is a change to a block's signature, per component
// type: methods by name + parameter (name:type) list + return type,
// events by name + parameters, block properties by name + type +
// read/write mode. Description or deprecation-only edits are NOT
// block changes — they do not hide or show blocks in old projects.
// Designer-only properties ("properties" in components.json) are
// not blocks either and are out of scope.
//
// Comparison baseline: the previous .aix, snapshotted BEFORE the
// build overwrites it (assemble() replaces the file in place), in
// this order: --against <path> when given, else the .aix recorded
// in .AIXFY/build/last-build.json, else the newest .aix in out/.
// No previous .aix means nothing to compare — the guard stays
// silent, including on a first build. A brand-new component has no
// previous version to bump, so it is an informational note, not a
// warning; a removed component warns, because old projects using
// it break. A version bump with no block changes is a one-line
// informational note. Everything is per component type, so a
// multi-component extension is guarded component by component.
package commands

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"aixfy/pkg/buildstate"
)

// guardBlockChange is one added, removed or signature-changed block
// inside a single component. Kind is "method", "event" or
// "property"; Change is "added", "removed" or "changed". Old and New
// hold the canonical signatures, for "changed" only.
type guardBlockChange struct {
	Kind   string
	Name   string
	Change string
	Old    string
	New    string
}

// guardComponentDiff is the comparison of one component type between
// the previous .aix and the new build. Bumped means the new version
// compares higher than the old one; Added means the component did
// not exist before (no version to bump), Removed means it is gone.
type guardComponentDiff struct {
	Name        string
	Type        string
	OldVersion  string
	NewVersion  string
	OldCategory string
	NewCategory string
	Added       bool
	Removed     bool
	Renamed     bool
	OldName     string
	Bumped      bool
	Blocks      []guardBlockChange
}

// parseGuardComponents parses a components.json document the way
// MIT's ComponentServiceImpl.readComponents does — one object {...}
// or an array [...] of them — and returns the descriptors as maps.
// Numbers stay literal (UseNumber, like incrementComponentVersions):
// a plain Unmarshal turns every JSON number into a float64, so a
// version "1.10" would collapse into "1.1" and compare wrong.
func parseGuardComponents(data []byte, fileName string) ([]map[string]interface{}, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%s is empty — not a valid component descriptor file", fileName)
	}
	if trimmed[0] != '{' && trimmed[0] != '[' {
		return nil, fmt.Errorf("%s is not a valid component descriptor file — MIT expects one JSON object {...} or an array [...] of them", fileName)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var arr []map[string]interface{}
	if trimmed[0] == '{' {
		var obj map[string]interface{}
		if err := dec.Decode(&obj); err != nil {
			return nil, fmt.Errorf("%s does not parse as JSON: %v", fileName, err)
		}
		arr = []map[string]interface{}{obj}
	} else {
		if err := dec.Decode(&arr); err != nil {
			return nil, fmt.Errorf("%s does not parse as JSON: %v", fileName, err)
		}
	}
	if len(arr) == 0 {
		return nil, fmt.Errorf("%s holds no component descriptors", fileName)
	}
	return arr, nil
}

// readGuardComponentsFromAix reads components.json (or the legacy
// component.json) out of a built .aix. The file lives at
// <package>/components.json — the package directory varies, so the
// entry is found by basename, and more than one match is an error
// instead of a silent pick.
func readGuardComponentsFromAix(path string) ([]map[string]interface{}, error) {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %v", path, err)
	}
	defer r.Close()
	var match *zip.File
	for _, f := range r.File {
		base := filepath.Base(f.Name)
		if base != "components.json" && base != "component.json" {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("%s holds more than one component descriptor (%s and %s) — cannot tell which one the Designer would read", path, match.Name, f.Name)
		}
		match = f
	}
	if match == nil {
		return nil, fmt.Errorf("%s holds no components.json — nothing to compare the new build against", path)
	}
	rc, err := match.Open()
	if err != nil {
		return nil, fmt.Errorf("cannot read %s from %s: %v", match.Name, path, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s from %s: %v", match.Name, path, err)
	}
	return parseGuardComponents(data, match.Name)
}

// readGuardComponentsFile reads a plain components.json file (the
// fresh build's, under .AIXFY/build/raw/).
func readGuardComponentsFile(path string) ([]map[string]interface{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %v", path, err)
	}
	return parseGuardComponents(data, path)
}

// guardVersionString renders a components.json "version" value as
// the literal the file carries: a JSON string as-is, a JSON number
// as its literal ("1", "1.10"), anything else via fmt.Sprint.
// Missing or null is "" (displayed as "(unknown)", compared as 0).
func guardVersionString(v interface{}) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(val)
	case json.Number:
		return val.String()
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return fmt.Sprint(val)
	}
}

// guardVersionDisplay is what a version looks like in a message:
// the literal, or "(unknown)" when the file carried none.
func guardVersionDisplay(v string) string {
	if v == "" {
		return "(unknown)"
	}
	return v
}

// guardCategoryDisplay renders a categoryString for the diff: a
// missing key prints as "(missing)" so it is never silently read
// as EXTENSION.
func guardCategoryDisplay(cat string) string {
	if cat == "" {
		return "(missing)"
	}
	return cat
}

// compareGuardVersions orders two version literals the way a
// developer means them: dotted segments compared numerically when
// both sides are numbers ("1.10" > "1.9", "2" > "1.10"), lexically
// otherwise, a missing segment counting as 0 ("1" == "1.0").
// Returns -1, 0 or 1.
func compareGuardVersions(a, b string) int {
	as := strings.Split(strings.TrimSpace(a), ".")
	bs := strings.Split(strings.TrimSpace(b), ".")
	if a == "" {
		as = []string{"0"}
	}
	if b == "" {
		bs = []string{"0"}
	}
	for i := 0; i < len(as) || i < len(bs); i++ {
		var av, bv string
		if i < len(as) {
			av = as[i]
		} else {
			av = "0"
		}
		if i < len(bs) {
			bv = bs[i]
		} else {
			bv = "0"
		}
		ai, aErr := strconv.Atoi(av)
		bi, bErr := strconv.Atoi(bv)
		if aErr == nil && bErr == nil {
			if ai != bi {
				if ai < bi {
					return -1
				}
				return 1
			}
			continue
		}
		if c := strings.Compare(av, bv); c != 0 {
			return c
		}
	}
	return 0
}

// guardSuggestedVersion names the version a developer should bump
// to: one higher than the old one when it is a plain integer,
// otherwise just "a higher version" — the guard never guesses a
// dotted next version.
func guardSuggestedVersion(old string) string {
	if n, err := strconv.Atoi(strings.TrimSpace(old)); err == nil {
		return strconv.Itoa(n + 1)
	}
	return "a higher version"
}

// guardBlockSignatures reduces one component descriptor to its
// block surface: kind + name -> canonical signature. Methods carry
// their parameter (name:type) list and return type ("void" when the
// file has none); events carry their parameters; block properties
// carry their type and read/write mode. Descriptions, deprecation
// flags and designer-only properties are deliberately left out —
// they do not hide or show blocks in old projects.
func guardBlockSignatures(comp map[string]interface{}) map[string]string {
	out := make(map[string]string)
	params := func(block map[string]interface{}) string {
		raw, _ := block["params"].([]interface{})
		parts := make([]string, 0, len(raw))
		for _, p := range raw {
			pm, ok := p.(map[string]interface{})
			if !ok {
				continue
			}
			name, _ := pm["name"].(string)
			typ, _ := pm["type"].(string)
			parts = append(parts, name+": "+typ)
		}
		return strings.Join(parts, ", ")
	}
	for _, m := range guardBlockList(comp, "methods") {
		name, _ := m["name"].(string)
		if name == "" {
			continue
		}
		ret, _ := m["returnType"].(string)
		if ret == "" {
			ret = "void"
		}
		out["method:"+name] = fmt.Sprintf("%s(%s): %s", name, params(m), ret)
	}
	for _, e := range guardBlockList(comp, "events") {
		name, _ := e["name"].(string)
		if name == "" {
			continue
		}
		out["event:"+name] = fmt.Sprintf("%s(%s)", name, params(e))
	}
	for _, p := range guardBlockList(comp, "blockProperties") {
		name, _ := p["name"].(string)
		if name == "" {
			continue
		}
		typ, _ := p["type"].(string)
		rw, _ := p["rw"].(string)
		sig := fmt.Sprintf("%s: %s", name, typ)
		if rw != "" {
			sig += " (" + rw + ")"
		}
		out["property:"+name] = sig
	}
	return out
}

// guardBlockList pulls one block array ("methods", "events" or
// "blockProperties") out of a descriptor, tolerating a missing or
// mistyped entry as an empty list.
func guardBlockList(comp map[string]interface{}, key string) []map[string]interface{} {
	raw, _ := comp[key].([]interface{})
	out := make([]map[string]interface{}, 0, len(raw))
	for _, b := range raw {
		if bm, ok := b.(map[string]interface{}); ok {
			out = append(out, bm)
		}
	}
	return out
}

// diffGuardComponents diffs the previous .aix's descriptors against
// the new build's, keyed by component type (the fully-qualified
// class — the identity MIT upgrades on). The returned diffs are in
// components.json order, old components first for removals, then
// new ones; each component's block changes are sorted by kind
// (method, event, property) then name, so the warning reads the
// same every time regardless of block order in the file.
func diffGuardComponents(old, new []map[string]interface{}) []guardComponentDiff {
	byType := func(comps []map[string]interface{}) map[string]map[string]interface{} {
		m := make(map[string]map[string]interface{}, len(comps))
		for _, c := range comps {
			typ, _ := c["type"].(string)
			if typ == "" {
				continue
			}
			if _, dup := m[typ]; !dup {
				m[typ] = c
			}
		}
		return m
	}
	oldByType, newByType := byType(old), byType(new)

	diffBlocks := func(oldComp, newComp map[string]interface{}) []guardBlockChange {
		oldSigs, newSigs := guardBlockSignatures(oldComp), guardBlockSignatures(newComp)
		var changes []guardBlockChange
		for key, oldSig := range oldSigs {
			kind, name := guardSplitKey(key)
			newSig, ok := newSigs[key]
			switch {
			case !ok:
				changes = append(changes, guardBlockChange{Kind: kind, Name: name, Change: "removed", Old: oldSig})
			case newSig != oldSig:
				changes = append(changes, guardBlockChange{Kind: kind, Name: name, Change: "changed", Old: oldSig, New: newSig})
			}
		}
		for key, newSig := range newSigs {
			if _, ok := oldSigs[key]; !ok {
				kind, name := guardSplitKey(key)
				changes = append(changes, guardBlockChange{Kind: kind, Name: name, Change: "added", New: newSig})
			}
		}
		sort.Slice(changes, func(i, j int) bool {
			if changes[i].Kind != changes[j].Kind {
				return changes[i].Kind < changes[j].Kind
			}
			return changes[i].Name < changes[j].Name
		})
		return changes
	}

	var diffs []guardComponentDiff
	for _, oldComp := range old {
		typ, _ := oldComp["type"].(string)
		if typ == "" {
			continue
		}
		newComp, ok := newByType[typ]
		oldName, _ := oldComp["name"].(string)
		oldVer := guardVersionString(oldComp["version"])
		oldCat, _ := oldComp["categoryString"].(string)
		if !ok {
			diffs = append(diffs, guardComponentDiff{
				Name: oldName, Type: typ, OldVersion: oldVer, OldCategory: oldCat,
				Removed: true,
				Blocks:  diffBlocks(oldComp, map[string]interface{}{}),
			})
			continue
		}
		newName, _ := newComp["name"].(string)
		newVer := guardVersionString(newComp["version"])
		newCat, _ := newComp["categoryString"].(string)
		diffs = append(diffs, guardComponentDiff{
			Name: oldName, Type: typ, OldVersion: oldVer, NewVersion: newVer,
			OldCategory: oldCat, NewCategory: newCat,
			Renamed: oldName != "" && newName != "" && oldName != newName,
			OldName: oldName,
			Bumped:  compareGuardVersions(newVer, oldVer) > 0,
			Blocks:  diffBlocks(oldComp, newComp),
		})
		// Report the diff under the NEW name when the component
		// was renamed, so the warning names the component as it
		// exists now.
		if newName != "" {
			diffs[len(diffs)-1].Name = newName
		}
	}
	for _, newComp := range new {
		typ, _ := newComp["type"].(string)
		if typ == "" {
			continue
		}
		if _, ok := oldByType[typ]; ok {
			continue
		}
		name, _ := newComp["name"].(string)
		newCat, _ := newComp["categoryString"].(string)
		diffs = append(diffs, guardComponentDiff{
			Name: name, Type: typ,
			NewVersion:  guardVersionString(newComp["version"]),
			NewCategory: newCat,
			Added:       true,
			Blocks:      diffBlocks(map[string]interface{}{}, newComp),
		})
	}
	return diffs
}

// guardSplitKey splits a "kind:name" signature key back into its
// kind and block name.
func guardSplitKey(key string) (string, string) {
	if i := strings.Index(key, ":"); i >= 0 {
		return key[:i], key[i+1:]
	}
	return key, ""
}

// guardSimpleName is the class name without its package —
// "AdMobBanner" for com.riaddeveloper.admob.AdMobBanner — used to
// tell the developer which source file carries the annotation.
func guardSimpleName(typ string) string {
	if i := strings.LastIndex(typ, "."); i >= 0 {
		return typ[i+1:]
	}
	return typ
}

// versionGuardOutput decides what the build prints about the diff:
// a loud warning ("" when nothing needs one) and an informational
// note ("" when nothing is worth noting). A nil prev means no
// previous .aix existed — nothing to compare, both stay silent, so
// a first build never reports its own components as "added".
func versionGuardOutput(prev, new []map[string]interface{}, prevPath string) (warn, note string) {
	if prev == nil {
		return "", ""
	}
	diffs := diffGuardComponents(prev, new)
	var warnSections, noteLines []string
	for _, d := range diffs {
		switch {
		case d.Added:
			// A brand-new component has no previous version to
			// bump and no old project uses it yet — a note, not
			// a warning.
			noteLines = append(noteLines, fmt.Sprintf("New component %s (%s, version %s) added — no version bump needed, it had no previous version.", d.Name, d.Type, guardVersionDisplay(d.NewVersion)))
		case d.Removed:
			var b strings.Builder
			fmt.Fprintf(&b, "COMPONENT REMOVED: %s (%s) is gone from this build — it had %d block(s), and old projects using it will break when they import this .aix. If the removal was an accident, restore the component; if it was intentional, old projects using %s will have to remove those blocks by hand. Removed blocks:", d.Name, d.Type, len(d.Blocks), d.Name)
			for _, c := range d.Blocks {
				fmt.Fprintf(&b, "\n  - %s %s", c.Kind, c.Old)
			}
			warnSections = append(warnSections, b.String())
		case len(d.Blocks) > 0 && !d.Bumped:
			var b strings.Builder
			fmt.Fprintf(&b, "VERSION BUMP NEEDED: %s (%s) changed but its @DesignerComponent version is still %s — old projects that already use %s will never see the new blocks. MIT only upgrades a component when its version rises (YoungAndroidFormUpgrader compares the project's stored $Version against the version in components.json), so bump @DesignerComponent(version = %s, ...) on %s and rebuild. Changes since %s:", d.Name, d.Type, guardVersionDisplay(d.OldVersion), d.Name, guardSuggestedVersion(d.OldVersion), guardSimpleName(d.Type), filepath.Base(prevPath))
			for _, c := range d.Blocks {
				switch c.Change {
				case "added":
					fmt.Fprintf(&b, "\n  + %s %s (added)", c.Kind, c.New)
				case "removed":
					fmt.Fprintf(&b, "\n  - %s %s (removed)", c.Kind, c.Old)
				case "changed":
					fmt.Fprintf(&b, "\n  ~ %s %s (changed: %s -> %s)", c.Kind, c.Name, c.Old, c.New)
				}
			}
			warnSections = append(warnSections, b.String())
		case len(d.Blocks) == 0 && d.Bumped:
			noteLines = append(noteLines, fmt.Sprintf("%s version bumped %s -> %s with no block changes — old projects will upgrade to the new version but see the same blocks.", d.Name, guardVersionDisplay(d.OldVersion), guardVersionDisplay(d.NewVersion)))
		}
	}
	if len(warnSections) > 0 {
		warn = strings.Join(warnSections, "\n\n")
	}
	if len(noteLines) > 0 {
		note = strings.Join(noteLines, "\n")
	}
	return warn, note
}

// resolvePreviousAix finds the .aix to compare the new build
// against: --against wins when given (relative paths resolve
// against the project dir); otherwise the .aix recorded in
// last-build.json when it is still on disk; otherwise the newest
// .aix in out/. ("", nil) means no previous .aix exists — the
// guard stays silent.
func (bc *BuildCommand) resolvePreviousAix() (string, error) {
	if bc.againstAix != "" {
		p := bc.againstAix
		if !filepath.IsAbs(p) {
			p = filepath.Join(bc.fs.Cwd, p)
		}
		if !strings.HasSuffix(strings.ToLower(p), ".aix") {
			return "", fmt.Errorf("%q is not a .aix file — --against takes the previous build's .aix", bc.againstAix)
		}
		if fi, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("cannot read --against %q: %v", bc.againstAix, err)
		} else if fi.IsDir() {
			return "", fmt.Errorf("--against %q is a directory, not a .aix file", bc.againstAix)
		}
		return p, nil
	}
	if st, err := buildstate.ReadLastBuild(bc.fs); err == nil && st != nil && st.AixFile != "" {
		// The recorded path is trusted only when it belongs to
		// this project (A8R8-03): a copied project dir carries a
		// record still pointing at the original project's out/,
		// and the guard must compare against this project's
		// previous build, not another project's .aix. A foreign
		// record falls through to the out/ scan below.
		if buildstate.AixFileInProject(st, bc.fs.Cwd) {
			if _, err := os.Stat(st.AixFile); err == nil {
				return st.AixFile, nil
			}
		}
	}
	matches, err := filepath.Glob(filepath.Join(bc.fs.Cwd, "out", "*.aix"))
	if err != nil || len(matches) == 0 {
		return "", nil
	}
	// Several .aix files (versioned_aix keeps the old ones): the
	// newest by modification time is the last build's output.
	sort.Slice(matches, func(i, j int) bool {
		fi, errI := os.Stat(matches[i])
		fj, errJ := os.Stat(matches[j])
		if errI != nil || errJ != nil {
			return matches[i] > matches[j]
		}
		return fi.ModTime().After(fj.ModTime())
	})
	return matches[0], nil
}

// validateAgainstAix stats the explicit --against file up front,
// before sync/compile: a mistyped path used to fail only after the
// whole build, at the snapshot step. It reuses
// snapshotPreviousComponents so the error is the same one the late
// snapshot would report — only before any work is done. A missing
// default (no --against) is not an error.
func (bc *BuildCommand) validateAgainstAix() error {
	if bc.againstAix == "" {
		return nil
	}
	_, _, err := bc.snapshotPreviousComponents()
	return err
}

// snapshotPreviousComponents reads the previous .aix's block surface
// NOW — before assemble() overwrites that file with the new build.
// It returns nil, "", nil when no previous .aix exists (the guard
// then stays silent), and a non-nil error when a previous .aix was
// found but could not be read.
func (bc *BuildCommand) snapshotPreviousComponents() ([]map[string]interface{}, string, error) {
	path, err := bc.resolvePreviousAix()
	if err != nil {
		return nil, "", err
	}
	if path == "" {
		return nil, "", nil
	}
	comps, err := readGuardComponentsFromAix(path)
	if err != nil {
		return nil, path, err
	}
	return comps, path, nil
}

// runVersionGuard diffs the fresh build's components.json against
// the snapshot taken before packaging and prints the result: a loud
// warning when blocks changed without a version bump, an
// informational note for a clean bump or a new component, silence
// otherwise. It never fails the build — a guard that cannot run
// (unreadable previous .aix, unparsable new components.json) is a
// debug line, except for an explicit --against, where the user
// asked for the comparison and the failure is warned about loudly.
// (That warn is a backstop for direct callers: the build itself
// fails earlier, in Run, when an explicit --against cannot be read.)
func (bc *BuildCommand) runVersionGuard(prev []map[string]interface{}, prevPath string, prevErr error) {
	if prevErr != nil {
		if bc.againstAix != "" {
			bc.lgr.Warn(fmt.Sprintf("version-bump guard skipped: %v", prevErr))
		} else {
			bc.lgr.Dbg(fmt.Sprintf("version-bump guard skipped: %v", prevErr))
		}
		return
	}
	if prev == nil {
		return
	}
	newComps, err := readGuardComponentsFile(filepath.Join(bc.fs.BuildRawDir(), "components.json"))
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("version-bump guard skipped: %v", err))
		return
	}
	warn, note := versionGuardOutput(prev, newComps, prevPath)
	if warn != "" {
		bc.lgr.Warn(warn)
	}
	if note != "" {
		bc.lgr.Info(note)
	}
}
