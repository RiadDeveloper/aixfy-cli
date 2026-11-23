package analyzer

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// UsesAnnotationsRule — fail-fast source checks for MIT's @Uses*
// annotations. The checks themselves already exist later in the
// build (Go-side loud failures in pkg/commands/uses_annotations.go
// — @UsesAssets naming a missing file, @UsesLibraries naming a
// file with nothing staged behind it), but those run after the
// compile; this rule reports the same mistakes pre-compile, with
// a precise file:line, and catches a misspelled @Uses* name that
// the build would silently ignore.
//
// Only what the source alone can prove is checked here:
//   - @UsesAssets: each comma-separated name must be a plain file
//     name (no absolute/escaping/nested path, mirroring
//     copyAnnotationAssets) and the file must exist under assets/.
//   - @UsesLibraries: each name must be a .aar/.jar file name
//     (mirroring validateBuildInfoLibraries). Whether the file is
//     actually staged in the .aix still needs the post-compile
//     check, so it is not repeated here.
//   - any other @Uses* name is unknown to MIT/aixfy and warns.
type UsesAnnotationsRule struct{}

func (r *UsesAnnotationsRule) Name() string { return "Uses Annotations Check" }

// knownUsesAnnotations is the full @Uses* set that ships in
// annotations.jar (see pkg/commands/ide.go snippets, verified
// against MIT's annotation sources).
var knownUsesAnnotations = map[string]bool{
	"UsesPermissions": true, "UsesLibraries": true, "UsesAssets": true,
	"UsesActivities": true, "UsesApplicationMetadata": true,
	"UsesActivityMetadata": true, "UsesBroadcastReceivers": true,
	"UsesQueries": true, "UsesServices": true, "UsesContentProviders": true,
	"UsesXmls": true, "UsesFeatures": true, "UsesNativeLibraries": true,
}

// insideStringLiteral reports whether the byte offset pos in text
// falls inside a string, char or raw/template literal: a match
// there is example text (e.g. "@Uses* annotations" in a
// description), not code.
func insideStringLiteral(text string, pos int) bool {
	for i := 0; i < pos && i < len(text); {
		c := text[i]
		if c == '"' || c == '\'' {
			end, _ := skipQuoted(text, i)
			if pos < end {
				return true
			}
			i = end
			continue
		}
		i++
	}
	return false
}

var (
	usesAnnotationRe = regexp.MustCompile(`@Uses([A-Za-z]+)`)
	usesStringRe     = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
)

func (r *UsesAnnotationsRule) Check(ctx *SourceContext) []Diagnostic {
	var diags []Diagnostic
	seen := make(map[string]bool)
	add := func(level, file string, line int, format string, args ...any) {
		key := fmt.Sprintf("%s:%d:%s", file, line, fmt.Sprintf(format, args...))
		if seen[key] {
			return
		}
		seen[key] = true
		diags = append(diags, Diagnostic{
			Level:   level,
			Message: fmt.Sprintf(format, args...),
			File:    fmt.Sprintf("%s:%d", file, line),
		})
	}
	for _, f := range ctx.Files {
		// Comments stripped, strings kept: an @Uses* in a comment
		// must not flag, and the asset/library names are strings.
		text := codeText(f.Lines)
		searchFrom := 0
		for {
			loc := usesAnnotationRe.FindStringSubmatchIndex(text[searchFrom:])
			if loc == nil {
				break
			}
			at := searchFrom + loc[0]
			name := "Uses" + text[searchFrom+loc[2]:searchFrom+loc[3]]
			searchFrom = at + len(name)
			if insideStringLiteral(text, at) {
				continue
			}
			line := 1 + strings.Count(text[:at], "\n")
			if !knownUsesAnnotations[name] {
				add("WARNING", f.Path, line,
					"Unknown annotation %q — it is not one of the @Uses* annotations, so the build ignores it. Check the spelling (UsesPermissions, UsesLibraries, UsesAssets, UsesActivities, UsesServices, ...).", "@"+name)
				continue
			}
			if name != "UsesAssets" && name != "UsesLibraries" {
				continue
			}
			j := at + len("@"+name)
			for j < len(text) && (text[j] == ' ' || text[j] == '\t' || text[j] == '\n' || text[j] == '\r') {
				j++
			}
			if j >= len(text) || text[j] != '(' {
				continue
			}
			depth := 0
			end := -1
			for k := j; k < len(text); k++ {
				c := text[k]
				if c == '"' || c == '\'' {
					e, _ := skipQuoted(text, k)
					k = e - 1
					continue
				}
				if c == '(' {
					depth++
				} else if c == ')' {
					depth--
					if depth == 0 {
						end = k
						break
					}
				}
			}
			if end < 0 {
				continue
			}
			argsText := text[j+1 : end]
			for _, m := range usesStringRe.FindAllStringSubmatch(argsText, -1) {
				for _, rawName := range strings.Split(m[1], ",") {
					nm := strings.TrimSpace(rawName)
					if nm == "" {
						continue
					}
					switch name {
					case "UsesAssets":
						rel := filepath.FromSlash(nm)
						switch {
						case filepath.IsAbs(rel) || rel != filepath.Clean(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == "..":
							add("ERROR", f.Path, line,
								"@UsesAssets names %q, which must be a plain file name relative to the project's assets/ directory, not an absolute or escaping path.", nm)
						case strings.Contains(rel, string(filepath.Separator)):
							add("ERROR", f.Path, line,
								"@UsesAssets names %q, which is a nested path under assets/ — MIT's build server cannot create parent directories for extension assets, so only top-level files under assets/ are allowed.", nm)
						case ctx.FS != nil:
							src := filepath.Join(ctx.FS.Cwd, "assets", rel)
							if fi, err := os.Stat(src); err != nil || fi.IsDir() {
								add("ERROR", f.Path, line,
									"@UsesAssets names %q, but there is no such file under the project's assets/ directory — add the file or drop the name.", nm)
							}
						}
					case "UsesLibraries":
						if !strings.HasSuffix(nm, ".aar") && !strings.HasSuffix(nm, ".jar") {
							add("ERROR", f.Path, line,
								"@UsesLibraries names %q, but it is not a .aar or .jar file name — MIT's build server only reads library files from the extension.", nm)
						}
					}
				}
			}
			searchFrom = end + 1
		}
	}
	return diags
}
