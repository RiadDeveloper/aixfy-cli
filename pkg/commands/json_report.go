package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

// `aixfy --format json` — machine-readable output for the report
// commands (C-R3).
//
// The global --format flag used to be honoured only by the Logger:
// check, size, diff and version print with fmt and bypassed it, so
// `--format json` was silently ignored on exactly the read-only
// commands scripts are most likely to consume — human text with a
// success exit code. These commands now print one JSON object
// instead of the human report when the flag is set.
//
// Stream discipline, same as the human output: a successful report
// goes to stdout (one object, so it stays pipeable); a failed one
// goes to stderr as one object carrying the errors. Warnings ride
// inside the object, never as separate lines. `retrace` is
// deliberately NOT here: its stdout is the retraced trace itself,
// and --format json must never pollute it.

func jsonEnabled() bool { return services.JSONFormat }

// printJSONResult writes one JSON object to w (stdout for a
// successful report, stderr for a failed one). A marshal failure
// falls back to a minimal error object instead of dropping the
// report.
func printJSONResult(w io.Writer, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(w, "{\"command\":\"unknown\",\"ok\":false,\"error\":\"could not encode result: %v\"}\n", err)
		return
	}
	fmt.Fprintln(w, string(b))
}

// printJSONError writes one JSON error object to stderr: the
// machine-readable form of the "command: reason" errors the human
// output prints for bad arguments and unreadable inputs.
func printJSONError(command, msg string) {
	printJSONResult(os.Stderr, map[string]any{"command": command, "ok": false, "error": msg})
}

// versionJSON is the --format json form of `aixfy version` (and of
// the root --version flag): the same version string, as data.
func versionJSON() map[string]any {
	return map[string]any{"command": "version", "version": utils.PackageVersion}
}

// printVersion prints the version the way `aixfy version` always
// has — unless --format json is set, in which case it prints the
// JSON object instead of the human sentence.
func printVersion() {
	if jsonEnabled() {
		printJSONResult(os.Stdout, versionJSON())
		return
	}
	fmt.Printf("Running on version %s\n", color.CyanString(utils.PackageVersion))
}

// checkJSON is the --format json form of `aixfy check`.
type checkJSONComponent struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Version string `json:"version,omitempty"`
}

type checkJSON struct {
	Command    string               `json:"command"`
	Pass       bool                 `json:"pass"`
	Path       string               `json:"path"`
	SizeBytes  int64                `json:"size_bytes"`
	Components []checkJSONComponent `json:"components"`
	Warnings   []string             `json:"warnings,omitempty"`
	Errors     []string             `json:"errors,omitempty"`
}

func checkResultJSON(r *checkResult) checkJSON {
	out := checkJSON{
		Command:    "check",
		Pass:       len(r.errors) == 0,
		Path:       r.path,
		SizeBytes:  r.size,
		Components: []checkJSONComponent{},
		Warnings:   r.warnings,
		Errors:     r.errors,
	}
	for _, c := range r.components {
		out.Components = append(out.Components, checkJSONComponent{Name: c.name, Type: c.typ, Version: c.version})
	}
	return out
}

// sizeJSON is the --format json form of `aixfy size`.
type sizeJSONGroup struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	Entries   int    `json:"entries"`
}

type sizeJSONClass struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
}

type sizeJSON struct {
	Command                string          `json:"command"`
	Path                   string          `json:"path"`
	FileSizeBytes          int64           `json:"file_size_bytes"`
	UncompressedTotalBytes int64           `json:"uncompressed_total_bytes"`
	DesignerLimitBytes     int64           `json:"designer_limit_bytes"`
	OverLimit              bool            `json:"over_limit"`
	Groups                 []sizeJSONGroup `json:"groups"`
	RuntimeClasses         []sizeJSONClass `json:"runtime_classes,omitempty"`
	DexClasses             []sizeJSONClass `json:"dex_classes,omitempty"`
	DexSizeBytes           int64           `json:"dex_size_bytes,omitempty"`
	Warnings               []string        `json:"warnings,omitempty"`
}

