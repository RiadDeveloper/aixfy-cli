package analyzer

import (
	"aixfy/pkg/buildstate"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"archive/zip"
	"fmt"
	"io"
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
	&VersionBumpRule{},
	&DuplicateBlockRule{},
	&BlockReturnTypeRule{},
	&MinSdkApiRule{},
	&NamingConventionRule{},
	&DispatchEventRule{},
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

	srcDir := fs.SrcDir()
	_ = filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		lang := ""
		switch strings.ToLower(filepath.Ext(path)) {
		case ".java":
			lang = "java"
		case ".kt":
			lang = "kotlin"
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
		ctx.Decls = append(ctx.Decls, scanBlocks(sf)...)
		return nil
	})

	var diagnostics []Diagnostic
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
	for _, line := range lines {
		code, next := cleanCodeLine(line, inBlock)
		inBlock = next
		if m := importRe.FindStringSubmatch(code); m != nil {
			imports = append(imports, m[1])
		}
	}
	return imports
}

// cleanCodeLine strips // and /* */ comments from one line and blanks
// the contents of string and char literals, so annotations inside
// comments or strings are invisible to the scanner and parens inside
// strings cannot unbalance multi-line signature joining. inBlock is
// whether the previous line left us inside a /* */ comment; the
// returned bool is the state for the next line. String quotes are kept
// (as "") so the text stays parseable.
func cleanCodeLine(line string, inBlock bool) (string, bool) {
	var b strings.Builder
	i := 0
	for i < len(line) {
		if inBlock {
			if idx := strings.Index(line[i:], "*/"); idx >= 0 {
				i += idx + 2
				inBlock = false
				continue
			}
			return b.String(), true // rest of the line is comment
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
			quote := c
			b.WriteByte(quote)
			i++
			for i < len(line) && line[i] != quote {
				if line[i] == '\\' && i+1 < len(line) {
					i++
				}
				i++
			}
			if i < len(line) {
				b.WriteByte(quote)
				i++
			}
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String(), inBlock
}

// --- source scanning -------------------------------------------------

var (
	javaClassRe = regexp.MustCompile(`^\s*(?:public\s+|private\s+|protected\s+|final\s+|abstract\s+|sealed\s+|non-sealed\s+)*(?:class|interface|enum|record)\s+(\w+)`)
	ktClassRe   = regexp.MustCompile(`^\s*(?:public\s+|private\s+|protected\s+|internal\s+|open\s+|abstract\s+|sealed\s+|data\s+)*(?:class|object)\s+(\w+)`)
	// Java modifiers may appear in any order (final static, synchronized,
	// ...) and a generic method may declare type parameters (<T>), so the
	// modifier list is a repeat group instead of "static then final".
	javaMethodRe = regexp.MustCompile(`^\s*(?:public|protected)\s+(?:(?:static|final|synchronized|abstract|native|strictfp|default)\s+)*(?:<[^>]+>\s*)?([A-Za-z_$][\w.$<>\[\], ?]*?)\s+([A-Za-z_$]\w*)\s*\(([^)]*)\)`)
	// Kotlin modifiers: inline/operator/actual/tailrec/external/infix in
	// addition to the visibility and open/override/suspend set. The
	// parameter group allows one level of nested parens, so a
	// function-type parameter "(Int) -> Unit" does not cut the list
	// short. The return type may itself be a function type
	// "(Int) -> String" instead of defaulting to Unit.
	ktFunRe = regexp.MustCompile(`^\s*(?:(?:public|private|internal|protected|open|override|suspend|inline|operator|actual|tailrec|external|infix|final|abstract)\s+)*fun\s+(?:<[^>]+>\s*)?([A-Za-z_]\w*)\s*\(([^()]*(?:\([^()]*\)[^()]*)*)\)\s*(?::\s*(\([^)]*\)\s*->\s*[A-Za-z_][\w.<>?, ]*|[A-Za-z_][\w.<>?, ]*))?`)
	// Kotlin var/val property declarations (a @SimpleProperty on a
	// property, not a fun).
	ktPropertyRe = regexp.MustCompile(`^\s*(?:(?:public|private|internal|protected|open|override|lateinit|const)\s+)*(?:var|val)\s+([A-Za-z_]\w*)\s*:\s*(.+?)\s*$`)
)

// stripAnnotations removes @Annotation and @Annotation(...) tokens from
// a declaration line. Annotations on types and parameters (e.g. @Options,
// @Asset, @DefaultValue) are noise for the source scanner: their
// parentheses, commas and braces break the method regex and the parameter
// splitter, and they never change the underlying Java/Kotlin type. String
// literals are copied verbatim so a paren or '@' inside one cannot
// unbalance the scan.
func stripAnnotations(line string) string {
	var b strings.Builder
	i := 0
	for i < len(line) {
		c := line[i]
		if c == '"' {
			// Copy a string literal verbatim.
			b.WriteByte(c)
			i++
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
			if j < len(line) && line[j] == '(' {
				depth := 0
				for j < len(line) {
					d := line[j]
					if d == '"' {
						j++
						for j < len(line) && line[j] != '"' {
							if line[j] == '\\' {
								j++
							}
							j++
						}
						if j < len(line) {
							j++
						}
						continue
					}
					if d == '(' {
						depth++
					} else if d == ')' {
						depth--
						j++
						if depth == 0 {
							break
						}
						continue
					}
					j++
				}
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
	return c == '_' || c == '$' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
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
	var decls []blockDecl
	className := strings.TrimSuffix(filepath.Base(sf.Path), filepath.Ext(sf.Path))
	pendingKind := ""
	var acc strings.Builder
	accStartLine := 0
	accLines := 0
	inBlockComment := false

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
		acc.Reset()
		accLines = 0
	}
	// tryMatch runs the declaration regexes on the accumulated text.
	tryMatch := func(text string, line int) (blockDecl, bool) {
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
		line, nextBlock := cleanCodeLine(rawLine, inBlockComment)
		inBlockComment = nextBlock

		// Track the enclosing class (one component per file in practice).
		if sf.Lang == "java" {
			if m := javaClassRe.FindStringSubmatch(line); m != nil {
				className = m[1]
			}
		} else if m := ktClassRe.FindStringSubmatch(line); m != nil {
			className = m[1]
		}

		kind := ""
		switch {
		case strings.Contains(line, "@SimpleFunction"):
			kind = "method"
		case strings.Contains(line, "@SimpleEvent"):
			kind = "event"
		case strings.Contains(line, "@SimpleProperty"):
			kind = "property"
		// Short aliases for the same annotations (@Function,
		// @Event, @Property). The long forms are checked first;
		// "@SimpleProperty" does not contain "@Property" (the
		// '@' is not adjacent to the 'P'), so the order is
		// only for readability, not correctness.
		case strings.Contains(line, "@Function"):
			kind = "method"
		case strings.Contains(line, "@Event"):
			kind = "event"
		case strings.Contains(line, "@Property"):
			kind = "property"
		}
		if kind != "" {
			// A new annotation replaces any pending one and restarts
			// accumulation (e.g. a @Simple* on a private helper that a
			// second annotation follows).
			pendingKind = kind
			acc.Reset()
			accLines = 0
		}
		if pendingKind == "" {
			continue
		}

		// Annotations on the return type or parameters (e.g.
		// @Options(X.class), @Asset({...})) would break the method
		// regex and the parameter splitter, so they are stripped
		// before matching. The @Simple* kind was already read from
		// the original line above.
		declText := strings.TrimSpace(stripAnnotations(line))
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
				decls = append(decls, blockDecl{
					Class: className, Kind: pendingKind, Name: m[1],
					ReturnType: typ, File: sf.Path, Line: accStartLine,
				})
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
				for j := i + 1; j < len(sf.Lines) && j < i+4; j++ {
					next, nb := cleanCodeLine(sf.Lines[j], inBlock)
					inBlock = nb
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
			// Runaway guard: a signature never closes.
			clearPending()
			continue
		}
		if !complete {
			continue
		}
		if d, ok := tryMatch(text, accStartLine); ok {
			decls = append(decls, d)
		}
		// Matched or not, the annotation is consumed: a non-matching
		// declaration (private helper, field, constructor) must not
		// leak onto the next public method.
		clearPending()
	}
	return decls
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
		if ch == '"' {
			// Skip a string literal so a comma inside one cannot split.
			i++
			for i < len(list) && list[i] != '"' {
				if list[i] == '\\' {
					i++
				}
				i++
			}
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
		names = append(names, strings.TrimSpace(p[:idx]))
	}
	return types, names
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
	javaEnumRe = regexp.MustCompile(`\benum\s+(\w+)`)
	ktEnumRe   = regexp.MustCompile(`\benum\s+class\s+(\w+)`)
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
	javaInterfaceRe = regexp.MustCompile(`\binterface\s+(\w+)`)
	ktInterfaceRe   = regexp.MustCompile(`\binterface\s+(\w+)`)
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
// is recognised.
func collectOptionListEnums(files []SourceFile, depOptionIfaces map[string]bool) map[string]bool {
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
		text := strings.Join(f.Lines, "\n")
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
	resolvesToOptionList := func(ref string, file *sourceFileInfo) bool {
		if isMITOptionListRef(ref, file) {
			return true
		}
		for _, cand := range resolveIfaceRef(ref, file, ifacesByFQ, ifacesBySimple) {
			if isOptionListIface[cand.fq] {
				return true
			}
		}
		if depOptionIfaces[ref] {
			return true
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
	return found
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
	javaClassExtendsRe = regexp.MustCompile(`\bclass\s+(\w+)(?:\s*<[^>]*>)?(?:\s+extends\s+([\w.]+))?`)
	// Kotlin class names only: the supertype follows an optional
	// type-parameter list and an optional primary-constructor
	// parameter list, which a plain regex cannot skip (balanced
	// parens) — see ktClassSupertype.
	ktClassNameRe = regexp.MustCompile(`\bclass\s+(\w+)`)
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
		text := strings.Join(f.Lines, "\n")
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
	set := scanDepJars(jars)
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
// like a classpath: the earlier jar shadows the later one.
func scanDepJars(jars []string) *jarClassSet {
	set := &jarClassSet{byName: make(map[string]classInfo)}
	for _, jarPath := range jars {
		r, err := zip.OpenReader(jarPath)
		if err != nil {
			continue
		}
		for _, f := range r.File {
			if !strings.HasSuffix(f.Name, ".class") {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				continue
			}
			if ci, ok := parseClassInfo(data); ok {
				if _, exists := set.byName[ci.name]; !exists {
					set.byName[ci.name] = ci
				}
			}
		}
		r.Close()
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
					if strings.HasSuffix(imp, "."+base) &&
						(strings.HasPrefix(imp, "com.google.appinventor.components.runtime.") ||
							strings.HasPrefix(imp, "com.google.appinventor.components.common.")) {
						isComponent = true
						break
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
// 1. Version Bump Rule
// ==========================================

type VersionBumpRule struct{}

func (r *VersionBumpRule) Name() string { return "Version Bump Check" }

func (r *VersionBumpRule) Check(ctx *SourceContext) []Diagnostic {
	if ctx.Fingerprint == "" || ctx.Cfg == nil {
		return nil
	}
	st, err := buildstate.ReadLastBuild(ctx.FS)
	if err != nil || st == nil {
		return nil // no previous build to compare against
	}
	cur := buildstate.NormalizeVersion(ctx.Cfg.Version)
	if cur != buildstate.NormalizeVersion(st.Version) {
		return nil // version was bumped already
	}
	if ctx.Fingerprint == st.Fingerprint {
		return nil // nothing changed since the last build
	}
	return []Diagnostic{{
		Level:      "WARNING",
		Message:    fmt.Sprintf("Code changed since the last build, but the version is still %s. Users who already installed this version will not get the update.", cur),
		File:       "aixfy.yml",
		Suggestion: "Bump `version:` in aixfy.yml before shipping the new build.",
	}}
}

// ==========================================
// 2. Duplicate Block Rule
// ==========================================

type DuplicateBlockRule struct{}

func (r *DuplicateBlockRule) Name() string { return "Duplicate Block Name Check" }

func (r *DuplicateBlockRule) Check(ctx *SourceContext) []Diagnostic {
	var diags []Diagnostic
	seen := make(map[string]blockDecl) // class + kind + lower(name) -> first decl
	// A read/write @SimpleProperty is one getter + one setter with the
	// same name — the standard App Inventor pattern. They are one
	// property, not a duplicate. propSlots tracks the getter/setter
	// seen per property (keyed by exact name: a getter "Text" and a
	// setter "text" are different names to the processor, so they still
	// go through the generic check below).
	type propSlot struct {
		getter *blockDecl
		setter *blockDecl
	}
	props := make(map[string]*propSlot) // class + "|" + name
	isVoid := func(t string) bool { return t == "void" || t == "Unit" || t == "" }
	isGetter := func(d blockDecl) bool {
		return len(d.Params) == 0 && d.ReturnType != "" && !isVoid(d.ReturnType)
	}
	isSetter := func(d blockDecl) bool {
		return len(d.Params) == 1 && isVoid(d.ReturnType)
	}
	dupDiag := func(first, d blockDecl) Diagnostic {
		if first.Name == d.Name {
			return Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("Component '%s' has two %ss named '%s' — App Inventor cannot tell them apart.", d.Class, d.Kind, d.Name),
				File:       fmt.Sprintf("%s:%d", d.File, d.Line),
				Suggestion: "Rename one of them so every block name is unique in the component.",
			}
		}
		return Diagnostic{
			Level:      "WARNING",
			Message:    fmt.Sprintf("Component '%s' has %ss named '%s' and '%s' — they differ only by case, which is confusing in the blocks editor.", d.Class, d.Kind, first.Name, d.Name),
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
			// other member with this name.
			key := d.Class + "|" + d.Kind + "|" + strings.ToLower(d.Name)
			if first, exists := seen[key]; exists {
				diags = append(diags, dupDiag(first, d))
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
	depEnums, depOptionIfaces := collectDepJarOptionEnums(ctx.FS, ctx.DepClasspath)
	optionEnums := collectOptionListEnums(ctx.Files, depOptionIfaces)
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

// ==========================================
// 4. Min SDK API Rule
// ==========================================

type MinSdkApiRule struct{}

func (r *MinSdkApiRule) Name() string { return "Min SDK API Check" }

// apisByLevel lists Java APIs that do not exist on older Android, with
// the API level they arrived in. Desugar fixes Java 8 *language*
// features (lambdas, default methods); it does not add these *classes*
// to older Android, so using them with a lower min_sdk crashes at
// runtime on old phones — UNLESS desugar_jdk_libs is on, which rewrites
// the covered ones (desugared=true) to their j$.* implementations at
// the D8 step. Coverage is read off the bundled 1.1.5 config
// (META-INF/desugar/d8/desugar.json): java.time, java.util.stream,
// java.util.function and java.util.Optional are rewritten; java.nio.file,
// java.lang.invoke, java.util.Base64 and CompletableFuture are NOT in
// the config or the jar, so they still error. java.util.stream,
// java.util.function and java.util.Optional exist from API 24, not 26
// — only java.time, java.nio.file and java.lang.invoke need 26.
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
}

func (r *MinSdkApiRule) Check(ctx *SourceContext) []Diagnostic {
	if ctx.Cfg == nil {
		return nil
	}
	minSdk := ctx.Cfg.MinSDK
	if minSdk == 0 {
		minSdk = 7 // the build default
	}
	if minSdk >= 26 {
		return nil
	}
	var diags []Diagnostic
	for _, f := range ctx.Files {
		// Usage is detected in the file body (comments and strings
		// stripped, import lines excluded), not from the import list
		// alone: an unused import must not flag, and a
		// fully-qualified use (java.time.LocalDate) with no import
		// must flag.
		body := codeBodyText(f.Lines)
		for _, api := range apisByLevel {
			if minSdk >= api.level {
				continue
			}
			// desugar_jdk_libs rewrites this API to its j$.*
			// implementation at the D8 step, so it runs on the
			// low min_sdk after all — no error. APIs the config
			// does not cover still error below.
			if api.desugared && ctx.Cfg.DesugarJdkLibs {
				continue
			}
			if !apiUsed(f.Imports, body, api.prefix) {
				continue
			}
			suggestion := fmt.Sprintf("Raise `min_sdk:` to %d in aixfy.yml, or replace the API with an older alternative.", api.level)
			if api.desugared {
				suggestion = fmt.Sprintf("Raise `min_sdk:` to %d in aixfy.yml, replace the API with an older alternative, or set `desugar_jdk_libs: true` — it rewrites %s to its bundled implementation for old devices.", api.level, api.label)
			}
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("This extension uses %s, which only exists on Android API %d+, but min_sdk is %d.", api.label, api.level, minSdk),
				File:       f.Path,
				Suggestion: suggestion,
			})
		}
	}
	return diags
}

// codeBodyText returns the file's code with comments and string/char
// contents stripped and import lines dropped, for usage detection.
func codeBodyText(lines []string) string {
	var b strings.Builder
	inBlock := false
	for _, line := range lines {
		code, next := cleanCodeLine(line, inBlock)
		inBlock = next
		if importRe.MatchString(code) {
			continue
		}
		b.WriteString(code)
		b.WriteString("\n")
	}
	return b.String()
}

// apiUsed reports whether an API is actually used in the body: either
// through an import whose simple name appears as a word in the body,
// through a wildcard import (only a qualified use can prove that), or
// through a fully-qualified reference with no import at all.
func apiUsed(imports []string, body, prefix string) bool {
	// Fully-qualified use, with or without an import.
	if strings.Contains(body, prefix) {
		return true
	}
	for _, imp := range imports {
		if !strings.HasPrefix(imp, prefix) {
			continue
		}
		rest := strings.TrimPrefix(imp, prefix)
		if strings.HasPrefix(rest, "*") {
			// "import java.time.*": the simple names are unknown,
			// so only a qualified use counts — already checked above.
			continue
		}
		// Simple name(s) of the imported class: the first segment
		// after the prefix ("LocalDate" from java.time.LocalDate),
		// or — when the import IS the API (java.util.Optional) — the
		// last segment of the prefix itself ("Optional"). A static
		// import (java.time.LocalDate.now) is used through its last
		// segment ("now"), so that counts too.
		var simples []string
		if rest == "" {
			trimmed := strings.TrimSuffix(prefix, ".")
			if idx := strings.LastIndex(trimmed, "."); idx >= 0 {
				simples = append(simples, trimmed[idx+1:])
			} else {
				simples = append(simples, trimmed)
			}
		} else {
			parts := strings.Split(rest, ".")
			simples = append(simples, parts[0])
			if len(parts) > 1 {
				simples = append(simples, parts[len(parts)-1])
			}
		}
		for _, simple := range simples {
			if simple != "" && wordInText(body, simple) {
				return true
			}
		}
	}
	return false
}

// wordInText reports whether word appears as a whole word in text.
func wordInText(text, word string) bool {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(word) + `\b`)
	return re.MatchString(text)
}
