package analyzer

import (
	"aixfy/pkg/buildstate"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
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
	&VersionBumpRule{},
	&DuplicateBlockRule{},
	&BlockReturnTypeRule{},
	&MinSdkApiRule{},
}

// SourceContext is the shared input for source rules: the project files,
// the config, the build fingerprint (see buildstate.ComputeFingerprint) and
// the parsed block declarations.
type SourceContext struct {
	FS          *services.FileService
	Cfg         *config.Config
	Fingerprint string
	Files       []SourceFile
	Decls       []blockDecl
}

// SourceFile is one extension source file.
type SourceFile struct {
	Path    string // relative to the project root, e.g. src/com/example/Foo.java
	Lang    string // "java" or "kotlin"
	Lines   []string
	Imports []string // raw import paths, e.g. java.time.LocalDate
}

// blockDecl is one @SimpleFunction / @SimpleEvent / @SimpleProperty
// member found in a source file.
type blockDecl struct {
	Class      string
	Kind       string // "method", "event" or "property"
	Name       string
	ReturnType string
	Params     []string // raw type of each parameter
	File       string
	Line       int
}

// AnalyzeSources walks src/, parses the extension sources and runs all
// source rules. A missing src/ directory is not an error.
func AnalyzeSources(fs *services.FileService, cfg *config.Config, fingerprint string) []Diagnostic {
	ctx := &SourceContext{FS: fs, Cfg: cfg, Fingerprint: fingerprint}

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

var importRe = regexp.MustCompile(`^\s*import\s+([A-Za-z0-9_.]+)`)

func extractImports(lines []string) []string {
	var imports []string
	for _, line := range lines {
		if m := importRe.FindStringSubmatch(line); m != nil {
			imports = append(imports, m[1])
		}
	}
	return imports
}

// --- source scanning -------------------------------------------------

var (
	javaClassRe  = regexp.MustCompile(`^\s*(?:public\s+|final\s+|abstract\s+)*(?:class|interface|enum)\s+(\w+)`)
	ktClassRe    = regexp.MustCompile(`^\s*(?:open\s+|abstract\s+|sealed\s+|data\s+)*(?:class|object)\s+(\w+)`)
	javaMethodRe = regexp.MustCompile(`^\s*(?:public|protected)\s+(?:static\s+)?(?:final\s+)?([A-Za-z_$][\w.$<>\[\], ?]*?)\s+([A-Za-z_$]\w*)\s*\(([^)]*)\)`)
	ktFunRe      = regexp.MustCompile(`^\s*(?:public\s+|private\s+|internal\s+|protected\s+|open\s+|override\s+|suspend\s+)*fun\s+(?:<[^>]+>\s*)?([A-Za-z_]\w*)\s*\(([^)]*)\)\s*(?::\s*([A-Za-z_][\w.<>?, ]*))?`)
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
// members of one file. An annotation on its own line applies to the next
// method declaration; an annotation on the same line as the method also
// works.
func scanBlocks(sf SourceFile) []blockDecl {
	var decls []blockDecl
	className := strings.TrimSuffix(filepath.Base(sf.Path), filepath.Ext(sf.Path))
	pendingKind := ""

	for i, line := range sf.Lines {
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
		}
		if kind != "" {
			pendingKind = kind
		}
		if pendingKind == "" {
			continue
		}

		if sf.Lang == "java" {
			// Annotations on the return type or parameters (e.g.
			// @Options(X.class), @Asset({...})) would break the method
			// regex and the parameter splitter, so they are stripped
			// before matching. The @Simple* kind was already read from
			// the original line above.
			if m := javaMethodRe.FindStringSubmatch(stripAnnotations(line)); m != nil {
				ret, name, params := m[1], m[2], m[3]
				if ret == className {
					pendingKind = ""
					continue // constructor, not a block
				}
				decls = append(decls, blockDecl{
					Class: className, Kind: pendingKind, Name: name,
					ReturnType: strings.TrimSpace(ret), Params: javaParamTypes(params),
					File: sf.Path, Line: i + 1,
				})
				pendingKind = ""
			}
		} else {
			if m := ktFunRe.FindStringSubmatch(stripAnnotations(line)); m != nil {
				ret := strings.TrimSpace(m[3])
				if ret == "" {
					ret = "Unit"
				}
				decls = append(decls, blockDecl{
					Class: className, Kind: pendingKind, Name: m[1],
					ReturnType: ret, Params: kotlinParamTypes(m[2]),
					File: sf.Path, Line: i + 1,
				})
				pendingKind = ""
			}
		}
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

func javaParamTypes(list string) []string {
	var types []string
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
			continue
		}
		t := strings.Join(fields[:len(fields)-1], " ")
		t = strings.TrimPrefix(t, "final ")
		types = append(types, strings.TrimSuffix(strings.TrimSpace(t), "..."))
	}
	return types
}

func kotlinParamTypes(list string) []string {
	var types []string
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
			continue
		}
		t := strings.TrimSpace(p[idx+1:])
		if eq := strings.Index(t, "="); eq >= 0 {
			t = strings.TrimSpace(t[:eq])
		}
		types = append(types, t)
	}
	return types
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