func sizeResultJSON(r *sizeResult) sizeJSON {
	out := sizeJSON{
		Command:                "size",
		Path:                   r.path,
		FileSizeBytes:          r.fileSize,
		UncompressedTotalBytes: r.uncompressedTotal,
		DesignerLimitBytes:     MaxAixSizeBytes,
		OverLimit:              r.fileSize > MaxAixSizeBytes,
		Groups:                 []sizeJSONGroup{},
		Warnings:               r.warnings,
		DexSizeBytes:           r.dexSize,
	}
	for _, g := range r.groups {
		out.Groups = append(out.Groups, sizeJSONGroup{Name: g.name, SizeBytes: g.size, Entries: g.entries})
	}
	for _, c := range r.runtimeClasses {
		out.RuntimeClasses = append(out.RuntimeClasses, sizeJSONClass{Name: c.name, SizeBytes: c.size})
	}
	for _, c := range r.dexClasses {
		out.DexClasses = append(out.DexClasses, sizeJSONClass{Name: c.name, SizeBytes: c.size})
	}
	return out
}

// diffJSON is the --format json form of `aixfy diff`.
type diffJSONBlock struct {
	Component string `json:"component"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Change    string `json:"change"`
	Old       string `json:"old,omitempty"`
	New       string `json:"new,omitempty"`
}

type diffJSONComponent struct {
	Name        string          `json:"name"`
	Type        string          `json:"type"`
	OldVersion  string          `json:"old_version,omitempty"`
	NewVersion  string          `json:"new_version,omitempty"`
	OldCategory string          `json:"old_category,omitempty"`
	NewCategory string          `json:"new_category,omitempty"`
	Added       bool            `json:"added"`
	Removed     bool            `json:"removed"`
	Renamed     bool            `json:"renamed"`
	OldName     string          `json:"old_name,omitempty"`
	Bumped      bool            `json:"bumped"`
	Blocks      []diffJSONBlock `json:"blocks,omitempty"`
}

type diffJSONClass struct {
	Jar    string `json:"jar"`
	Name   string `json:"name"`
	Change string `json:"change"`
}

type diffJSONGroup struct {
	Name       string `json:"name"`
	OldBytes   int64  `json:"old_bytes"`
	NewBytes   int64  `json:"new_bytes"`
	DeltaBytes int64  `json:"delta_bytes"`
}

type diffJSON struct {
	Command      string              `json:"command"`
	OldPath      string              `json:"old_path"`
	NewPath      string              `json:"new_path"`
	OldSizeBytes int64               `json:"old_size_bytes"`
	NewSizeBytes int64               `json:"new_size_bytes"`
	Identical    bool                `json:"identical"`
	Components   []diffJSONComponent `json:"components"`
	Blocks       []diffJSONBlock     `json:"blocks"`
	Classes      []diffJSONClass     `json:"classes"`
	Groups       []diffJSONGroup     `json:"groups"`
	Warnings     []string            `json:"warnings,omitempty"`
}

func diffResultJSON(r *diffResult) diffJSON {
	out := diffJSON{
		Command:      "diff",
		OldPath:      r.oldPath,
		NewPath:      r.newPath,
		OldSizeBytes: r.oldSize,
		NewSizeBytes: r.newSize,
		Identical:    r.diffIdentical(),
		Components:   []diffJSONComponent{},
		Blocks:       []diffJSONBlock{},
		Classes:      []diffJSONClass{},
		Groups:       []diffJSONGroup{},
		Warnings:     r.warnings,
	}
	for _, d := range r.components {
		cd := diffJSONComponent{
			Name: d.Name, Type: d.Type,
			OldVersion: d.OldVersion, NewVersion: d.NewVersion,
			OldCategory: d.OldCategory, NewCategory: d.NewCategory,
			Added: d.Added, Removed: d.Removed, Renamed: d.Renamed,
			OldName: d.OldName, Bumped: d.Bumped,
		}
		for _, b := range d.Blocks {
			cd.Blocks = append(cd.Blocks, diffJSONBlock{Component: d.Name, Kind: b.Kind, Name: b.Name, Change: b.Change, Old: b.Old, New: b.New})
		}
		out.Components = append(out.Components, cd)
	}
	for _, b := range r.blocks {
		out.Blocks = append(out.Blocks, diffJSONBlock{Component: b.Component, Kind: b.Kind, Name: b.Name, Change: b.Change, Old: b.Old, New: b.New})
	}
	for _, c := range r.classes {
		out.Classes = append(out.Classes, diffJSONClass{Jar: c.Jar, Name: c.Name, Change: c.Change})
	}
	for _, g := range r.groups {
		out.Groups = append(out.Groups, diffJSONGroup{Name: g.Name, OldBytes: g.Old, NewBytes: g.New, DeltaBytes: g.diffDelta()})
	}
	return out
}
