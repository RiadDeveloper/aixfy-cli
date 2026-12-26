package analyzer

import (
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/sourcewalk"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ==========================================
// Pre-compile source checks (round 6)
// ==========================================
//
// These rules run BEFORE compilation, on the project's own sources. They
// catch problems the annotation processor would only report as a raw
// stack trace (or not at all), and they fail fast instead of after an
// expensive compile. They complement the metadata rules in rules.go,
// which run after compilation on components.json.
//
// The ground truth for what a block may use is App Inventor's own
// ComponentProcessor.javaTypeToYailType (and aixfy's fork of it,
// yailTypeOf in the annotation processor): anything it cannot convert
// throws "Can't convert type X to YAIL type" and the build fails.

// SourceRule is a static check on the project's sources.
type SourceRule interface {
	Name() string
	Check(ctx *SourceContext) []Diagnostic
}

// SourceRules holds the pre-compile checks. Append new ones here.
var SourceRules = []SourceRule{
	&DuplicateBlockRule{},
	&BlockReturnTypeRule{},
	&MinSdkApiRule{},
	&NamingConventionRule{},
	&DispatchEventRule{},
	&UsesAnnotationsRule{},
}

// SourceContext is the shared input for source rules: the project files,
// the config, the build fingerprint (see buildstate.ComputeFingerprint) and
// the parsed block declarations. DepClasspath is the resolved compile
// classpath the build hands the analyzer (the same jars javac compiles
// against): rules that need dependency classes — e.g. OptionList enums
// from a dependency jar — scan those jars instead of relying on the
// process environment (see collectDepJarOptionEnums).
type SourceContext struct {
	FS           *services.FileService
	Cfg          *config.Config
	Fingerprint  string
	DepClasspath []string
	Files        []SourceFile
	Decls        []blockDecl
	// depEnums / depIfaces cache the dependency-jar OptionList
	// scan (see DepOptionEnums): the scan parses every class
	// header in every classpath jar (~1.2s), and two rules used
	// to run it independently, so one build paid for it twice.
	depEnums         map[string]bool
	depIfaces        map[string]bool
	depEnumsComputed bool
}

// DepOptionEnums returns the OptionList enums and interfaces found
// in dependency jars, computed at most once per analysis: the scan
// parses every class header in every classpath jar (~1.2s), and
// the block-return-type rule and the naming rule both need it, so
// the second caller reuses the first caller's result. When no
// block type in the project could be a dependency enum and no
// source enum/interface chain references an interface outside the
// sources, the scan is skipped entirely and empty sets are
// returned (see needsDepOptionEnums): the dep sets only ever add
// valid types, so a verdict computed without them cannot change.
func (ctx *SourceContext) DepOptionEnums() (map[string]bool, map[string]bool) {
	if ctx.depEnumsComputed {
		return ctx.depEnums, ctx.depIfaces
	}
	ctx.depEnumsComputed = true
	if !ctx.needsDepOptionEnums() {
		ctx.depEnums = map[string]bool{}
		ctx.depIfaces = map[string]bool{}
		return ctx.depEnums, ctx.depIfaces
	}
	ctx.depEnums, ctx.depIfaces = collectDepJarOptionEnums(ctx.FS, ctx.DepClasspath)
	return ctx.depEnums, ctx.depIfaces
}

// needsDepOptionEnums reports whether the dependency-jar scan could
// change any verdict. Two ways it could: (1) a declared block type
// (return or parameter) that does not pass yailTypeOK with only the
// source-declared OptionList enums — such a type might be a dep-jar
// enum; (2) a source enum/interface chain referencing an interface
// that is neither MIT's OptionList nor declared in the sources —
// such a reference might name a dep-jar OptionList interface. Both
// checks are source-only and cheap; the scan itself is not run.
func (ctx *SourceContext) needsDepOptionEnums() bool {
	projectComponents := collectProjectComponentTypes(ctx.Files)
	importsByFile := make(map[string][]string, len(ctx.Files))
	langByFile := make(map[string]string, len(ctx.Files))
	for _, f := range ctx.Files {
		importsByFile[f.Path] = f.Imports
		langByFile[f.Path] = f.Lang
	}
	sourceEnums, unresolved := collectOptionListEnums(ctx.Files, map[string]bool{})
	for _, d := range ctx.Decls {
		if ok, _ := yailTypeOK(d.ReturnType, langByFile[d.File], importsByFile[d.File], sourceEnums, projectComponents); !ok {
			return true
		}
		for _, pt := range d.Params {
			if ok, _ := yailTypeOK(pt, langByFile[d.File], importsByFile[d.File], sourceEnums, projectComponents); !ok {
				return true
			}
		}
	}
	return unresolved
}

// SourceFile is one extension source file.
type SourceFile struct {
	Path    string // relative to the project root, e.g. src/com/example/Foo.java
	Lang    string // "java" or "kotlin"
	Lines   []string
	Imports []string // raw import paths, e.g. java.time.LocalDate
}

// blockDecl is one @SimpleFunction / @SimpleEvent / @SimpleProperty
// member — or the same member written with the short aliases
// @Function / @Event / @Property.
// member found in a source file.
type blockDecl struct {
	Class      string
	Kind       string // "method", "event" or "property"
	Name       string
	ReturnType string
	Params     []string // raw type of each parameter
	// ParamNames runs parallel to Params: the declared name of each
	// parameter. The naming rule (lowerCamelCase) and the
	// dispatchEvent sequential-names check read these; the type
	// rules above never needed them, so they were not captured.
	ParamNames []string
	File       string
	Line       int
}

// AnalyzeSources walks src/, parses the extension sources and runs all
// source rules. A missing src/ directory is not an error. depClasspath is
// the resolved compile classpath (jars javac compiles against), passed in
// by the build so rules can see dependency classes; it may be nil, in
// which case rules fall back to deps/ and the environment.
func AnalyzeSources(fs *services.FileService, cfg *config.Config, fingerprint string, depClasspath []string) []Diagnostic {
	ctx := &SourceContext{FS: fs, Cfg: cfg, Fingerprint: fingerprint, DepClasspath: depClasspath}
	var diagnostics []Diagnostic

	srcDir := fs.SrcDir()
	// The walk is the shared sourcewalk.WalkSources (pkg/sourcewalk),
	// the same walk listSourceFiles (pkg/commands) uses — so the
	// analyzer and the compiler can never disagree about which
	// files exist. A plain filepath.WalkDir never descends into a
	// symlinked directory (A8R10-01 / E8R10-07), so a component
	// reachable only through a symlinked dir — a symlinked dir
	// pointing outside src/, or a symlinked src/ subdir — was
	// compiled but never scanned, and a duplicate block name in it
	// shipped silently. The shared walk also dedups symlinked files
	// by resolved path (A9R9-01) and prefers the real file over a
	// link that sorts before it (B8R10-01).
	_ = sourcewalk.WalkSources(srcDir, func(path string) error {
		lang := ""
		switch strings.ToLower(filepath.Ext(path)) {
		case ".java":
			lang = "java"
		case ".kt":
			lang = "kotlin"
		case ".xtend":
			lang = "xtend"
		default:
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(fs.Cwd, path)
		if err != nil {
			rel = path
		}
		sf := SourceFile{Path: filepath.ToSlash(rel), Lang: lang, Lines: strings.Split(string(data), "\n")}
		sf.Imports = extractImports(sf.Lines)
		ctx.Files = append(ctx.Files, sf)
		decls, diags := scanBlocksDiags(sf)
		ctx.Decls = append(ctx.Decls, decls...)
		diagnostics = append(diagnostics, diags...)
		return nil
	})

	for _, rule := range SourceRules {
		res := rule.Check(ctx)
		for i := range res {
			if res[i].Rule == "" {
				res[i].Rule = rule.Name()
			}
		}
		diagnostics = append(diagnostics, res...)
	}
	return diagnostics
}

var importRe = regexp.MustCompile(`^\s*import\s+(?:static\s+)?([A-Za-z0-9_.*]+)`)

func extractImports(lines []string) []string {
	var imports []string
	inBlock := false
	inRaw := ""
	for _, line := range lines {
		code, next, nextRaw := cleanCodeLine(line, inBlock, inRaw)
		inBlock, inRaw = next, nextRaw
		if m := importRe.FindStringSubmatch(code); m != nil {
			imports = append(imports, m[1])
		}
	}
	return imports
}

// skipQuoted returns the index just past the quoted literal starting
// at text[i] ('"', '\” or Kotlin '"""'), and whether the literal
// closed. It understands backslash escapes and, inside "..." strings,
// ${...} interpolation (whose braces may hold nested strings), so a
// quote or brace inside an interpolation cannot end the literal early.
// Returns len(text) when the literal never closes.
func skipQuoted(text string, i int) (int, bool) {
	n := len(text)
	if i >= n {
		return n, false
	}
	if text[i] == '"' && i+2 < n && text[i+1] == '"' && text[i+2] == '"' {
		// Kotlin raw string: runs to the next """, no escapes.
		j := i + 3
		for j < n {
			if text[j] == '"' && j+2 < n && text[j+1] == '"' && text[j+2] == '"' {
				return j + 3, true
			}
			j++
		}
		return n, false
	}
	if text[i] == '\'' && i+2 < n && text[i+1] == '\'' && text[i+2] == '\'' {
		// Xtend template string: runs to the next ''', no escapes.
		j := i + 3
		for j < n {
			if text[j] == '\'' && j+2 < n && text[j+1] == '\'' && text[j+2] == '\'' {
				return j + 3, true
			}
			j++
		}
		return n, false
	}
	quote := text[i]
	j := i + 1
	for j < n && text[j] != quote {
		if text[j] == '\\' && j+1 < n {
			j += 2
			continue
		}
		if quote == '"' && text[j] == '$' && j+1 < n && text[j+1] == '{' {
			// ${...} interpolation: skip the balanced braces.
			j = skipTemplate(text, j+1)
			continue
		}
		j++
	}
	if j < n {
		return j + 1, true
	}
	return n, false
}

// skipTemplate returns the index just past the '}' matching the '{'
// at text[i]. Quotes inside the interpolation are skipped as literals
// (via skipQuoted), so a '}' inside a nested string cannot close it.
func skipTemplate(text string, i int) int {
	n := len(text)
	depth := 0
	j := i
	for j < n {
		c := text[j]
		if c == '"' || c == '\'' {
			end, _ := skipQuoted(text, j)
			j = end
			continue
		}
		if c == '{' {
			depth++
			j++
			continue
		}
		if c == '}' {
			depth--
			j++
			if depth == 0 {
				return j
			}
			continue
		}
		j++
	}
	return n
}

// rawClose returns the index just past the closing delimiter of a
// multi-line literal that opened on an earlier line, searching from
// line[i]. delim is `"""`, three single quotes, or `"`. A `"` closes on the next
// unescaped quote; the triple forms close on the next triple quote
// (no escapes). -1 when the literal runs past this line.
func rawClose(line string, i int, delim string) int {
	if delim == `"` {
		for j := i; j < len(line); j++ {
			if line[j] == '\\' && j+1 < len(line) {
				j++
				continue
			}
			if line[j] == '"' {
				return j + 1
			}
		}
		return -1
	}
	if idx := strings.Index(line[i:], delim); idx >= 0 {
		return i + idx + len(delim)
	}
	return -1
}

// cleanCodeLine strips // and /* */ comments from one line and blanks
// the contents of string and char literals, so annotations inside
// comments or strings are invisible to the scanner and parens inside
// strings cannot unbalance multi-line signature joining. inBlock is
// whether the previous line left us inside a /* */ comment, inRaw
// which multi-line literal it left us inside ("" for none, `"""` for
// a Kotlin raw string / Java text block, three single quotes for an Xtend template,
// `"` for a multi-line "..." string — legal Xtend, and an unclosed
// "..." in Java/Kotlin is broken code anyway); the returned values
// are the states for the next line. String quotes are kept (as "")
// so the text stays parseable. A raw string that spans lines is
// tracked across lines: without the inRaw state, the closing """)
// line would be read as a fresh opening raw string and the ')'
// after it swallowed, hiding the member that follows. The same
// shape holds for an Xtend template string or a multi-line "..."
// string inside an annotation (P1-03): the closing line's quotes
// read as a fresh opening literal and the annotation's ')' is lost.
func cleanCodeLine(line string, inBlock bool, inRaw string) (string, bool, string) {
	var b strings.Builder
	i := 0
	for i < len(line) {
		if inRaw != "" {
			// Inside a multi-line literal carried from an earlier
			// line: blank everything up to the closing delimiter.
			if end := rawClose(line, i, inRaw); end >= 0 {
				b.WriteString(strings.Repeat(" ", end-len(inRaw)-i))
				b.WriteString(inRaw)
				i = end
				inRaw = ""
				continue
			}
			b.WriteString(strings.Repeat(" ", len(line)-i))
			return b.String(), inBlock, inRaw
		}
		if inBlock {
			if idx := strings.Index(line[i:], "*/"); idx >= 0 {
				i += idx + 2
				inBlock = false
				continue
			}
			return b.String(), true, "" // rest of the line is comment
		}
		c := line[i]
		if c == '/' && i+1 < len(line) && line[i+1] == '/' {
			break // rest of the line is a comment
		}
		if c == '/' && i+1 < len(line) && line[i+1] == '*' {
			inBlock = true
			i += 2
			continue
		}
		if c == '"' || c == '\'' {
			// A Kotlin raw string """...""" is one literal: its
			// contents (which may hold single quotes) are blanked
			// as a whole, and a plain "..." string may hold a
			// ${...} interpolation with quotes inside it — both
			// are skipped by skipQuoted, so no quote inside either
			// can end the literal early. An Xtend ''' template is
			// the same shape with single quotes.
			if c == '"' && i+2 < len(line) && line[i+1] == '"' && line[i+2] == '"' {
				b.WriteString(`"""`)
				end, closed := skipQuoted(line, i)
				if closed {
					b.WriteString(`"""`)
				} else {
					// The raw string runs past this line.
					inRaw = `"""`
				}
				i = end
				continue
			}
			if c == '\'' && i+2 < len(line) && line[i+1] == '\'' && line[i+2] == '\'' {
				b.WriteString(`'''`)
				end, closed := skipQuoted(line, i)
				if closed {
					b.WriteString(`'''`)
				} else {
					// The template runs past this line.
					inRaw = `'''`
				}
				i = end
				continue
			}
			quote := c
			b.WriteByte(quote)
			end, closed := skipQuoted(line, i)
			if closed {
				b.WriteByte(quote)
			} else if quote == '"' {
				// A "..." string that runs past this line (legal
				// Xtend): the closing quote is on a later line.
				// A char literal cannot span lines, so an
				// unclosed '\'' is broken code, not state.
				inRaw = `"`
			}
			i = end
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String(), inBlock, inRaw
}

// --- source scanning -------------------------------------------------

var (
	javaClassRe = regexp.MustCompile(`^\s*(?:public\s+|private\s+|protected\s+|final\s+|abstract\s+|sealed\s+|non-sealed\s+)*(?:class|interface|enum|record)\s+([\p{L}\p{N}_]+)`)
	ktClassRe   = regexp.MustCompile(`^\s*(?:public\s+|private\s+|protected\s+|internal\s+|open\s+|abstract\s+|sealed\s+|data\s+)*(?:class|object)\s+([\p{L}\p{N}_]+)`)
	// Java modifiers may appear in any order (final static, synchronized,
	// ...) and a generic method may declare type parameters (<T>), so the
	// modifier list is a repeat group instead of "static then final".
	// Identifiers are Unicode (\p{L}/\p{N}): Java and Kotlin both
	// allow Unicode letters in names, and an ASCII-only group would
	// make a member named e.g. café invisible to every rule.
	javaMethodRe = regexp.MustCompile(`^\s*(?:public|protected)\s+(?:(?:static|final|synchronized|abstract|native|strictfp|default)\s+)*(?:<[^>]+>\s*)?([\p{L}_$][\p{L}\p{N}_.$<>\[\], ?]*?)\s+([\p{L}_$][\p{L}\p{N}_$]*)\s*\(([^)]*)\)`)
	// Kotlin modifiers: inline/operator/actual/tailrec/external/infix in
	// addition to the visibility and open/override/suspend set. The
	// parameter group allows two levels of nested parens, so a
	// function-type parameter "(Int, (String) -> Unit) -> Unit" — or a
	// default value with doubly-nested call parens, foo(bar(1)) —
	// does not cut the list short. The return type may itself be a
	// function type "(Int) -> String" instead of defaulting to Unit.
	ktFunRe = regexp.MustCompile(`^\s*(?:(?:public|private|internal|protected|open|override|suspend|inline|operator|actual|tailrec|external|infix|final|abstract)\s+)*fun\s+(?:<[^>]+>\s*)?([\p{L}_][\p{L}\p{N}_]*)\s*\(([^()]*(?:\([^()]*(?:\([^()]*\)[^()]*)*\)[^()]*)*)\)\s*(?::\s*(\([^)]*\)\s*->\s*[\p{L}_][\p{L}\p{N}.<>?, ]*|[\p{L}_][\p{L}\p{N}.<>?, ]*))?`)
	// Kotlin var/val property declarations (a @SimpleProperty on a
	// property, not a fun). The type is optional: `val Foo = 5` is
	// legal Kotlin — the processor infers the type — so a typeless
	// property is recorded with an empty ReturnType (an inferred
	// type the return-type rule skips and the duplicate rule reads
	// as a getter) instead of being silently dropped.
	ktPropertyRe = regexp.MustCompile(`^\s*(?:(?:public|private|internal|protected|open|override|lateinit|const)\s+)*(?:var|val)\s+([\p{L}_][\p{L}\p{N}_]*)(?:\s*:\s*(.+?))?(?:\s*(?:=|by|get\(|set\().*)?\s*$`)
	// Xtend method declarations: `def String greet(String name)`,
	// `def void Greeted(String message)`, or with no return type at
	// all (`def greet(String name)`) — the return type is inferred
	// then, so group 1 is optional. Modifiers are the Java-like set;
	// Xtend has no visibility keyword requirement, so `def` alone
	// is a public method.
	xtendDefRe = regexp.MustCompile(`^\s*(?:(?:public|protected|private|override|static|final|abstract|synchronized)\s+)*def\s+(?:([\p{L}_$][\p{L}\p{N}_.$<>\[\], ?]*?)\s+)?([\p{L}_$][\p{L}\p{N}_$]*)\s*\(([^)]*)\)`)
)

// stripAnnotations removes @Annotation and @Annotation(...) tokens from
// a declaration line. Annotations on types and parameters (e.g. @Options,
// @Asset, @DefaultValue) are noise for the source scanner: their
// parentheses, commas and braces break the method regex and the parameter
// splitter, and they never change the underlying Java/Kotlin type. String
// literals are copied verbatim so a paren or '@' inside one cannot
// unbalance the scan.
func stripAnnotations(line string) string {
	depth := 0
	inRaw := ""
	return stripAnnotationsDepth(line, &depth, &inRaw)
}

// stripAnnotationsDepth is stripAnnotations with the annotation-paren
// depth carried across lines in *depth. An annotation whose '(' opens
// on one line and closes on a later line (a wrapped description, a
// wrapped @DesignerProperty) stays inside the annotation until the
// parens balance, instead of poisoning the declaration scan: without
// this, the opening line strips to nothing while the closing ')' on
// the next line lands in the accumulated text with no matching '(',
// the paren depth sits at -1 forever and the member is silently
// dropped. The caller (scanBlocks) keeps one depth across the lines of
// a pending declaration and resets it when the annotation is consumed.
// *inRaw is the same idea for a multi-line literal inside the
// annotation: `"""` (P1-6), an Xtend template string, or a multi-line
// `"..."` string (legal Xtend) — "" when no literal is open. Without
// it the closing line's quotes read as a fresh opening literal, the
// ')' after them is swallowed, and the member after the annotation
// goes invisible.
func stripAnnotationsDepth(line string, depth *int, inRaw *string) string {
	var b strings.Builder
	i := 0
	for i < len(line) {
		if *inRaw != "" {
			// Inside a multi-line literal carried from an earlier
			// line: skip to its closing delimiter — a ')' after it
			// still closes the annotation parens.
			if end := rawClose(line, i, *inRaw); end >= 0 {
				i = end
				*inRaw = ""
				continue
			}
			return b.String()
		}
		c := line[i]
		if *depth > 0 {
			// Inside annotation parens carried from an earlier
			// line: skip until the parens balance, string- and
			// char-aware so a paren inside a literal cannot
			// close the annotation early.
			if c == '"' || c == '\'' {
				if c == '"' && i+2 < len(line) && line[i+1] == '"' && line[i+2] == '"' {
					end, closed := skipQuoted(line, i)
					if !closed {
						*inRaw = `"""`
					}
					i = end
					continue
				}
				if c == '\'' && i+2 < len(line) && line[i+1] == '\'' && line[i+2] == '\'' {
					end, closed := skipQuoted(line, i)
					if !closed {
						*inRaw = `'''`
					}
					i = end
					continue
				}
				end, closed := skipQuoted(line, i)
				if !closed && c == '"' {
					// A multi-line "..." string (legal Xtend):
					// its closing quote — and the ')' after it —
					// are on a later line.
					*inRaw = `"`
				}
				i = end
				continue
			}
			if c == '(' {
				*depth++
			} else if c == ')' {
				*depth--
			}
			i++
			continue
		}
		if c == '"' && i+2 < len(line) && line[i+1] == '"' && line[i+2] == '"' {
			// A raw string outside annotation parens: copy it
			// verbatim, and remember it when it runs past
			// this line.
			end, closed := skipQuoted(line, i)
			b.WriteString(line[i:end])
			if !closed {
				*inRaw = `"""`
			}
			i = end
			continue
		}
		if c == '\'' && i+2 < len(line) && line[i+1] == '\'' && line[i+2] == '\'' {
			// An Xtend template outside annotation parens: same
			// shape as a raw string.
			end, closed := skipQuoted(line, i)
			b.WriteString(line[i:end])
			if !closed {
				*inRaw = `'''`
			}
			i = end
			continue
		}
		if c == '"' {
			// Copy a string literal verbatim.
			b.WriteByte(c)
			i++
			closed := false
			for i < len(line) && line[i] != '"' {
				if line[i] == '\\' && i+1 < len(line) {
					b.WriteByte(line[i])
					i++
				}
				b.WriteByte(line[i])
				i++
			}
			if i < len(line) {
				b.WriteByte(line[i])
				i++
				closed = true
			}
			if !closed {
				// A multi-line "..." string (legal Xtend): the
				// closing quote is on a later line.
				*inRaw = `"`
			}
			continue
		}
		if c == '@' && i+1 < len(line) && isIdentStart(line[i+1]) {
			// Skip the annotation name, including dotted qualification.
			j := i + 1
			for j < len(line) && isIdentPart(line[j]) {
				j++
			}
			for j < len(line) && line[j] == '.' {
				j++
				for j < len(line) && isIdentPart(line[j]) {
					j++
				}
			}
			// Skip parenthesized args, balanced and string-aware.
			// When the parens do not close on this line, record
			// the depth and let the next line finish the job.
			if j < len(line) && line[j] == '(' {
				*depth = 1
				j++
				i = j
				continue
			}
			i = j
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func isIdentStart(c byte) bool {
	// Non-ASCII bytes are identifier chars too (a multi-byte rune):
	// they only ever extend a name scan.
	return c == '_' || c == '$' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c >= 0x80
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// hasAnnotation reports whether line contains @name as a whole
// annotation name — followed by a non-identifier character or end of
// line — so @EventHandler, @EventListener and @EventSubscriber do not
// match @Event, and a longer annotation is never mistaken for a block
// annotation.
func hasAnnotation(line, name string) bool {
	for i := 0; i+len(name) <= len(line); i++ {
		if line[i:i+len(name)] != name {
			continue
		}
		if i+len(name) == len(line) {
			return true
		}
		c := line[i+len(name)]
		if !isIdentChar(c) && c < 0x80 {
			return true
		}
	}
	return false
}

// scanBlocks finds the @SimpleFunction / @SimpleEvent / @SimpleProperty
// members of one file (or their short aliases @Function / @Event /
// @Property). An annotation on its own line applies to the next
// method declaration; an annotation on the same line as the method also
// works.
//
// The scan works on comment- and string-cleaned lines, so an annotation
// inside a // comment, a /* */ block or a string literal never sets a
// pending kind. A pending annotation expires: the declaration lines
// following it are joined until the parameter list closes (so
// multi-line signatures are seen), and if the joined declaration is
// not a matching block method — a private helper, a field, a class
// declaration — the pending kind is cleared instead of being attributed
// to the next public method.
func scanBlocks(sf SourceFile) []blockDecl {
	decls, _ := scanBlocksDiags(sf)
	return decls
}

// memberNameGuess is a best-effort member name for a signature that
// never closed: the last identifier before the last '(', or the last
// identifier in the text when there is no '('. It is only used in a
// warning message, so a wrong guess is harmless — but a right one
// tells the developer which member the analyzer dropped.
func memberNameGuess(text string) string {
	isIdent := func(c byte) bool {
		return c == '_' || c == '$' ||
			(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9')
	}
	end := len(text)
	if idx := strings.LastIndex(text, "("); idx >= 0 {
		end = idx
	}
	i := end
	for i > 0 && (text[i-1] == ' ' || text[i-1] == '\t') {
		i--
	}
	j := i
	for j > 0 && isIdent(text[j-1]) {
		j--
	}
	if j < i {
		return text[j:i]
	}
	// No identifier right before the paren (e.g. a generic return
	// type still open): fall back to the last identifier anywhere
	// in the text.
	for i := end; i > 0; {
		for i > 0 && !isIdent(text[i-1]) {
			i--
		}
		j := i
		for j > 0 && isIdent(text[j-1]) {
			j--
		}
		if j < i {
			return text[j:i]
		}
	}
	return ""
}

// scanBlocksDiags is scanBlocks plus the diagnostics the scan itself
// produces. scanBlocks keeps the old one-return-value shape for the
// many tests that call it; AnalyzeSources uses this one so a dropped
// signature is reported instead of vanishing silently.
func scanBlocksDiags(sf SourceFile) ([]blockDecl, []Diagnostic) {
	var decls []blockDecl
	var diags []Diagnostic
	className := strings.TrimSuffix(filepath.Base(sf.Path), filepath.Ext(sf.Path))
	pendingKind := ""
	var acc strings.Builder
	accStartLine := 0
	accLines := 0
	// pendingDepth is the brace depth at the start of the line where
	// the pending @Simple* annotation appeared: 1 for a direct
	// member of the top-level component class, 2+ for a member of
	// an inner class / companion object / anonymous class, 0 for a
	// top-level function. The processor only emits enclosed
	// elements of the @DesignerComponent class itself (one level),
	// so a @Simple* deeper than depth 1 is never a block — but the
	// scanner used to attribute it to the outer class, and a rule
	// ERROR on it (e.g. BlockReturnTypeRule) failed a build the
	// processor would have compiled fine. Such members are
	// dropped, like the processor drops them.
	pendingDepth := 0
	inBlockComment := false
	inRawString := ""
	// annoDepth is the open-paren depth of an annotation whose '('
	// opened on an earlier line and has not closed yet (a wrapped
	// description or @DesignerProperty): stripAnnotationsDepth
	// carries it across lines so the member stays visible.
	// annoRaw is the same idea for a multi-line literal inside that
	// annotation: `"""`, an Xtend template string, or a multi-line
	// `"..."` string — "" when no literal is open. Without it the
	// closing line's quotes swallow the ')' and the member after
	// the annotation goes invisible (P1-6, P1-03).
	annoDepth := 0
	annoRaw := ""
	// braceDepth is the brace depth at the start of the current line:
	// only a class declaration at depth 0 sets the component name
	// (see the class tracking below).
	braceDepth := 0

	parenDepth := func(s string) int {
		depth := 0
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		return depth
	}
	// clearPending drops a pending annotation that did not attach to a
	// block declaration.
	clearPending := func() {
		pendingKind = ""
		pendingDepth = 0
		acc.Reset()
		accLines = 0
		annoDepth = 0
		annoRaw = ""
	}
	// tryMatch runs the declaration regexes on the accumulated text.
	tryMatch := func(text string, line int) (blockDecl, bool) {
		if sf.Lang == "xtend" {
			if m := xtendDefRe.FindStringSubmatch(text); m != nil {
				ret := strings.TrimSpace(m[1])
				types, names := javaParams(stripXtendDefaults(m[3]))
				return blockDecl{
					Class: className, Kind: pendingKind, Name: m[2],
					ReturnType: ret, Params: types, ParamNames: names,
					File: sf.Path, Line: line,
				}, true
			}
			return blockDecl{}, false
		}
		if sf.Lang == "java" {
			if m := javaMethodRe.FindStringSubmatch(text); m != nil {
				ret, name, params := strings.TrimSpace(m[1]), m[2], m[3]
				// No constructor check here: javaMethodRe requires
				// a return type AND a method name, so a real
				// constructor ("public Widget(...)") can never
				// match it. Dropping ret == className used to
				// also drop real methods returning the own type
				// (factory methods like "public static Widget
				// create(...)"), hiding them from every rule.
				types, names := javaParams(params)
				return blockDecl{
					Class: className, Kind: pendingKind, Name: name,
					ReturnType: ret, Params: types, ParamNames: names,
					File: sf.Path, Line: line,
				}, true
			}
			return blockDecl{}, false
		}
		if m := ktFunRe.FindStringSubmatch(text); m != nil {
			ret := strings.TrimSpace(m[3])
			if ret == "" {
				ret = "Unit"
			}
			types, names := kotlinParams(m[2])
			return blockDecl{
				Class: className, Kind: pendingKind, Name: m[1],
				ReturnType: ret, Params: types, ParamNames: names,
				File: sf.Path, Line: line,
			}, true
		}
		return blockDecl{}, false
	}

	for i, rawLine := range sf.Lines {
		line, nextBlock, nextRaw := cleanCodeLine(rawLine, inBlockComment, inRawString)
		inBlockComment, inRawString = nextBlock, nextRaw

		// Track the enclosing class (one component per file in practice).
		// Only a top-level class declaration sets the component name:
		// the braces of the enclosing class are counted, so an inner
		// class or enum nested inside it cannot hijack every later
		// member's attribution (P2-02). A top-level enum in the same
		// file still sets it when it opens at depth 0 — but a member
		// after it cannot belong to the component class then, so
		// that layout is not a component file at all.
		//
		// lineStartDepth is the depth before this line's braces:
		// a @Simple* annotation on a line of its own and one
		// sharing its method's line both see the member's true
		// nesting (1 = direct member of the component class).
		lineStartDepth := braceDepth
		if braceDepth == 0 {
			if sf.Lang == "java" {
				if m := javaClassRe.FindStringSubmatch(line); m != nil {
					className = m[1]
				}
			} else if m := ktClassRe.FindStringSubmatch(line); m != nil {
				className = m[1]
			}
		}
		braceDepth += strings.Count(line, "{") - strings.Count(line, "}")

		kind := ""
		switch {
		case hasAnnotation(line, "@SimpleFunction"):
			kind = "method"
		case hasAnnotation(line, "@SimpleEvent"):
			kind = "event"
		case hasAnnotation(line, "@SimpleProperty"):
			kind = "property"
		// Short aliases for the same annotations (@Function,
		// @Event, @Property). The long forms are checked first;
		// "@SimpleProperty" does not contain "@Property" (the
		// '@' is not adjacent to the 'P'), so the order is
		// only for readability, not correctness. The match is
		// whole-word: @EventHandler is not @Event.
		case hasAnnotation(line, "@Function"):
			kind = "method"
		case hasAnnotation(line, "@Event"):
			kind = "event"
		case hasAnnotation(line, "@Property"):
			kind = "property"
		}
		if kind != "" {
			// A new annotation replaces any pending one and restarts
			// accumulation (e.g. a @Simple* on a private helper that a
			// second annotation follows).
			pendingKind = kind
			pendingDepth = lineStartDepth
			acc.Reset()
			accLines = 0
			annoDepth = 0
			annoRaw = ""
		}
		if pendingKind == "" {
			continue
		}

		// Annotations on the return type or parameters (e.g.
		// @Options(X.class), @Asset({...})) would break the method
		// regex and the parameter splitter, so they are stripped
		// before matching. The @Simple* kind was already read from
		// the original line above. The strip is stateful across
		// lines: a wrapped annotation's parens may close on a
		// later line (see stripAnnotationsDepth).
		declText := strings.TrimSpace(stripAnnotationsDepth(line, &annoDepth, &annoRaw))
		if declText == "" {
			continue // annotation-only, blank or comment-only line
		}
		if acc.Len() == 0 {
			accStartLine = i + 1
		} else {
			acc.WriteString(" ")
		}
		acc.WriteString(declText)
		accLines++
		text := acc.String()

		// Kotlin var/val property: no parens, complete on its own line.
		if sf.Lang == "kotlin" {
			if m := ktPropertyRe.FindStringSubmatch(text); m != nil {
				typ := strings.TrimSpace(m[2])
				// Cut off a default value, delegation or a custom
				// getter/setter — the type is what the rule checks.
				for _, sep := range []string{" = ", " by ", " get(", " set("} {
					if idx := strings.Index(typ, sep); idx >= 0 {
						typ = strings.TrimSpace(typ[:idx])
					}
				}
				// Depth 1 only: a property of an inner class or
				// companion object is never a block (see
				// pendingDepth above).
				if pendingDepth == 1 {
					decls = append(decls, blockDecl{
						Class: className, Kind: pendingKind, Name: m[1],
						ReturnType: typ, File: sf.Path, Line: accStartLine,
					})
				}
				clearPending()
				continue
			}
		}

		depth := parenDepth(text)
		hasParen := strings.Contains(text, "(")
		complete := false
		if hasParen && depth == 0 {
			complete = true
			if sf.Lang == "kotlin" {
				// A Kotlin return type may sit on the next line
				// (": Type"): keep accumulating when the next
				// non-empty line starts with ':'.
				inBlock := inBlockComment
				inRaw := inRawString
				for j := i + 1; j < len(sf.Lines) && j < i+4; j++ {
					next, nb, nr := cleanCodeLine(sf.Lines[j], inBlock, inRaw)
					inBlock, inRaw = nb, nr
					next = strings.TrimSpace(next)
					if next == "" {
						continue
					}
					if strings.HasPrefix(next, ":") {
						complete = false
					}
					break
				}
			}
		} else if !hasParen {
			// No parens at all: a field, a class declaration or a
			// lone brace — not a block method, so the annotation
			// expires here instead of attaching to the next method.
			trimmed := strings.TrimSpace(text)
			if strings.HasSuffix(trimmed, ";") || strings.HasSuffix(trimmed, "{") ||
				strings.HasSuffix(trimmed, "}") || javaClassRe.MatchString(text) || ktClassRe.MatchString(text) {
				complete = true
			}
		}
		if accLines > 25 {
			// Runaway guard: a signature never closes. It used to
			// vanish silently here, so a 26-line method simply
			// never reached any source rule. Warn instead, naming
			// the member (best-effort) and the line it started on.
			name := memberNameGuess(text)
			if name == "" {
				name = "unknown member"
			}
			diags = append(diags, Diagnostic{
				Level:      "WARNING",
				Rule:       "LongSignature",
				Message:    fmt.Sprintf("signature of %q starting at line %d ran past 25 lines without closing, so the analyzer dropped it — no source rule checked this member", name, accStartLine),
				File:       fmt.Sprintf("%s:%d", sf.Path, accStartLine),
				Suggestion: "put the method signature on fewer lines, or check for an unclosed parenthesis in the parameter list",
			})
			clearPending()
			continue
		}
		if !complete {
			continue
		}
		if d, ok := tryMatch(text, accStartLine); ok && pendingDepth == 1 {
			decls = append(decls, d)
		}
		// Matched or not, the annotation is consumed: a non-matching
		// declaration (private helper, field, constructor) must not
		// leak onto the next public method.
		clearPending()
	}
	return decls, diags
}

// splitParams splits a parameter list on commas at bracket depth 0, so
// Map<String, Integer> stays one parameter — and so do annotations with
// commas in their arguments, e.g. @Asset({".png", ".jpg"}).
func splitParams(list string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(list); i++ {
		ch := list[i]
		if ch == '"' || ch == '\'' {
			// Skip a string or char literal so a comma inside one
			// cannot split — including ',' in a char literal and
			// commas inside a Kotlin """ raw string (whose
			// contents may hold quotes via ${...} templates).
			end, _ := skipQuoted(list, i)
			i = end - 1
			continue
		}
		switch ch {
		case '<', '(', '{':
			depth++
		case '>', ')', '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, list[start:i])
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(list[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

// javaParams splits a Java parameter list into parallel type and name
// slices ("Type name", "final Type name", "String... values"). A part
// with no name (a lone type) contributes a type with an empty name, so
// the two slices stay aligned.
func javaParams(list string) (types, names []string) {
	for _, p := range splitParams(list) {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// Annotations on a parameter (@Options, @Asset, ...) are not
		// part of its type. (The declaration line is usually stripped
		// already; this covers multi-line declarations too.)
		p = strings.TrimSpace(stripAnnotations(p))
		if p == "" {
			continue
		}
		// "Type name" or "final Type name": the type is everything
		// except the last word.
		fields := strings.Fields(p)
		if len(fields) < 2 {
			types = append(types, strings.TrimSuffix(strings.TrimSpace(p), "..."))
			names = append(names, "")
			continue
		}
		t := strings.Join(fields[:len(fields)-1], " ")
		t = strings.TrimPrefix(t, "final ")
		types = append(types, strings.TrimSuffix(strings.TrimSpace(t), "..."))
		names = append(names, strings.TrimPrefix(strings.TrimSuffix(fields[len(fields)-1], "..."), "..."))
	}
	return types, names
}

// stripXtendDefaults drops "= default" values from an Xtend parameter
// list ("String name = \"x\"" -> "String name"), so javaParams sees
// the type and name instead of taking the default value for the name.
// The '=' is found outside string/template literals, so a default
// containing '=' (or '==') is not cut in the wrong place.
func stripXtendDefaults(list string) string {
	var parts []string
	for _, p := range splitParams(list) {
		cut := -1
		for i := 0; i < len(p); {
			c := p[i]
			if c == '"' || c == '\'' {
				end, _ := skipQuoted(p, i)
				i = end
				continue
			}
			if c == '=' && (i+1 >= len(p) || p[i+1] != '=') && (i == 0 || p[i-1] != '=') {
				cut = i
				break
			}
			i++
		}
		if cut >= 0 {
			p = p[:cut]
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}

// kotlinParams splits a Kotlin parameter list into parallel type and
// name slices ("name: Type", "name: Type = default"). A part with no
// colon contributes a type with an empty name, so the two slices stay
// aligned.
func kotlinParams(list string) (types, names []string) {
	for _, p := range splitParams(list) {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// Annotations on a parameter are not part of its type.
		p = strings.TrimSpace(stripAnnotations(p))
		if p == "" {
			continue
		}
		// "name: Type" or "name: Type = default"
		idx := strings.Index(p, ":")
		if idx < 0 {
			types = append(types, strings.TrimSpace(p))
			names = append(names, "")
			continue
		}
		t := strings.TrimSpace(p[idx+1:])
		if eq := strings.Index(t, "="); eq >= 0 {
			t = strings.TrimSpace(t[:eq])
		}
		types = append(types, t)
		// The name may carry parameter modifiers — `vararg items`,
		// `crossinline cb`, `noinline cb` — which are not part of
		// the name: strip leading modifiers so the naming rule
		// (and the dispatchEvent sequential check) see the real
		// parameter name instead of warning about "vararg items"
		// with the identical string as its own suggestion.
		name := strings.TrimSpace(p[:idx])
		fields := strings.Fields(name)
		for len(fields) > 1 && kotlinParamModifier[fields[0]] {
			fields = fields[1:]
		}
		names = append(names, strings.Join(fields, " "))
	}
	return types, names
}

// kotlinParamModifier is the set of modifiers that may precede a
// Kotlin parameter name and must not leak into it.
var kotlinParamModifier = map[string]bool{
	"vararg": true, "crossinline": true, "noinline": true,
	"actual": true, "expect": true,
}

// --- Yail type check ---------------------------------------------------
//
// Mirrors yailTypeOf in the annotation processor (which mirrors App
// Inventor's ComponentProcessor.javaTypeToYailType): these are the raw
// types that can become a block. Anything else makes the processor
// throw "Can't convert type X to YAIL type".
//
// One case the mirror needs help with: user-defined option-list enums.
// The processor accepts any enum implementing OptionList (it becomes a
// <Type>Enum block type with a dropdown helper), but the Java type name
// (e.g. AdSize) is not a primitive, a component, or an MIT common type,
// so a plain name check would reject it. collectOptionListEnums recovers
// those enums from the project's own sources so the rule agrees with
// the processor instead of blocking exactly the types the helper system
// is built for.

var (
	javaEnumRe = regexp.MustCompile(`\benum\s+([\p{L}\p{N}_]+)`)
	ktEnumRe   = regexp.MustCompile(`\benum\s+class\s+([\p{L}\p{N}_]+)`)
	enumPkgRe  = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)`)
)

// MIT OptionList, the only interface that makes an enum a helper-block
// dropdown: com.google.appinventor.components.common.OptionList
// (verified against appinventor-sources). Any other package's OptionList
// must not count — a bare "OptionList" is MIT's when the file imports
// it (directly or via the package wildcard), or when no import says
// otherwise; see isMITOptionListRef.
const mitOptionListName = "com.google.appinventor.components.common.OptionList"

var (
	// An interface declaration: the name is group 1, the header after
	// it (generics, extends/: list) runs to the opening brace.
	javaInterfaceRe = regexp.MustCompile(`\binterface\s+([\p{L}\p{N}_]+)`)
	ktInterfaceRe   = regexp.MustCompile(`\binterface\s+([\p{L}\p{N}_]+)`)
)

// sourceIface is one interface declared in the project's own sources:
// its name, its package, the file that declares it (for resolving what
// a bare name in its extends list means) and its super-interfaces as
// written.
type sourceIface struct {
	name   string
	fq     string
	supers []string
	file   *sourceFileInfo
}

// sourceFileInfo is one project source file reduced to what the
// OptionList walk needs: its package, its imports and the interfaces
// it declares.
type sourceFileInfo struct {
	pkg     string
	imports []string
}

// cleanedSourceText returns a file's lines with comments and
// string/char literal contents stripped (one cleaned line per source
// line, joined with newlines), for collectors whose regexes must not
// see commented-out declarations or text inside strings — e.g. a
// commented-out `enum OldSize implements OptionList` must not make
// OldSize a block type.
func cleanedSourceText(lines []string) string {
	var b strings.Builder
	inBlock := false
	inRaw := ""
	for _, line := range lines {
		code, next, nextRaw := cleanCodeLine(line, inBlock, inRaw)
		inBlock, inRaw = next, nextRaw
		b.WriteString(code)
		b.WriteString("\n")
	}
	return b.String()
}

// collectOptionListEnums finds enums declared in the project's own
// sources that implement MIT's OptionList, directly or through an
// intermediate interface (e.g. `interface MyOptions extends
// OptionList<String>` + `enum Foo implements MyOptions`). It walks the
// interface hierarchy recursively — a direct-only check missed exactly
// those enums. depOptionIfaces holds the simple and fully-qualified
// names of interfaces from dependency jars that extend OptionList (see
// collectDepJarOptionEnums), so an enum implementing a dep-jar
// intermediate interface is recognised too. It returns both the simple
// name and the fully-qualified name, so a block type written either way
// is recognised. The second return reports whether any
// implemented/extended interface reference could not be resolved to
// MIT's OptionList or to an interface declared in the project's own
// sources: with empty depOptionIfaces such a reference might still
// name a dep-jar OptionList interface, so the caller cannot conclude
// the result is complete without scanning the jars (see
// SourceContext.DepOptionEnums).
func collectOptionListEnums(files []SourceFile, depOptionIfaces map[string]bool) (map[string]bool, bool) {
	found := make(map[string]bool)
	infos := make([]*sourceFileInfo, len(files))
	ifacesByFQ := make(map[string]*sourceIface)
	var ifacesBySimple map[string][]*sourceIface = make(map[string][]*sourceIface)
	type enumDecl struct {
		name string
		pkg  string
		impl []string
		file *sourceFileInfo
	}
	var enums []enumDecl
	for i, f := range files {
		text := cleanedSourceText(f.Lines)
		info := &sourceFileInfo{pkg: "", imports: f.Imports}
		if m := enumPkgRe.FindStringSubmatch(text); m != nil {
			info.pkg = m[1]
		}
		infos[i] = info
		ifaceRe := javaInterfaceRe
		if f.Lang == "kotlin" {
			ifaceRe = ktInterfaceRe
		}
		for _, m := range ifaceRe.FindAllStringSubmatchIndex(text, -1) {
			name := text[m[2]:m[3]]
			rest := text[m[1]:]
			if brace := strings.Index(rest, "{"); brace >= 0 {
				rest = rest[:brace]
			}
			d := &sourceIface{name: name, fq: name, supers: superList(rest, f.Lang, "extends"), file: info}
			if info.pkg != "" {
				d.fq = info.pkg + "." + name
			}
			ifacesByFQ[d.fq] = d
			ifacesBySimple[name] = append(ifacesBySimple[name], d)
		}
		enumRe := javaEnumRe
		if f.Lang == "kotlin" {
			enumRe = ktEnumRe
		}
		for _, m := range enumRe.FindAllStringSubmatchIndex(text, -1) {
			name := text[m[2]:m[3]]
			// The declaration header runs to the opening brace; the
			// implemented interfaces can only appear there, never in
			// the enum body.
			rest := text[m[1]:]
			if brace := strings.Index(rest, "{"); brace >= 0 {
				rest = rest[:brace]
			}
			keyword := "implements"
			if f.Lang == "kotlin" {
				keyword = ""
			}
			enums = append(enums, enumDecl{name: name, pkg: info.pkg, impl: superList(rest, f.Lang, keyword), file: info})
		}
	}
	// Fixpoint: an interface is an OptionList interface when it extends
	// MIT's OptionList, or extends another OptionList interface, or is
	// one from a dependency jar.
	isOptionListIface := map[string]bool{}
	// unresolved is set when a reference names neither MIT's
	// OptionList, nor an interface declared in the project's own
	// sources, nor (when given) a dep-jar OptionList interface —
	// with empty depOptionIfaces such a reference might still be
	// one, so the caller must not treat the result as complete.
	// A reference that resolves to a source interface is never
	// unresolved, even while the fixpoint below is still
	// deciding whether that interface is an OptionList one.
	unresolved := false
	resolvesToOptionList := func(ref string, file *sourceFileInfo) bool {
		if isMITOptionListRef(ref, file) {
			return true
		}
		cands := resolveIfaceRef(ref, file, ifacesByFQ, ifacesBySimple)
		for _, cand := range cands {
			if isOptionListIface[cand.fq] {
				return true
			}
		}
		if depOptionIfaces[ref] {
			return true
		}
		if len(cands) == 0 {
			unresolved = true
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		for _, d := range ifacesByFQ {
			if isOptionListIface[d.fq] {
				continue
			}
			for _, sup := range d.supers {
				if resolvesToOptionList(sup, d.file) {
					isOptionListIface[d.fq] = true
					changed = true
					break
				}
			}
		}
	}
	for _, e := range enums {
		isOption := false
		for _, ref := range e.impl {
			if resolvesToOptionList(ref, e.file) {
				isOption = true
				break
			}
		}
		if !isOption {
			continue
		}
		found[e.name] = true
		if e.pkg != "" {
			found[e.pkg+"."+e.name] = true
		}
	}
	return found, unresolved
}

// isMITOptionListRef reports whether a type reference as written in
// source names MIT's OptionList. A fully-qualified reference must be
// exactly com.google.appinventor.components.common.OptionList; a bare
// "OptionList" is MIT's when the file imports it (directly or via the
// package wildcard), or when no import says otherwise — real code that
// writes a bare OptionList without importing MIT's does not compile,
// so there is no real program to false-positive on. A bare
// "OptionList" with a different package's OptionList imported is NOT
// MIT's.
func isMITOptionListRef(ref string, file *sourceFileInfo) bool {
	base := cleanTypeRef(ref)
	if base == mitOptionListName {
		return true
	}
	if base != "OptionList" {
		return false
	}
	for _, imp := range file.imports {
		if imp == mitOptionListName || imp == "com.google.appinventor.components.common.*" {
			return true
		}
	}
	for _, imp := range file.imports {
		if strings.HasSuffix(imp, ".OptionList") {
			return false
		}
	}
	// No import says otherwise: lenient, as before — real code that
	// writes a bare OptionList without importing MIT's does not
	// compile, so there is no real program to false-positive on.
	return true
}

// resolveIfaceRef finds the project interfaces a reference as written
// in source could mean, in the file that writes it: a fully-qualified
// name looks up directly; a simple name follows the file's import, then
// the file's own package, then a unique project-wide match. An empty
// result means the interface is not declared in the project's sources
// (it may come from a dependency jar — the caller checks that set).
func resolveIfaceRef(ref string, file *sourceFileInfo, byFQ map[string]*sourceIface, bySimple map[string][]*sourceIface) []*sourceIface {
	base := cleanTypeRef(ref)
	if base == "" {
		return nil
	}
	if strings.Contains(base, ".") {
		if d, ok := byFQ[base]; ok {
			return []*sourceIface{d}
		}
		return nil
	}
	for _, imp := range file.imports {
		if strings.HasSuffix(imp, "."+base) {
			if d, ok := byFQ[imp]; ok {
				return []*sourceIface{d}
			}
			return nil
		}
	}
	if file.pkg != "" {
		if d, ok := byFQ[file.pkg+"."+base]; ok {
			return []*sourceIface{d}
		}
	}
	return bySimple[base]
}

// superList returns the interface refs in a declaration header (the
// text between the type name and the opening brace). Java uses
// "implements" (enums) or "extends" (interfaces), Kotlin a ':'
// supertype list; keyword is "" for Kotlin. An empty result means the
// type declares no super-interfaces.
func superList(header, lang, keyword string) []string {
	rest := header
	if lang == "kotlin" {
		// The first ':' at nesting depth 0 starts the supertype list;
		// anything before it is the primary constructor (whose
		// parameters may themselves contain ':').
		if idx := topLevelColon(rest); idx < 0 {
			return nil
		} else {
			rest = rest[idx+1:]
		}
	} else {
		if idx := keywordIndex(rest, keyword); idx < 0 {
			return nil
		} else {
			rest = rest[idx+len(keyword):]
		}
	}
	var refs []string
	for _, p := range splitTopLevel(rest, ',') {
		if name := cleanTypeRef(p); name != "" {
			refs = append(refs, name)
		}
	}
	return refs
}

// topLevelColon returns the index of the first ':' in s that is not
// nested inside <...>, (...) or [...], or -1.
func topLevelColon(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<', '(', '[':
			depth++
		case '>', ')', ']':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// keywordIndex returns the index of keyword as a whole word in s, or -1.
func keywordIndex(s, keyword string) int {
	for i := 0; i+len(keyword) <= len(s); i++ {
		if s[i:i+len(keyword)] != keyword {
			continue
		}
		beforeOK := i == 0 || !isIdentChar(s[i-1])
		afterOK := i+len(keyword) == len(s) || !isIdentChar(s[i+len(keyword)])
		if beforeOK && afterOK {
			return i
		}
	}
	return -1
}

func isIdentChar(c byte) bool {
	return c == '_' || c == '$' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// splitTopLevel splits s on sep, ignoring separators nested inside
// <...>, (...) or [...] — so a generic like Map<String, Integer> stays
// one piece.
func splitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<', '(', '[':
			depth++
		case '>', ')', ']':
			if depth > 0 {
				depth--
			}
		default:
			if s[i] == sep && depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// cleanTypeRef reduces a type reference as written in source to its
// base name: leading annotations and generic arguments are stripped,
// so "MyOptions<String>" becomes "MyOptions" and "@Foo
// com.other.OptionList" becomes "com.other.OptionList".
func cleanTypeRef(s string) string {
	s = strings.TrimSpace(s)
	for strings.HasPrefix(s, "@") {
		s = strings.TrimSpace(s[1:])
		i := 0
		for i < len(s) && isIdentChar(s[i]) {
			i++
		}
		s = strings.TrimSpace(s[i:])
		if strings.HasPrefix(s, "(") {
			if end := strings.Index(s, ")"); end >= 0 {
				s = strings.TrimSpace(s[end+1:])
			} else {
				break
			}
		}
	}
	if i := strings.IndexAny(s, "<( \t"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// MIT component base types that an extension-defined component class
// extends. The processor (round-3 P1-15) resolves such subclasses
// dynamically instead of consulting a hardcoded list; without the
// matching set here the analyzer rejected exactly the types the
// processor accepts ("type 'MyComp', which cannot be a block").
var componentBaseNames = map[string]bool{
	"Component":                  true,
	"AndroidNonvisibleComponent": true,
	"AndroidViewComponent":       true,
	"VisibleComponent":           true,
}

var (
	javaClassExtendsRe = regexp.MustCompile(`\bclass\s+([\p{L}\p{N}_]+)(?:\s*<[^>]*>)?(?:\s+extends\s+([\p{L}\p{N}_.]+))?`)
	// Kotlin class names only: the supertype follows an optional
	// type-parameter list and an optional primary-constructor
	// parameter list, which a plain regex cannot skip (balanced
	// parens) — see ktClassSupertype.
	ktClassNameRe = regexp.MustCompile(`\bclass\s+([\p{L}\p{N}_]+)`)
)

// isKtIdentChar reports whether c can appear in a Kotlin identifier
// (ASCII fast path; non-ASCII bytes are treated as identifier chars,
// which is safe here — they only extend a name scan).
func isKtIdentChar(c byte) bool {
	return c == '_' || c == '$' || (c >= '0' && c <= '9') ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

// skipKtBalanced returns the index just past the bracket matching the
// opener at i, skipping over string/char literals, backtick identifiers
// and comments so a bracket inside any of those cannot close the group
// early. Returns len(text) when the group never closes.
func skipKtBalanced(text string, i int, open, close byte) int {
	depth := 0
	n := len(text)
	for i < n {
		c := text[i]
		switch {
		case c == '/' && i+1 < n && text[i+1] == '/':
			for i < n && text[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && text[i+1] == '*':
			d := 1
			i += 2
			for i < n && d > 0 {
				if text[i] == '/' && i+1 < n && text[i+1] == '*' {
					d++
					i += 2
				} else if text[i] == '*' && i+1 < n && text[i+1] == '/' {
					d--
					i += 2
				} else {
					i++
				}
			}
		case c == '`':
			i++
			for i < n && text[i] != '`' {
				i++
			}
			if i < n {
				i++
			}
		case c == '"':
			if i+2 < n && text[i+1] == '"' && text[i+2] == '"' {
				// Raw string: runs to the next """.
				i += 3
				for i < n {
					if text[i] == '"' && i+2 < n && text[i+1] == '"' && text[i+2] == '"' {
						i += 3
						break
					}
					i++
				}
			} else {
				i++
				for i < n && text[i] != '"' {
					if text[i] == '\\' {
						i++
					}
					i++
				}
				if i < n {
					i++
				}
			}
		case c == '\'':
			i++
			for i < n && text[i] != '\'' {
				if text[i] == '\\' {
					i++
				}
				i++
			}
			if i < n {
				i++
			}
		case c == open:
			depth++
			i++
		case c == close:
			depth--
			i++
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return n
}

// ktClassSupertype scans a Kotlin class header starting just past the
// class name (index i) and returns the first supertype name, or "".
// It skips an optional type-parameter list, optional annotations and
// an explicit `constructor` keyword, and the optional
// primary-constructor parameter list — `class Foo(container: ...) :
// AndroidNonvisibleComponent(...)` — before reading the supertype
// after `:`. A regex cannot do this: the constructor list holds
// balanced parens (and may hold nested calls in default values).
func ktClassSupertype(text string, i int) string {
	n := len(text)
	skipWS := func() {
		for i < n {
			switch text[i] {
			case ' ', '\t', '\n', '\r':
				i++
			default:
				return
			}
		}
	}
	skipWS()
	if i < n && text[i] == '<' {
		i = skipKtBalanced(text, i, '<', '>')
		skipWS()
	}
	for {
		skipWS()
		if i < n && text[i] == '@' {
			i++
			for i < n && (isKtIdentChar(text[i]) || text[i] == '.') {
				i++
			}
			skipWS()
			if i < n && text[i] == '(' {
				i = skipKtBalanced(text, i, '(', ')')
			}
			continue
		}
		if i+len("constructor") <= n && text[i:i+len("constructor")] == "constructor" &&
			(i+len("constructor") == n || !isKtIdentChar(text[i+len("constructor")])) {
			i += len("constructor")
			continue
		}
		break
	}
	skipWS()
	if i < n && text[i] == '(' {
		i = skipKtBalanced(text, i, '(', ')')
		skipWS()
	}
	if i < n && text[i] == ':' {
		i++
		skipWS()
		start := i
		for i < n && (isKtIdentChar(text[i]) || text[i] == '.') {
			i++
		}
		return text[start:i]
	}
	return ""
}

// collectProjectComponentTypes finds classes declared in the project's
// own sources that extend a MIT component base type, directly or
// through another project component class, so a block type naming an
// extension-defined component is recognised. It returns both the simple
// name and the fully-qualified name, like collectOptionListEnums.
func collectProjectComponentTypes(files []SourceFile) map[string]bool {
	type decl struct {
		name, super, pkg string
	}
	var decls []decl
	for _, f := range files {
		text := cleanedSourceText(f.Lines)
		pkg := ""
		if m := enumPkgRe.FindStringSubmatch(text); m != nil {
			pkg = m[1]
		}
		if f.Lang == "kotlin" {
			for _, m := range ktClassNameRe.FindAllStringSubmatchIndex(text, -1) {
				decls = append(decls, decl{name: text[m[2]:m[3]], super: ktClassSupertype(text, m[1]), pkg: pkg})
			}
			continue
		}
		for _, m := range javaClassExtendsRe.FindAllStringSubmatch(text, -1) {
			decls = append(decls, decl{name: m[1], super: m[2], pkg: pkg})
		}
	}
	simple := func(s string) string {
		if i := strings.LastIndex(s, "."); i >= 0 {
			return s[i+1:]
		}
		return s
	}
	isComponent := map[string]bool{}
	// Fixpoint: a class is a component when its superclass is a MIT
	// base or an already-known project component class.
	for changed := true; changed; {
		changed = false
		for _, d := range decls {
			if isComponent[d.name] || d.super == "" {
				continue
			}
			if componentBaseNames[simple(d.super)] || isComponent[simple(d.super)] {
				isComponent[d.name] = true
				changed = true
			}
		}
	}
	found := make(map[string]bool)
	for _, d := range decls {
		if !isComponent[d.name] {
			continue
		}
		found[d.name] = true
		if d.pkg != "" {
			found[d.pkg+"."+d.name] = true
		}
	}
	return found
}

// collectDepJarOptionEnums finds OptionList enums in dependency jars:
// every .jar in the project's deps/ directory, every jar on the
// AIXFY_DEPENDENCY_CLASSPATH, and every jar in extraJars — the resolved
// compile classpath the build passes in. The env var alone is not
// enough: build.go sets it only as the javac child-process env, so at
// analyzer time (which runs before compilation) it is empty unless the
// user exported it in their shell, and dep-jar enums were never seen.
// extraJars is the fix for that: the build computes the classpath from
// the sync state and hands it over directly. It returns two sets: the
// OptionList enums, and the interfaces that extend OptionList (an enum
// may implement one of those instead of OptionList itself — see
// collectOptionListEnums). A class counts when it is an enum (ACC_ENUM)
// and implements com.google.appinventor.components.common.OptionList,
// directly or through super-interfaces — exactly what the processor
// checks at runtime when it loads the enum (OptionListData). This is
// how an enum from a dependency jar, whose name need not end in "Enum"
// (e.g. HelperTest3's DepEnum), is accepted. Both sets hold the simple
// and the fully-qualified name.
func collectDepJarOptionEnums(fs *services.FileService, extraJars []string) (map[string]bool, map[string]bool) {
	enums := make(map[string]bool)
	ifaces := make(map[string]bool)
	var jars []string
	seen := make(map[string]bool)
	addJar := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			jars = append(jars, p)
		}
	}
	if cp := os.Getenv("AIXFY_DEPENDENCY_CLASSPATH"); cp != "" {
		for _, p := range strings.Split(cp, string(filepath.ListSeparator)) {
			addJar(p)
		}
	}
	if fs != nil {
		if entries, err := filepath.Glob(filepath.Join(fs.LocalDepsDir(), "*.jar")); err == nil {
			for _, p := range entries {
				addJar(p)
			}
		}
	}
	for _, p := range extraJars {
		addJar(p)
	}
	if len(jars) == 0 {
		return enums, ifaces
	}
	set := scanDepJarsCached(fs, jars)
	resolve := func(name string) (classInfo, bool) {
		ci, ok := set.byName[name]
		return ci, ok
	}
	for _, ci := range set.byName {
		if ci.isEnum {
			if name, ok := parseClassOptionEnumFromInfo(ci, resolve); ok {
				registerClassNames(enums, name)
			}
		} else if ci.isInterface {
			if classImplementsOptionList(ci, resolve, map[string]bool{}) {
				registerClassNames(ifaces, strings.ReplaceAll(ci.name, "/", "."))
			}
		}
	}
	return enums, ifaces
}

// registerClassNames records a dotted class name under its simple
// forms: the part after the last '.', and — for a nested class, whose
// binary name carries '$' (com.example.Outer$Inner) — the part after
// '$', so a source type written Outer.Inner matches through the same
// simple-name fallback yailTypeOK uses for project-source enums.
func registerClassNames(found map[string]bool, name string) {
	found[name] = true
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		found[name[idx+1:]] = true
	}
	if idx := strings.LastIndex(name, "$"); idx >= 0 {
		found[name[idx+1:]] = true
	}
}

// jarClassSet is the parsed header of every class in the scanned jars,
// keyed by binary name, so interface hierarchies can be walked across
// jars without re-reading anything.
type jarClassSet struct {
	byName map[string]classInfo
}

// scanDepJars parses the header of every .class file in every jar. A
// class that appears in more than one jar keeps the first jar's copy,
// like a classpath: the earlier jar shadows the later one. The build
// path goes through scanDepJarsCached (depjar_cache.go); this
// uncached form stays for tests.
func scanDepJars(jars []string) *jarClassSet {
	set := &jarClassSet{byName: make(map[string]classInfo)}
	for _, jarPath := range jars {
		classes, ok := scanOneDepJar(jarPath)
		if !ok {
			continue
		}
		for _, ci := range classes {
			if _, exists := set.byName[ci.name]; !exists {
				set.byName[ci.name] = ci
			}
		}
	}
	return set
}

// parseClassOptionEnum reports the fully-qualified name of a .class
// file when it is an enum implementing OptionList, and false otherwise.
// resolve loads the parsed header of a class by binary name (e.g. from
// the same jar) so super-interfaces can be walked: an enum that
// implements an intermediate interface which itself extends OptionList
// counts. With a nil resolve only direct interfaces are checked.
func parseClassOptionEnum(data []byte, resolve func(string) (classInfo, bool)) (string, bool) {
	ci, ok := parseClassInfo(data)
	if !ok || !ci.isEnum {
		return "", false
	}
	return parseClassOptionEnumFromInfo(ci, resolve)
}

// parseClassOptionEnumFromInfo is parseClassOptionEnum for an already
// parsed class header.
func parseClassOptionEnumFromInfo(ci classInfo, resolve func(string) (classInfo, bool)) (string, bool) {
	if !ci.isEnum {
		return "", false
	}
	if !classImplementsOptionList(ci, resolve, map[string]bool{}) {
		return "", false
	}
	return strings.ReplaceAll(ci.name, "/", "."), true
}

// classImplementsOptionList walks the interface hierarchy of ci: true
// when MIT's OptionList appears among its direct or transitive
// super-interfaces. resolve loads a super-interface's parsed header by
// binary name; a nil resolve means direct interfaces only. visited
// guards against cyclic hierarchies.
func classImplementsOptionList(ci classInfo, resolve func(string) (classInfo, bool), visited map[string]bool) bool {
	const optionListBinary = "com/google/appinventor/components/common/OptionList"
	for _, iface := range ci.ifaces {
		if iface == optionListBinary {
			return true
		}
		if resolve == nil || visited[iface] {
			continue
		}
		visited[iface] = true
		super, ok := resolve(iface)
		if !ok {
			continue
		}
		if classImplementsOptionList(super, resolve, visited) {
			return true
		}
	}
	return false
}

// classInfo is the parsed header of a .class file: its binary name,
// whether it is an enum or an interface, and its direct interfaces
// (binary names).
type classInfo struct {
	name        string
	isEnum      bool
	isInterface bool
	ifaces      []string
}

// parseClassInfo parses only the constant pool, access flags and
// interfaces of a .class file — enough to answer the OptionList
// question without a JVM.
func parseClassInfo(data []byte) (classInfo, bool) {
	var ci classInfo
	rd := &classReader{data: data}
	if magic, ok := rd.u4(); !ok || magic != 0xCAFEBABE {
		return ci, false
	}
	if _, ok := rd.u2(); !ok { // minor version
		return ci, false
	}
	if _, ok := rd.u2(); !ok { // major version
		return ci, false
	}
	cpCount, ok := rd.u2()
	if !ok || cpCount < 1 {
		return ci, false
	}
	// Constant pool entries: utf8 strings (tag 1) and class refs
	// (tag 7 -> name index). Everything else is skipped by size.
	utf8s := make(map[int]string)
	classNames := make(map[int]int) // cp index -> utf8 cp index
	for i := 1; i < cpCount; i++ {
		tag, ok := rd.u1()
		if !ok {
			return ci, false
		}
		switch tag {
		case 1: // Utf8
			n, ok := rd.u2()
			if !ok || rd.pos+n > len(data) {
				return ci, false
			}
			utf8s[i] = string(data[rd.pos : rd.pos+n])
			rd.pos += n
		case 7: // Class
			nameIdx, ok := rd.u2()
			if !ok {
				return ci, false
			}
			classNames[i] = nameIdx
		case 8: // String
			if _, ok := rd.u2(); !ok {
				return ci, false
			}
		case 9, 10, 11, 12: // Field/Method/InterfaceMethod ref, NameAndType
			if _, ok := rd.u2(); !ok {
				return ci, false
			}
			if _, ok := rd.u2(); !ok {
				return ci, false
			}
		case 3, 4: // Integer, Float
			if _, ok := rd.u4(); !ok {
				return ci, false
			}
		case 5, 6: // Long, Double: occupy two slots
			if _, ok := rd.u4(); !ok {
				return ci, false
			}
			if _, ok := rd.u4(); !ok {
				return ci, false
			}
			i++
		case 15: // MethodHandle
			if _, ok := rd.u1(); !ok {
				return ci, false
			}
			if _, ok := rd.u2(); !ok {
				return ci, false
			}
		case 16: // MethodType
			if _, ok := rd.u2(); !ok {
				return ci, false
			}
		case 17, 18: // Dynamic, InvokeDynamic
			if _, ok := rd.u2(); !ok {
				return ci, false
			}
			if _, ok := rd.u2(); !ok {
				return ci, false
			}
		case 19, 20: // Module, Package
			if _, ok := rd.u2(); !ok {
				return ci, false
			}
		default:
			return ci, false
		}
	}
	access, ok := rd.u2()
	if !ok {
		return ci, false
	}
	const (
		accEnum      = 0x4000
		accInterface = 0x0200
	)
	ci.isEnum = access&accEnum != 0
	ci.isInterface = access&accInterface != 0
	thisClass, ok := rd.u2()
	if !ok {
		return ci, false
	}
	if _, ok := rd.u2(); !ok { // super class
		return ci, false
	}
	ifaceCount, ok := rd.u2()
	if !ok {
		return ci, false
	}
	for k := 0; k < ifaceCount; k++ {
		ifaceIdx, ok := rd.u2()
		if !ok {
			return ci, false
		}
		if nameIdx, exists := classNames[ifaceIdx]; exists {
			ci.ifaces = append(ci.ifaces, utf8s[nameIdx])
		}
	}
	nameIdx, exists := classNames[thisClass]
	if !exists {
		return ci, false
	}
	ci.name = utf8s[nameIdx]
	return ci, true
}

// classReader reads big-endian values from a .class file.
type classReader struct {
	data []byte
	pos  int
}

func (r *classReader) u1() (int, bool) {
	if r.pos+1 > len(r.data) {
		return 0, false
	}
	v := int(r.data[r.pos])
	r.pos++
	return v, true
}

func (r *classReader) u2() (int, bool) {
	if r.pos+2 > len(r.data) {
		return 0, false
	}
	v := int(r.data[r.pos])<<8 | int(r.data[r.pos+1])
	r.pos += 2
	return v, true
}

func (r *classReader) u4() (uint32, bool) {
	if r.pos+4 > len(r.data) {
		return 0, false
	}
	v := uint32(r.data[r.pos])<<24 | uint32(r.data[r.pos+1])<<16 | uint32(r.data[r.pos+2])<<8 | uint32(r.data[r.pos+3])
	r.pos += 4
	return v, true
}

var kotlinTypeMap = map[string]string{
	"Int": "int", "Long": "long", "Float": "float", "Double": "double",
	"Short": "short", "Byte": "byte", "Boolean": "boolean",
	"Char":   "char",
	"String": "String", "Unit": "void", "Any": "Object",
	"List": "java.util.List", "MutableList": "java.util.List",
	"YailList": "YailList", "YailDictionary": "YailDictionary",
	"YailObject": "YailObject",
}

// yailTypeOK reports whether raw is a usable block type. raw is a Java
// type, or a Kotlin type when lang is "kotlin". optionEnums holds the
// simple and fully-qualified names of the project's own OptionList enums
// (see collectOptionListEnums). projectComponents holds the simple and
// fully-qualified names of the project's own Component subclasses
// (see collectProjectComponentTypes).
func yailTypeOK(raw, lang string, imports []string, optionEnums, projectComponents map[string]bool) (bool, string) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return true, ""
	}
	// Arrays are never blocks: use YailList.
	if strings.Contains(t, "[") || strings.HasPrefix(t, "Array<") {
		return false, "arrays cannot be used in blocks — return a YailList instead"
	}
	if lang == "kotlin" {
		switch t {
		case "IntArray", "LongArray", "FloatArray", "DoubleArray",
			"BooleanArray", "ByteArray", "ShortArray", "CharArray":
			return false, "arrays cannot be used in blocks — return a YailList instead"
		}
	}

	nullable := false
	if lang == "kotlin" && strings.HasSuffix(t, "?") {
		nullable = true
		t = strings.TrimSuffix(t, "?")
	}
	// Base type without generics.
	base := t
	if idx := strings.Index(base, "<"); idx >= 0 {
		base = base[:idx]
	}
	base = strings.TrimSpace(base)
	if lang == "kotlin" {
		// Fully-qualified Kotlin spellings ("kotlin.String",
		// "kotlin.collections.List") compile to the same JVM
		// types as the simple names — kotlin.String is a
		// typealias for java.lang.String, kotlin.collections.List
		// for java.util.List — so the processor accepts them.
		// The analyzer used to reject them: the map below only
		// knew the simple names.
		if strings.HasPrefix(base, "kotlin.collections.") {
			base = strings.TrimPrefix(base, "kotlin.collections.")
		} else if strings.HasPrefix(base, "kotlin.") {
			base = strings.TrimPrefix(base, "kotlin.")
		}
		if mapped, ok := kotlinTypeMap[base]; ok {
			if nullable {
				// A nullable primitive compiles to its boxed type
				// (Int? -> Integer), which blocks reject.
				switch mapped {
				case "int", "long", "float", "double", "short", "byte", "boolean":
					return false, fmt.Sprintf("nullable %s compiles to the boxed type, which blocks cannot use — use the non-null type", t+"?")
				}
			}
			base = mapped
		}
	}

	knownGood := false
	switch base {
	case "void", "boolean", "int", "long", "float", "double", "short", "byte",
		"String", "java.lang.String", "Object", "java.lang.Object",
		"Calendar", "java.util.Calendar",
		"YailList", "com.google.appinventor.components.runtime.util.YailList",
		"YailDictionary", "com.google.appinventor.components.runtime.util.YailDictionary",
		"YailObject", "com.google.appinventor.components.runtime.util.YailObject",
		// YailProcedure -> the "procedure" YAIL type: a blocks procedure
		// passed in as a callback, invoked from the extension with
		// procedure.call(...). MIT's ComponentProcessor has the same
		// branch (returning "procedure"), but compares the TypeMirror
		// with a String, so it is dead code there; the processor fork
		// implements the intended mapping, and the analyzer must agree
		// with it instead of rejecting the parameter.
		"YailProcedure", "com.google.appinventor.components.runtime.util.YailProcedure",
		"List", "java.util.List":
		// Still check the generic arguments below: List<HashMap<…>>
		// must fail even though List itself is fine.
		knownGood = true
	}
	if !knownGood {
		// Helper (option) enums: the processor accepts an enum only
		// when it implements OptionList — a bare "Enum" suffix proves
		// nothing (a plain FooEnum is rejected by the processor), so
		// the suffix alone no longer passes. Known OptionList enums
		// come from the project's own sources (collectOptionListEnums)
		// or from dependency jars (collectDepJarOptionEnums).
		knownEnum := optionEnums[base]
		if !knownEnum {
			if idx := strings.LastIndex(base, "."); idx >= 0 {
				knownEnum = optionEnums[base[idx+1:]]
			}
		}
		if !knownEnum {
			// Extension-defined component types from the project's
			// own sources (round-3 P1-15): a class extending a MIT
			// component base is a component type, mirroring the
			// processor's dynamic check. The simple-name fallback
			// covers a fully-qualified spelling.
			if projectComponents[base] {
				knownEnum = true
			} else if idx := strings.LastIndex(base, "."); idx >= 0 {
				knownEnum = projectComponents[base[idx+1:]]
			}
		}
		if !knownEnum {
			// App Inventor component types (e.g. a Button returned
			// by a method) and option types from components.common.
			isComponent := strings.HasPrefix(base, "com.google.appinventor.components.runtime.") ||
				strings.HasPrefix(base, "com.google.appinventor.components.common.")
			if !isComponent {
				for _, imp := range imports {
					runtimeImp := strings.HasPrefix(imp, "com.google.appinventor.components.runtime.") ||
						strings.HasPrefix(imp, "com.google.appinventor.components.common.")
					if !runtimeImp {
						continue
					}
					if strings.HasSuffix(imp, "."+base) {
						isComponent = true
						break
					}
					// A wildcard runtime import also brings the
					// component in: Map is MIT's map component
					// there, not java.util.Map, so it must not
					// get the "use YailDictionary" advice. Known
					// Java collection names stay rejected.
					if strings.HasSuffix(imp, ".*") {
						switch base {
						case "HashMap", "ArrayList", "HashSet", "Set", "Collection", "char",
							"Character", "Boolean", "Integer", "Long", "Float", "Double", "Short", "Byte":
						default:
							isComponent = true
						}
						if isComponent {
							break
						}
					}
				}
			}
			if !isComponent {
				return checkBadType(base)
			}
		}
	}

	// Generic arguments must each be a usable block type too — only
	// the base type used to be checked, so List<HashMap<…>> passed
	// even though the processor rejects the nested HashMap. Array
	// component types are covered the same way (the recursive call
	// rejects anything containing "[").
	if idx := strings.Index(t, "<"); idx >= 0 {
		if end := strings.LastIndex(t, ">"); end > idx {
			for _, arg := range splitParams(t[idx+1 : end]) {
				arg = strings.TrimSpace(arg)
				if arg == "" {
					continue
				}
				// Wildcard bounds ("? extends Foo") are checked by
				// their bound.
				arg = strings.TrimPrefix(arg, "? extends ")
				arg = strings.TrimPrefix(arg, "? super ")
				arg = strings.TrimPrefix(arg, "?")
				arg = strings.TrimSpace(arg)
				if arg == "" {
					continue
				}
				if ok, reason := yailTypeOK(arg, lang, imports, optionEnums, projectComponents); !ok {
					return false, fmt.Sprintf("type %s is not usable inside %s — %s", arg, t, reason)
				}
			}
		}
	}
	return true, ""
}

// checkBadType reports the known-bad families with a specific hint, or
// the generic "cannot turn X into a block type" error.
func checkBadType(base string) (bool, string) {
	switch {
	case base == "char" || base == "Character":
		return false, "char is not a block type — use a String or an int"
	case base == "Boolean" || base == "Integer" || base == "Long" || base == "Float" ||
		base == "Double" || base == "Short" || base == "Byte":
		return false, fmt.Sprintf("boxed %s is not a block type — use the primitive %s", base, strings.ToLower(base))
	case base == "HashMap" || base == "java.util.HashMap" || base == "Map" || base == "java.util.Map":
		return false, "use YailDictionary instead of a Map"
	case base == "ArrayList" || base == "java.util.ArrayList" || base == "HashSet" ||
		base == "java.util.HashSet" || base == "Set" || base == "java.util.Set" ||
		base == "Collection" || base == "java.util.Collection":
		return false, "use YailList instead of a Java collection"
	}
	return false, fmt.Sprintf("App Inventor cannot turn %s into a block type — use a supported type (String, int, boolean, YailList, YailDictionary, YailProcedure, a component, or void)", base)
}

// ==========================================
// 1. Duplicate Block Rule
// ==========================================

type DuplicateBlockRule struct{}

func (r *DuplicateBlockRule) Name() string { return "Duplicate Block Name Check" }

func (r *DuplicateBlockRule) Check(ctx *SourceContext) []Diagnostic {
	var diags []Diagnostic
	seen := make(map[string]blockDecl) // class + kind + lower(name) -> first decl
	// A read/write @SimpleProperty is one getter + one setter with the
	// same name — the standard App Inventor pattern. They are one
	// property, not a duplicate. propSlots tracks the getter/setter
	// seen per property (keyed by exact name). A getter "Text" and a
	// setter "text" are different names to the processor, but they
	// still go through the generic case-insensitive check below (see
	// the getter/setter branch), so a case-only difference warns.
	type propSlot struct {
		getter *blockDecl
		setter *blockDecl
	}
	props := make(map[string]*propSlot) // class + "|" + name
	isVoid := func(t string) bool { return t == "void" || t == "Unit" || t == "" }
	isGetter := func(d blockDecl) bool {
		// An empty ReturnType is a Kotlin property whose type the
		// processor infers (`val Foo = 5`): it is a getter, not a
		// malformed member (FP2-18).
		return len(d.Params) == 0 && (d.ReturnType == "" || !isVoid(d.ReturnType))
	}
	isSetter := func(d blockDecl) bool {
		return len(d.Params) == 1 && isVoid(d.ReturnType)
	}
	dupDiag := func(first, d blockDecl) Diagnostic {
		plural := d.Kind + "s"
		if d.Kind == "property" {
			plural = "properties"
		}
		if first.Name == d.Name {
			return Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("Component '%s' has two %s named '%s' — App Inventor cannot tell them apart.", d.Class, plural, d.Name),
				File:       fmt.Sprintf("%s:%d", d.File, d.Line),
				Suggestion: "Rename one of them so every block name is unique in the component.",
			}
		}
		return Diagnostic{
			Level:      "WARNING",
			Message:    fmt.Sprintf("Component '%s' has %s named '%s' and '%s' — they differ only by case, which is confusing in the blocks editor.", d.Class, plural, first.Name, d.Name),
			File:       fmt.Sprintf("%s:%d", d.File, d.Line),
			Suggestion: "Give them clearly different names.",
		}
	}
	for _, d := range ctx.Decls {
		if d.Kind == "property" && !(isGetter(d) || isSetter(d)) {
			// Neither a valid getter (no parameters, non-void return)
			// nor a valid setter (one parameter, void return): a
			// getter + a non-void setter with the same name used to
			// pass all checks, because the getter was consumed into
			// propSlot and the setter never entered the seen map.
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("Component '%s', property '%s' is neither a valid getter (no parameters, non-void return) nor a valid setter (one parameter, void return) — check its parameters and return type.", d.Class, d.Name),
				File:       fmt.Sprintf("%s:%d", d.File, d.Line),
				Suggestion: "A getter takes no parameters and returns a value; a setter takes one parameter and returns void.",
			})
			// It still counts for duplicate detection, like any
			// other member with this name — but only a case-only
			// difference warns here: an exact same-name match is
			// already an ERROR (this very diagnostic, or the slot
			// duplicate for a valid pair), so it must not be
			// reported a second time.
			key := d.Class + "|" + d.Kind + "|" + strings.ToLower(d.Name)
			if first, exists := seen[key]; exists {
				if first.Name != d.Name {
					diags = append(diags, dupDiag(first, d))
				}
			} else {
				seen[key] = d
			}
			continue
		}
		if d.Kind == "property" && (isGetter(d) || isSetter(d)) {
			key := d.Class + "|" + d.Name
			slot := props[key]
			if slot == nil {
				slot = &propSlot{}
				props[key] = slot
			}
			if isGetter(d) {
				if slot.getter != nil {
					diags = append(diags, dupDiag(*slot.getter, d))
				} else {
					dd := d
					slot.getter = &dd
				}
			} else {
				if slot.setter != nil {
					diags = append(diags, dupDiag(*slot.setter, d))
				} else {
					dd := d
					slot.setter = &dd
				}
			}
			// The generic case-insensitive check still runs for
			// properties: a getter "Text" and a setter "text"
			// are different slots (and different names to the
			// processor), but the blocks editor cannot tell them
			// apart, so they warn here. An exact same-name pair
			// is the normal read/write property and is handled
			// by the slot logic above, so it never warns; an
			// exact same-name, same-slot duplicate already
			// errored above, so it must not warn a second time.
			seenKey := d.Class + "|" + d.Kind + "|" + strings.ToLower(d.Name)
			if first, exists := seen[seenKey]; exists {
				if first.Name != d.Name {
					diags = append(diags, dupDiag(first, d))
				}
			} else {
				seen[seenKey] = d
			}
			continue
		}
		key := d.Class + "|" + d.Kind + "|" + strings.ToLower(d.Name)
		if first, exists := seen[key]; exists {
			diags = append(diags, dupDiag(first, d))
		} else {
			seen[key] = d
		}
	}
	return diags
}

// ==========================================
// 3. Block Return Type Rule
// ==========================================

type BlockReturnTypeRule struct{}

func (r *BlockReturnTypeRule) Name() string { return "Block Return Type Check" }

func isVoidReturn(t string) bool { return t == "void" || t == "Unit" || t == "" }

func (r *BlockReturnTypeRule) Check(ctx *SourceContext) []Diagnostic {
	var diags []Diagnostic
	depEnums, depOptionIfaces := ctx.DepOptionEnums()
	optionEnums, _ := collectOptionListEnums(ctx.Files, depOptionIfaces)
	for name := range depEnums {
		optionEnums[name] = true
	}
	projectComponents := collectProjectComponentTypes(ctx.Files)
	importsByFile := make(map[string][]string)
	langByFile := make(map[string]string)
	for _, f := range ctx.Files {
		importsByFile[f.Path] = f.Imports
		langByFile[f.Path] = f.Lang
	}
	checkOne := func(what, typ, file string, line int) {
		lang := langByFile[file]
		if ok, reason := yailTypeOK(typ, lang, importsByFile[file], optionEnums, projectComponents); !ok {
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("%s uses type '%s', which cannot be a block. %s.", what, typ, reason),
				File:       fmt.Sprintf("%s:%d", file, line),
				Suggestion: "Change the type to one App Inventor supports.",
			})
		}
	}
	for _, d := range ctx.Decls {
		switch d.Kind {
		case "method":
			if d.ReturnType != "" && d.ReturnType != "void" {
				checkOne(fmt.Sprintf("Component '%s', method '%s' return type", d.Class, d.Name), d.ReturnType, d.File, d.Line)
			}
			for i, pt := range d.Params {
				checkOne(fmt.Sprintf("Component '%s', method '%s', parameter %d", d.Class, d.Name, i+1), pt, d.File, d.Line)
			}
		case "event":
			// Events must return void/Unit: a @SimpleEvent returning
			// a value used to get zero diagnostics.
			if d.ReturnType != "" && !isVoidReturn(d.ReturnType) {
				diags = append(diags, Diagnostic{
					Level:      "ERROR",
					Message:    fmt.Sprintf("Component '%s', event '%s' returns '%s', but events must return void.", d.Class, d.Name, d.ReturnType),
					File:       fmt.Sprintf("%s:%d", d.File, d.Line),
					Suggestion: "Change the event to return void (Unit in Kotlin).",
				})
			}
			for i, pt := range d.Params {
				checkOne(fmt.Sprintf("Component '%s', event '%s', parameter %d", d.Class, d.Name, i+1), pt, d.File, d.Line)
			}
		case "property":
			if d.ReturnType != "" && d.ReturnType != "void" {
				checkOne(fmt.Sprintf("Component '%s', property '%s'", d.Class, d.Name), d.ReturnType, d.File, d.Line)
			}
			// Setter parameters are block inputs too — a bad type here
			// must fail with the same clear error as a method parameter
			// instead of surfacing later from the processor.
			for i, pt := range d.Params {
				checkOne(fmt.Sprintf("Component '%s', property '%s', parameter %d", d.Class, d.Name, i+1), pt, d.File, d.Line)
			}
		}
	}
	return diags
}

// 3b. Kotlin @Options Enum Rule (K05 diagnostic) — RETIRED 2026-11-23.
// The rule used to ERROR on @Options naming a project-defined Kotlin
// enum, because kapt ran the processor before kotlinc wrote any
// classes and the processor could never load the enum. The build flow
// changed: kapt now runs stubs-only (aptMode=stubs) and the processor
// runs once afterwards, over the Java sources plus the kapt stubs, so
// the enum class exists by then (see BuildCommand.runProcessorPass).
// The rule's premise is false now, so the rule is deleted, not
// downgraded — keeping it would fail every working KtOptions build.
// The one bounded residual it left (a getter-only Kotlin property
// whose @Options lives only on the return type shipped without a
// helper) is FIXED 2026-11-27: the processor recovers the annotation
// from the compiled class's kotlin.Metadata (see
// helper/KotlinMetadata.kt), so the helper ships now.
// ==========================================
// 4. Min SDK API Rule
// ==========================================

type MinSdkApiRule struct{}

func (r *MinSdkApiRule) Name() string { return "Min SDK API Check" }

// apisByLevel lists Java APIs that do not exist on older Android, with
// the API level they arrived in. Desugar fixes Java 8 *language*
// features (lambdas, default methods); it does not add these *classes*
// to older Android, so using them with a lower min_sdk crashes at
// runtime on old phones. desugar_jdk_libs does NOT change that
// (Batch B2, verified live 2026-11-22): D8 with --desugared-lib
// rewrites the covered ones (desugared=true) to j$.* but bundles no
// j$ implementations, and the j$ classes cannot be bundled into
// AndroidRuntime.jar — D8 refuses to merge j$.* classes with program
// classes, and MIT's build server provides no desugared library.
// The desugared column only records which APIs the bundled 2.1.5
// config (META-INF/desugar/d8/desugar.json) covers, so the
// suggestion can say the flag cannot help for them; java.nio.file,
// java.lang.invoke, java.util.Base64 and CompletableFuture are NOT
// in the config or the jar. java.util.stream, java.util.function
// and java.util.Optional exist from API 24, not 26 — only
// java.time, java.nio.file and java.lang.invoke need 26.
var apisByLevel = []struct {
	prefix    string
	label     string
	level     int
	desugared bool
}{
	{"java.time.", "java.time", 26, true},
	{"java.util.stream.", "java.util.stream", 24, true},
	{"java.util.function.", "java.util.function", 24, true},
	{"java.nio.file.", "java.nio.file", 26, false},
	{"java.lang.invoke.", "java.lang.invoke", 26, false},
	{"java.util.Optional", "java.util.Optional", 24, true},
	{"java.util.Base64", "java.util.Base64", 26, false},
	{"java.util.concurrent.CompletableFuture", "java.util.concurrent.CompletableFuture", 24, false},
	// API-24/26 additions, audited once (2026-11-23) against the
	// bundled android-36 api-versions.xml instead of one at a time.
	// Levels are the `since` values there — note Flow is API 30,
	// not 26 (the audit's example had it wrong; ApiSince=30 on the
	// Xamarin bindings agrees). `desugared` is whether the bundled
	// desugar_jdk_libs 2.1.5 config rewrites the class (checked
	// against META-INF/desugar/d8/desugar.json, same method as the
	// controls above: Optional/Stream/LocalDate in, CompletableFuture
	// out). Deliberately NOT listed: nested types (Spliterator.OfInt,
	// Locale.Category — the enclosing top-level name already flags
	// them), annotations (FunctionalInterface, Repeatable — an
	// annotation use does not crash at runtime), and types that only
	// gained new methods (Comparator, Map — the type itself is old).
	{"java.util.Spliterator", "java.util.Spliterator", 24, true},
	{"java.util.Spliterators", "java.util.Spliterators", 24, true},
	{"java.util.PrimitiveIterator", "java.util.PrimitiveIterator", 24, true},
	{"java.util.StringJoiner", "java.util.StringJoiner", 24, true},
	{"java.util.OptionalInt", "java.util.OptionalInt", 24, true},
	{"java.util.OptionalLong", "java.util.OptionalLong", 24, true},
	{"java.util.OptionalDouble", "java.util.OptionalDouble", 24, true},
	{"java.util.IntSummaryStatistics", "java.util.IntSummaryStatistics", 24, true},
	{"java.util.LongSummaryStatistics", "java.util.LongSummaryStatistics", 24, true},
	{"java.util.DoubleSummaryStatistics", "java.util.DoubleSummaryStatistics", 24, true},
	{"java.util.SplittableRandom", "java.util.SplittableRandom", 24, false},
	{"java.util.concurrent.CompletionStage", "java.util.concurrent.CompletionStage", 24, false},
	{"java.util.concurrent.CompletionException", "java.util.concurrent.CompletionException", 24, false},
	{"java.util.concurrent.CountedCompleter", "java.util.concurrent.CountedCompleter", 24, false},
	{"java.util.concurrent.locks.StampedLock", "java.util.concurrent.locks.StampedLock", 24, false},
	{"java.util.concurrent.atomic.LongAdder", "java.util.concurrent.atomic.LongAdder", 24, false},
	{"java.util.concurrent.atomic.DoubleAdder", "java.util.concurrent.atomic.DoubleAdder", 24, false},
	{"java.util.concurrent.atomic.LongAccumulator", "java.util.concurrent.atomic.LongAccumulator", 24, false},
	{"java.util.concurrent.atomic.DoubleAccumulator", "java.util.concurrent.atomic.DoubleAccumulator", 24, false},
	{"java.nio.channels.SeekableByteChannel", "java.nio.channels.SeekableByteChannel", 24, false},
	{"java.nio.channels.NetworkChannel", "java.nio.channels.NetworkChannel", 24, false},
	{"java.nio.channels.AsynchronousByteChannel", "java.nio.channels.AsynchronousByteChannel", 26, false},
	{"java.nio.channels.AsynchronousChannel", "java.nio.channels.AsynchronousChannel", 26, false},
	{"java.nio.channels.AsynchronousChannelGroup", "java.nio.channels.AsynchronousChannelGroup", 26, false},
	{"java.nio.channels.AsynchronousFileChannel", "java.nio.channels.AsynchronousFileChannel", 26, false},
	{"java.nio.channels.AsynchronousServerSocketChannel", "java.nio.channels.AsynchronousServerSocketChannel", 26, false},
	{"java.nio.channels.AsynchronousSocketChannel", "java.nio.channels.AsynchronousSocketChannel", 26, false},
	{"java.nio.channels.CompletionHandler", "java.nio.channels.CompletionHandler", 26, false},
	{"java.nio.channels.MembershipKey", "java.nio.channels.MembershipKey", 26, false},
	{"java.nio.channels.MulticastChannel", "java.nio.channels.MulticastChannel", 26, false},
	{"java.lang.reflect.Executable", "java.lang.reflect.Executable", 26, false},
	{"java.lang.reflect.Parameter", "java.lang.reflect.Parameter", 26, false},
	{"java.util.concurrent.Flow", "java.util.concurrent.Flow", 30, true},
	// Java 9+ additions (final round, 2026-11-23), levels verified
	// against the bundled android-36 api-versions.xml; none is
	// rewritten by the desugar_jdk_libs 2.1.5 config (no mention
	// in META-INF/desugar/d8/desugar.json — the StackWalker hits
	// there are only the Stream helper class StackWalkerApiFlips).
	// VarHandle, TypeDescriptor and InstantSource MUST be listed
	// by full name, not left to their package prefixes: the
	// "java.lang.invoke." (26) and "java.time." (26) entries above
	// swallow them, so a VarHandle use at min_sdk 26 silently
	// passed even though VarHandle only exists from API 33.
	{"java.lang.invoke.VarHandle", "java.lang.invoke.VarHandle", 33, false},
	{"java.lang.invoke.TypeDescriptor", "java.lang.invoke.TypeDescriptor", 34, false},
	{"java.time.InstantSource", "java.time.InstantSource", 34, false},
	{"java.util.concurrent.SubmissionPublisher", "java.util.concurrent.SubmissionPublisher", 33, false},
	{"java.lang.ref.Cleaner", "java.lang.ref.Cleaner", 33, false},
	{"java.util.HexFormat", "java.util.HexFormat", 34, false},
	{"java.lang.StackWalker", "java.lang.StackWalker", 34, false},
	{"java.util.zip.CRC32C", "java.util.zip.CRC32C", 34, false},
	{"java.lang.reflect.MalformedParametersException", "java.lang.reflect.MalformedParametersException", 28, false},
}

func (r *MinSdkApiRule) Check(ctx *SourceContext) []Diagnostic {
	if ctx.Cfg == nil {
		return nil
	}
	minSdk := ctx.Cfg.MinSDK
	if minSdk == 0 {
		minSdk = 7 // the build default
	}
	// No early return on minSdk here: the table holds levels above
	// 26 now (Flow is 30), so a minSdk of 26 must still flag them —
	// the per-API `minSdk >= api.level` skip below does the work.
	var diags []Diagnostic
	for _, f := range ctx.Files {
		// Usage is detected in the file body (comments and strings
		// stripped, import lines excluded), not from the import list
		// alone: an unused import must not flag, and a
		// fully-qualified use (java.time.LocalDate) with no import
		// must flag.
		body := codeBodyText(f.Lines)
		// Collect hits first, then emit: a hit from a coarser
		// entry is suppressed when a longer, more specific entry
		// flags the same line at a level at least as high.
		// Without this, one use produces two diagnostics — e.g.
		// a VarHandle use at min_sdk 7 flags both
		// "java.lang.invoke" (26) and "java.lang.invoke.VarHandle"
		// (33) — and the fully-qualified substring match makes a
		// java.util.OptionalInt use flag "java.util.Optional" too.
		// The surviving diagnostic's level is always >= the
		// suppressed one's, so raising min_sdk to it satisfies
		// both; a use of the coarser API on a different line
		// still flags on its own line.
		type apiHit struct {
			idx  int
			line int
		}
		var hits []apiHit
		for idx, api := range apisByLevel {
			if minSdk >= api.level {
				continue
			}
			// desugar_jdk_libs does NOT exempt this API: the
			// backport cannot be bundled into the .aix (see the
			// table comment above), so it still crashes below
			// its level. No exemption here — every API below
			// flags.
			used, line := apiUsedLine(f.Imports, body, api.prefix)
			if !used {
				continue
			}
			hits = append(hits, apiHit{idx, line})
		}
		for _, h := range hits {
			api := apisByLevel[h.idx]
			suppressed := false
			for _, o := range hits {
				if o.line != h.line || o.idx == h.idx {
					continue
				}
				other := apisByLevel[o.idx]
				if len(other.prefix) > len(api.prefix) &&
					strings.HasPrefix(other.prefix, api.prefix) &&
					other.level >= api.level {
					suppressed = true
					break
				}
			}
			if suppressed {
				continue
			}
			suggestion := fmt.Sprintf("Raise `min_sdk:` to %d in aixfy.yml, or replace the API with an older alternative.", api.level)
			if api.desugared {
				suggestion = fmt.Sprintf("Raise `min_sdk:` to %d in aixfy.yml, or replace the API with an older alternative. `desugar_jdk_libs: true` cannot help here — the desugared %s implementations cannot be bundled into the .aix.", api.level, api.label)
			}
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("This extension uses %s, which only exists on Android API %d+, but min_sdk is %d.", api.label, api.level, minSdk),
				File:       fmt.Sprintf("%s:%d", f.Path, h.line),
				Suggestion: suggestion,
			})
		}
	}
	return diags
}

// codeBodyText returns the file's code with comments and string/char
// contents stripped and import lines dropped, for usage detection.
// Import lines become blank lines (not skipped) so the output keeps
// the source line numbers — the Min SDK rule reports the line of the
// first use.
func codeBodyText(lines []string) string {
	var b strings.Builder
	inBlock := false
	inRaw := ""
	for _, line := range lines {
		code, next, nextRaw := cleanCodeLine(line, inBlock, inRaw)
		inBlock, inRaw = next, nextRaw
		if importRe.MatchString(code) {
			b.WriteString("\n")
			continue
		}
		b.WriteString(code)
		b.WriteString("\n")
	}
	return b.String()
}

// wildcardApiTypes is the well-known top-level type names of each
// package API in apisByLevel, for wildcard imports: `import
// java.time.*` followed by a bare `LocalDate.now()` is the exact
// shape real code takes, and the simple names are the only thing a
// wildcard import leaves behind. Only names that actually exist in
// the package are listed, so a same-named user type is the one
// accepted false-positive risk (documented in apiUsedLine): a
// word match here is treated like a named import's word match.
var wildcardApiTypes = map[string][]string{
	"java.time.": {
		"LocalDate", "LocalTime", "LocalDateTime", "ZonedDateTime",
		"OffsetDateTime", "OffsetTime", "Instant", "Duration", "Period",
		"Year", "YearMonth", "MonthDay", "ZoneId", "ZoneOffset",
		"DayOfWeek", "Month", "DateTimeFormatter", "Clock",
		"ChronoUnit", "ChronoField", "TemporalAccessor", "TemporalAdjuster",
	},
	"java.util.stream.": {
		"Stream", "IntStream", "LongStream", "DoubleStream",
		"Collectors", "Collector", "StreamSupport",
	},
	"java.util.function.": {
		"Function", "BiFunction", "Consumer", "BiConsumer", "Supplier",
		"Predicate", "BiPredicate", "UnaryOperator", "BinaryOperator",
		"ToIntFunction", "ToLongFunction", "ToDoubleFunction",
		"IntFunction", "LongFunction", "DoubleFunction",
		"IntConsumer", "LongConsumer", "DoubleConsumer",
		"IntPredicate", "LongPredicate", "DoublePredicate",
		"IntSupplier", "LongSupplier", "DoubleSupplier",
		"IntUnaryOperator", "LongUnaryOperator", "DoubleUnaryOperator",
		"IntBinaryOperator", "LongBinaryOperator", "DoubleBinaryOperator",
	},
	"java.nio.file.": {
		"Path", "Paths", "Files", "FileSystem", "FileSystems",
		"FileVisitor", "SimpleFileVisitor", "WatchService", "WatchKey",
		"WatchEvent", "LinkOption", "StandardOpenOption",
		"StandardCopyOption", "DirectoryStream", "FileStore", "PathMatcher",
	},
	"java.lang.invoke.": {
		"MethodHandle", "MethodHandles", "MethodType",
		"MethodHandleProxies", "CallSite", "MutableCallSite",
		"VolatileCallSite", "ConstantCallSite", "LambdaMetafactory",
		"SwitchPoint", "VarHandle",
	},
}

// declaresNameRe is the precompiled form of the declaration pattern:
// a declaration of name on a line ("String LocalDate = ...",
// "foo(String LocalDate)"). Precompiled because apiUsedLine tests
// many names against many lines.
func declaresNameRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`\b[\w$][\w$.<>]*\s+` + regexp.QuoteMeta(name) + `\s*(?:=|;|,|\)|\[)`)
}

// importMatchesPrefix reports whether import imp can be a use of the
// API named by prefix: the prefix must match on a segment boundary.
// A plain string prefix used to match too much — "java.util.Optional"
// matched the import "java.util.OptionalInt" (rest "Int"), so a
// Kotlin `Int` flagged java.util.Optional. A trailing-dot prefix
// (a package) matches by string prefix; a bare class name matches
// only itself or a longer name below it (a nested class or a static
// member import, "java.util.Optional.of").
func importMatchesPrefix(imp, prefix string) bool {
	if strings.HasSuffix(prefix, ".") {
		return strings.HasPrefix(imp, prefix)
	}
	return imp == prefix || strings.HasPrefix(imp, prefix+".")
}

// apiUsedLine reports whether an API is actually used in the body and
// the 1-based line of its first use: either through an import whose
// simple name appears as a word in the body, through a wildcard import
// (whose well-known type names are matched the same way — a
// same-named user type is the accepted false-positive risk, see
// wildcardApiTypes), or through a fully-qualified reference with no
// import at all.
func apiUsedLine(imports []string, body, prefix string) (bool, int) {
	// The simple names this API can be used by, collected once from
	// the imports. A named import counts ONLY through its type name
	// — the last segment. The first segment after the prefix used to
	// count too, so `import java.time.format.DateTimeFormatter`
	// (never used) plus an unrelated `String.format(...)` flagged
	// java.time: `format` is a package segment, not a type (P1-01).
	// The last segment is also right for a static import
	// (java.time.LocalDate.now is used through `now`).
	var names []string
	addName := func(n string) {
		if n != "" {
			names = append(names, n)
		}
	}
	for _, imp := range imports {
		// Wildcard import of the API's package
		// ("java.time.*") or of an enclosing package
		// ("java.util.*" for java.util.Optional): the
		// API's well-known type names are the provable uses.
		if strings.HasSuffix(imp, ".*") {
			pkg := strings.TrimSuffix(imp, "*")
			if !strings.HasPrefix(prefix, pkg) {
				continue
			}
			if strings.HasSuffix(prefix, ".") {
				names = append(names, wildcardApiTypes[prefix]...)
			} else {
				trimmed := strings.TrimSuffix(prefix, ".")
				if idx := strings.LastIndex(trimmed, "."); idx >= 0 {
					addName(trimmed[idx+1:])
				}
			}
			continue
		}
		if !importMatchesPrefix(imp, prefix) {
			continue
		}
		rest := strings.TrimPrefix(imp, prefix)
		// Simple name(s) of the imported class: when the import IS
		// the API (java.util.Optional) it is the last segment of
		// the prefix itself ("Optional"); otherwise it is the last
		// segment of the import below the prefix — the type name,
		// never an intermediate package segment.
		if rest == "" {
			trimmed := strings.TrimSuffix(prefix, ".")
			if idx := strings.LastIndex(trimmed, "."); idx >= 0 {
				addName(trimmed[idx+1:])
			} else {
				addName(trimmed)
			}
			continue
		}
		parts := strings.Split(strings.TrimPrefix(rest, "."), ".")
		addName(parts[len(parts)-1])
	}
	// One compiled word/declares matcher per name: the table holds
	// dozens of APIs now, each tested against every line.
	wordRes := make(map[string]*regexp.Regexp, len(names))
	declRes := make(map[string]*regexp.Regexp, len(names))
	for _, name := range names {
		if _, ok := wordRes[name]; !ok {
			wordRes[name] = regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`)
			declRes[name] = declaresNameRe(name)
		}
	}
	// A name declared as a local, field or parameter on an earlier
	// line shadows the import for the rest of the file: a later
	// bare-word use is the local, not the class (P2-01). The
	// declaration check runs after the use check on each line, so a
	// use before its declaration still counts, and a same-line
	// declaration still hides the use (declaresNameRe on the line).
	shadowed := make(map[string]bool)
	for ln, line := range strings.Split(body, "\n") {
		// Fully-qualified use, with or without an import: a
		// qualified name cannot be shadowed by a local.
		if strings.Contains(line, prefix) {
			return true, ln + 1
		}
		for _, name := range names {
			if shadowed[name] {
				continue
			}
			if wordRes[name].MatchString(line) && !declRes[name].MatchString(line) {
				return true, ln + 1
			}
		}
		for _, name := range names {
			if declRes[name].MatchString(line) {
				shadowed[name] = true
			}
		}
	}
	return false, 0
}
