package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Fast-style annotation arguments (2026-12-23, LabelView).
//
// Fast projects write block annotations with a positional
// string: @SimpleFunction("description"), @IsColor("white").
// MIT's annotations have no value() member for those —
// SimpleFunction's member is description, IsColor is an empty
// marker and the default color rides on @Shadow — so a migrated
// Fast project failed its first Aixfy build in javac with
// "cannot find symbol: method value()". The rewrites below are
// unambiguous and semantics-preserving:
//
//	@SimpleFunction("x")  -> @SimpleFunction(description = "x")
//	@SimpleEvent("x")     -> @SimpleEvent(description = "x")
//	@SimpleProperty("x")  -> @SimpleProperty(description = "x")
//	@IsColor("white")     -> @IsColor @Shadow("white")
//
// Applied at migration time to the copied sources and again at
// build time (with a warning) so a project migrated by an older
// Aixfy — the exact zip the user uploaded — also builds.
var (
	fastPositionalDescRe = regexp.MustCompile(`@(SimpleFunction|SimpleEvent|SimpleProperty)\(\s*"`)
	fastIsColorRe        = regexp.MustCompile(`@IsColor\(\s*("(?:[^"\\]|\\.)*")\s*\)`)
)

// RewriteFastStyleAnnotations rewrites one source file's text,
// returning the new text and one note per rewrite kind.
func RewriteFastStyleAnnotations(content string) (string, []string) {
	var notes []string
	if fastPositionalDescRe.MatchString(content) {
		content = fastPositionalDescRe.ReplaceAllString(content, "@$1(description = \"")
		notes = append(notes, "@SimpleFunction/@SimpleEvent/@SimpleProperty positional description rewritten to description = ...")
	}
	if fastIsColorRe.MatchString(content) {
		content = fastIsColorRe.ReplaceAllString(content, "@IsColor @Shadow($1)")
		notes = append(notes, "@IsColor(\"color\") rewritten to @IsColor @Shadow(\"color\")")
		if !strings.Contains(content, "annotations.Shadow") &&
			strings.Contains(content, "import com.google.appinventor.components.annotations.IsColor;") {
			content = strings.Replace(content,
				"import com.google.appinventor.components.annotations.IsColor;",
				"import com.google.appinventor.components.annotations.IsColor;\nimport com.google.appinventor.components.annotations.Shadow;", 1)
		}
	}
	return content, notes
}

// RewriteFastStyleAnnotationsInTree applies the rewrite to every
// .java/.kt file under srcDir, writing back only changed files.
// Returns the notes (deduped by caller if wanted).
func RewriteFastStyleAnnotationsInTree(srcDir string) ([]string, error) {
	var all []string
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !hasExtFold(d.Name(), ".java") && !hasExtFold(d.Name(), ".kt") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read source %s: %v", path, err)
		}
		fixed, notes := RewriteFastStyleAnnotations(string(data))
		if len(notes) == 0 {
			return nil
		}
		if err := os.WriteFile(path, []byte(fixed), 0644); err != nil {
			return fmt.Errorf("failed to rewrite Fast-style annotations in %s: %v", path, err)
		}
		for _, n := range notes {
			all = append(all, filepath.Base(path)+": "+n)
		}
		return nil
	})
	return all, err
}