// collectOptionListEnums finds enums declared in the project's own
// sources whose declaration header mentions OptionList (i.e. they
// implement com.google.appinventor.components.common.OptionList). It
// returns both the simple name and the fully-qualified name, so a block
// type written either way is recognised.
func collectOptionListEnums(files []SourceFile) map[string]bool {
	found := make(map[string]bool)
	for _, f := range files {
		text := strings.Join(f.Lines, "\n")
		pkg := ""
		if m := enumPkgRe.FindStringSubmatch(text); m != nil {
			pkg = m[1]
		}
		re := javaEnumRe
		if f.Lang == "kotlin" {
			re = ktEnumRe
		}
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			name := text[m[2]:m[3]]
			// The declaration header runs to the opening brace;
			// OptionList can only appear there as an implemented
			// interface, never in the enum body.
			rest := text[m[1]:]
			if brace := strings.Index(rest, "{"); brace >= 0 {
				rest = rest[:brace]
			}
			if !strings.Contains(rest, "OptionList") {
				continue
			}
			found[name] = true
			if pkg != "" {
				found[pkg+"."+name] = true
			}
		}
	}
	return found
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
// (see collectOptionListEnums).
func yailTypeOK(raw, lang string, imports []string, optionEnums map[string]bool) (bool, string) {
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

	switch base {
	case "void", "boolean", "int", "long", "float", "double", "short", "byte",
		"String", "java.lang.String", "Object", "java.lang.Object",
		"Calendar", "java.util.Calendar",
		"YailList", "com.google.appinventor.components.runtime.util.YailList",
		"YailDictionary", "com.google.appinventor.components.runtime.util.YailDictionary",
		"YailObject", "com.google.appinventor.components.runtime.util.YailObject",
		"List", "java.util.List":
		return true, ""
	}
	// Helper (option) enums: the processor turns them into <Type>Enum.
	if strings.HasSuffix(base, "Enum") {
		return true, ""
	}
	// Option-list enums declared in the project's own sources (e.g. an
	// AdSize enum implementing OptionList): the processor turns them
	// into <Type>Enum block types, so they are valid block types even
	// though their Java name matches none of the cases above.
	if optionEnums[base] {
		return true, ""
	}
	if idx := strings.LastIndex(base, "."); idx >= 0 && optionEnums[base[idx+1:]] {
		return true, ""
	}
	// App Inventor component types (e.g. a Button returned by a method)
	// and option types from components.common.
	if strings.HasPrefix(base, "com.google.appinventor.components.runtime.") ||
		strings.HasPrefix(base, "com.google.appinventor.components.common.") {
		return true, ""
	}
	for _, imp := range imports {
		if strings.HasSuffix(imp, "."+base) &&
			(strings.HasPrefix(imp, "com.google.appinventor.components.runtime.") ||
				strings.HasPrefix(imp, "com.google.appinventor.components.common.")) {
			return true, ""
		}
	}
	// Known-bad families, with a specific hint.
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
	return false, fmt.Sprintf("App Inventor cannot turn %s into a block type — use a supported type (String, int, boolean, YailList, YailDictionary, a component, or void)", base)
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

func (r *BlockReturnTypeRule) Check(ctx *SourceContext) []Diagnostic {
	var diags []Diagnostic
	optionEnums := collectOptionListEnums(ctx.Files)
	importsByFile := make(map[string][]string)
	langByFile := make(map[string]string)
	for _, f := range ctx.Files {
		importsByFile[f.Path] = f.Imports
		langByFile[f.Path] = f.Lang
	}
	checkOne := func(what, typ, file string, line int) {
		lang := langByFile[file]
		if ok, reason := yailTypeOK(typ, lang, importsByFile[file], optionEnums); !ok {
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

// apisAbove26 lists Java APIs that only exist on Android API 26+.
// Desugar fixes Java 8 *language* features (lambdas, default methods);
// it does not add these *classes* to older Android, so using them with
// a lower min_sdk crashes at runtime on old phones.
var apisAbove26 = []struct {
	prefix string
	label  string
}{
	{"java.time.", "java.time"},
	{"java.util.stream.", "java.util.stream"},
	{"java.util.function.", "java.util.function"},
	{"java.nio.file.", "java.nio.file"},
	{"java.lang.invoke.", "java.lang.invoke"},
	{"java.util.Optional", "java.util.Optional"},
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
		flagged := make(map[string]bool)
		for _, imp := range f.Imports {
			for _, api := range apisAbove26 {
				if strings.HasPrefix(imp, api.prefix) {
					flagged[api.label] = true
				}
			}
		}
		for label := range flagged {
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("This extension uses %s, which only exists on Android API 26+, but min_sdk is %d.", label, minSdk),
				File:       f.Path,
				Suggestion: "Raise `min_sdk:` to 26 in aixfy.yml, or replace the API with an older alternative.",
			})
		}
	}
	return diags
}
