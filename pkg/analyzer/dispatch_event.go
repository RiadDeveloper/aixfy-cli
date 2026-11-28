package analyzer

import (
	"fmt"
	"regexp"
	"strings"
)

// DispatchEventRule — the three EventDispatcher.dispatchEvent checks
// (Fast v6.3.0, topic post 538):
//
//  1. event-name mismatch: the string passed as the event name must be
//     the enclosing @SimpleEvent/@Event method's declared name;
//  2. arguments-count: the trailing arguments must be as many as the
//     event method's parameters;
//  3. sequential variable names: a trailing argument that is a
//     parameter name must sit in that parameter's slot (the swap
//     case). A non-parameter identifier — a local derived from a
//     parameter, a constant — is fine: dispatchEvent just forwards
//     values.
//
// Severity is aixfy's decision (Fast's is UNKNOWN — post 538 says
// only "check"): name and count mismatches are ERRORS — both are
// always bugs that silently break the event at runtime (the block
// event never fires, or fires with wrong data) — and the sequential
// check is a WARNING. Non-literal event names (computed strings) skip
// the name check; calls outside event methods are not checked at all
// (Fast's scope there is UNKNOWN, so this rule stays conservative).
// Only calls inside an event method's brace body are checked — an
// expression-bodied Kotlin event cannot hold a dispatchEvent block
// body, so there is nothing to check there.
type DispatchEventRule struct{}

func (r *DispatchEventRule) Name() string { return "DispatchEvent" }

var dispatchIdentRe = regexp.MustCompile(`^[\p{L}_$][\p{L}\p{N}_$]*$`)

// stripWhitespace collapses a qualifier split across lines
// ("EventDispatcher\n    .") for the qualifier check below. It is
// built once: the old code constructed a new Replacer at every
// dispatchEvent call site in the file.
var stripWhitespace = strings.NewReplacer(" ", "", "\t", "", "\n", "", "\r", "")

// codeText strips // and /* */ comments from source lines, replacing
// them with spaces so offsets and line numbers survive, while leaving
// string and char literals intact — the event-name literal has to
// stay readable to the caller. Brace/paren scans must never run over
// this text directly: a brace inside a string would unbalance the
// body scan, so eventMethodBody and Check first run it through
// blankLiteralContents, which blanks literal contents (keeping the
// quotes, offsets and line numbers) and re-read the event name from
// the unblanked text.
func codeText(lines []string) string {
	var b strings.Builder
	inBlock := false
	inRaw := false
	for _, line := range lines {
		i := 0
		for i < len(line) {
			if inRaw {
				// A Java text block / Kotlin """ raw string runs
				// to the next """, which may be lines later:
				// copy verbatim, so a // or /* inside it is
				// never read as a comment (FP2-16). The old
				// code had no raw state: the first two quotes
				// read as an empty string, the third opened a
				// normal string, and a /* inside the block then
				// opened a phantom block comment that swallowed
				// the rest of the file.
				if idx := strings.Index(line[i:], `"""`); idx >= 0 {
					b.WriteString(line[i : i+idx+3])
					i += idx + 3
					inRaw = false
					continue
				}
				b.WriteString(line[i:])
				i = len(line)
				continue
			}
			if inBlock {
				if idx := strings.Index(line[i:], "*/"); idx >= 0 {
					// Replace the skipped comment bytes AND the
					// "*/" with spaces: the output must stay
					// exactly as long as the input, or every byte
					// offset after this point (method bodies,
					// diagnostic lines) shifts and the rule reads
					// the wrong method.
					b.WriteString(strings.Repeat(" ", idx+2))
					i += idx + 2
					inBlock = false
					continue
				}
				b.WriteByte(' ')
				i++
				continue
			}
			c := line[i]
			if c == '/' && i+1 < len(line) && line[i+1] == '/' {
				b.WriteString(strings.Repeat(" ", len(line)-i))
				i = len(line)
				continue
			}
			if c == '/' && i+1 < len(line) && line[i+1] == '*' {
				inBlock = true
				b.WriteString("  ")
				i += 2
				continue
			}
			if c == '"' || c == '\'' {
				// A Java text block / Kotlin """ raw string
				// opens here: copy the opener verbatim and let
				// the inRaw state above run it to the closing
				// """ (possibly lines later). Without this the
				// first two quotes read as an empty string and
				// the third opened a normal string (FP2-16).
				if c == '"' && i+2 < len(line) && line[i+1] == '"' && line[i+2] == '"' {
					b.WriteString(`"""`)
					i += 3
					inRaw = true
					continue
				}
				// An Xtend '''...''' template string is one
				// literal: copy it verbatim so a '//' or a brace
				// inside it is never read as a comment or code.
				if c == '\'' && i+2 < len(line) && line[i+1] == '\'' && line[i+2] == '\'' {
					end, _ := skipQuoted(line, i)
					for ; i < end; i++ {
						b.WriteByte(line[i])
					}
					continue
				}
				quote := c
				b.WriteByte(c)
				i++
				for i < len(line) && line[i] != quote {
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
			b.WriteByte(c)
			i++
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// blankLiteralContents returns text with the contents of every
// string, char and Kotlin """ raw-string literal replaced by spaces:
// the quotes stay, so offsets survive, and newlines inside a raw
// string stay too, so line numbers survive. Brace and paren scans run
// over this text — a '{' or '}' inside a string can then no longer
// unbalance a body scan, and a dispatchEvent call written inside a
// log string is no longer parsed as a real call. The caller re-reads
// anything it needs from literals (the event-name argument) from the
// unblanked text at the same offsets.
func blankLiteralContents(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for i < len(text) {
		c := text[i]
		if c != '"' && c != '\'' {
			b.WriteByte(c)
			i++
			continue
		}
		raw := c == '"' && i+2 < len(text) && text[i+1] == '"' && text[i+2] == '"'
		tmpl := c == '\'' && i+2 < len(text) && text[i+1] == '\'' && text[i+2] == '\''
		end, closed := skipQuoted(text, i)
		if tmpl {
			b.WriteString(`'''`)
			innerEnd := end
			if closed {
				innerEnd = end - 3
			}
			for j := i + 3; j < innerEnd; j++ {
				if text[j] == '\n' {
					b.WriteByte('\n')
				} else {
					b.WriteByte(' ')
				}
			}
			if closed {
				b.WriteString(`'''`)
			}
		} else if raw {
			b.WriteString(`"""`)
			innerEnd := end
			if closed {
				innerEnd = end - 3
			}
			for j := i + 3; j < innerEnd; j++ {
				if text[j] == '\n' {
					b.WriteByte('\n')
				} else {
					b.WriteByte(' ')
				}
			}
			if closed {
				b.WriteString(`"""`)
			}
		} else {
			b.WriteByte(c)
			innerEnd := end
			if closed {
				innerEnd = end - 1
			}
			for j := i + 1; j < innerEnd; j++ {
				if text[j] == '\n' {
					b.WriteByte('\n')
				} else {
					b.WriteByte(' ')
				}
			}
			if closed {
				b.WriteByte(c)
			}
		}
		i = end
	}
	return b.String()
}

// eventMethodBody returns the brace body of an event method as code
// text (comments stripped, strings intact), or "" when the method has
// no brace body. startLine is the 1-based line the body opens on.
// text/blank are the file's codeText and its literal-blanked copy,
// computed once per file by the caller — the strip is a whole-file
// scan, so re-running it here for every event method in the file
// re-paid it once per event.
func eventMethodBody(f SourceFile, d blockDecl, text, blank string) (string, int) {
	// Offset of the declaration line.
	off := 0
	for i := 0; i < d.Line-1 && i < len(f.Lines); i++ {
		off += len(f.Lines[i]) + 1
	}
	if off >= len(text) {
		return "", 0
	}
	// Skip the signature: parens must close before the body opens.
	// A ';' first means an abstract/interface method — no body.
	depth := 0
	seenParen := false
	i := off
	for ; i < len(blank); i++ {
		switch blank[i] {
		case '(':
			depth++
			seenParen = true
		case ')':
			depth--
		case ';':
			if seenParen && depth == 0 {
				return "", 0
			}
		case '{':
			if seenParen && depth == 0 {
				goto foundBody
			}
		case '=':
			// Kotlin expression body (fun Foo() = ...): no braces.
			if seenParen && depth == 0 {
				return "", 0
			}
		}
	}
	return "", 0
foundBody:
	bodyStart := i + 1
	startLine := d.Line + strings.Count(text[off:i], "\n")
	braceDepth := 1
	for j := bodyStart; j < len(blank); j++ {
		switch blank[j] {
		case '{':
			braceDepth++
		case '}':
			braceDepth--
			if braceDepth == 0 {
				return text[bodyStart:j], startLine
			}
		}
	}
	return "", 0
}

// parseCallArgs parses the parenthesised argument list starting at
// text[open] (which must be '(') and returns the top-level arguments
// plus the index just past the closing ')'. Strings are skipped, so a
// comma inside one never splits — including Kotlin """ raw strings
// and ${...} templates, whose contents may hold quotes, commas and
// parens of their own.
func parseCallArgs(text string, open int) ([]string, int, bool) {
	depth := 0
	i := open
	for ; i < len(text); i++ {
		c := text[i]
		if c == '"' || c == '\'' {
			end, _ := skipQuoted(text, i)
			i = end - 1
			continue
		}
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return splitParams(text[open+1 : i]), i + 1, true
			}
		}
	}
	return nil, 0, false
}

// splitConcat splits arg on top-level '+' operators outside string
// literals (a compile-time constant concatenation like "Fir" + "ed").
// A '+' inside parens/brackets/braces or inside a string is not a
// top-level concatenation.
func splitConcat(arg string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(arg); {
		c := arg[i]
		if c == '"' || c == '\'' {
			end, _ := skipQuoted(arg, i)
			i = end
			continue
		}
		switch c {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case '+':
			if depth == 0 {
				parts = append(parts, arg[start:i])
				start = i + 1
			}
		}
		i++
	}
	parts = append(parts, arg[start:])
	return parts
}

// singleStringLiteral unquotes one plain "..." literal (unescaping \"
// and \\) or one Kotlin raw string / Java text block """...""", or
// reports false when the argument is not a plain literal. A result
// that still contains a quote character is not a plain literal —
// that is what a """Fired""" raw string used to misread as.
func singleStringLiteral(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if strings.HasPrefix(arg, `"""`) {
		if len(arg) < 6 || !strings.HasSuffix(arg, `"""`) {
			return "", false
		}
		inner := arg[3 : len(arg)-3]
		if strings.Contains(inner, "${") {
			return "", false // interpolated: not a compile-time name
		}
		// A text block's incidental whitespace/newlines are not
		// part of the value; an event name is one line, so
		// anything still multi-line is not a plain name either.
		inner = strings.Trim(inner, " \t\r\n")
		if strings.ContainsAny(inner, "\"\n\r") {
			return "", false
		}
		return inner, true
	}
	if len(arg) < 2 || arg[0] != '"' || arg[len(arg)-1] != '"' {
		return "", false
	}
	var b strings.Builder
	for i := 1; i < len(arg)-1; i++ {
		if arg[i] == '\\' && i+1 < len(arg)-1 {
			b.WriteByte(arg[i+1])
			i++
			continue
		}
		b.WriteByte(arg[i])
	}
	if strings.Contains(b.String(), `"`) {
		return "", false
	}
	return b.String(), true
}

// stringLiteral evaluates a string argument: a plain "..." literal, a
// """...""" raw string / Java text block, or a '+'-concatenation of
// plain literals ("Fir" + "ed" is the compile-time constant "Fired").
// Anything else (a variable, a call, a concatenation with a
// non-literal part, an interpolated raw string) reports false and the
// caller skips the name check, as for computed names.
func stringLiteral(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	// A parenthesised literal ("Fired") is the same literal.
	for len(arg) >= 2 && arg[0] == '(' && arg[len(arg)-1] == ')' {
		inner := strings.TrimSpace(arg[1 : len(arg)-1])
		if inner == arg {
			break
		}
		arg = inner
	}
	parts := splitConcat(arg)
	if len(parts) > 1 {
		var b strings.Builder
		for _, p := range parts {
			v, ok := singleStringLiteral(strings.TrimSpace(p))
			if !ok {
				return "", false
			}
			b.WriteString(v)
		}
		return b.String(), true
	}
	return singleStringLiteral(arg)
}

// splitNamedArg splits a Kotlin named argument ("name = value") into
// its parameter name and value. It reports false for a positional
// argument (no top-level '=' with an identifier before it) and for
// '==' comparisons. A Java assignment expression (x = y) splits the
// same way, which is what dispatchEvent receives anyway.
func splitNamedArg(arg string) (name, value string, named bool) {
	arg = strings.TrimSpace(arg)
	for i := 0; i < len(arg); i++ {
		c := arg[i]
		if c == '"' || c == '\'' {
			end, _ := skipQuoted(arg, i)
			i = end
			continue
		}
		if c == '=' {
			if i+1 < len(arg) && arg[i+1] == '=' {
				return "", arg, false
			}
			n := strings.TrimSpace(arg[:i])
			if dispatchIdentRe.MatchString(n) {
				return n, strings.TrimSpace(arg[i+1:]), true
			}
			return "", arg, false
		}
		if c == '(' || c == '[' || c == '{' || c == '.' || c == ',' {
			return "", arg, false
		}
	}
	return "", arg, false
}

// stripNamedArg strips a Kotlin named-argument prefix (component =
// this, eventName = "Wrong", message = message) so the existing
// checks see the value. A '==' comparison is not a named argument
// and is left alone; a Java assignment expression (x = y) strips to
// the assigned value, which is what dispatchEvent receives anyway.
func stripNamedArg(arg string) string {
	if _, value, named := splitNamedArg(arg); named {
		return value
	}
	return arg
}

// reorderDispatchArgs resolves Kotlin named arguments by parameter
// name into the canonical dispatchEvent order — component, eventName,
// then the event's parameters — so the checks below can read args[1]
// and args[2:] positionally. Kotlin named arguments may arrive in
// any order, and reading them positionally used to skip every check
// on a reordered call (P1-02). Positional arguments fill the slots
// in order, as before. It returns nil when an argument cannot be
// placed at all (an unknown or duplicate name, a positional argument
// after a named one, or more arguments than slots): the caller then
// checks only the event name — and only when it was given by name —
// and skips the count and sequential checks rather than running them
// on the wrong slots. Otherwise it returns the placed values in slot
// order ("" for a slot no argument filled) and whether every slot
// was filled: a call that placed all its arguments but left a slot
// empty is still countable — a named argument is one value, so the
// placed values are fewer than the parameters — but the sequential
// check needs the full order and is skipped then.
func reorderDispatchArgs(args []string, params []string) ([]string, bool) {
	slots := make([]string, 0, len(params)+2)
	slots = append(slots, "component", "eventName")
	slots = append(slots, params...)
	slotIndex := make(map[string]int, len(slots))
	for i, s := range slots {
		slotIndex[s] = i
	}
	ordered := make([]string, len(slots))
	filled := make([]bool, len(slots))
	seenNamed := false
	pos := 0
	for _, arg := range args {
		if name, value, named := splitNamedArg(arg); named {
			seenNamed = true
			idx, ok := slotIndex[name]
			if !ok || filled[idx] {
				return nil, false
			}
			ordered[idx] = value
			filled[idx] = true
			continue
		}
		if seenNamed {
			return nil, false // positional after named: not valid Kotlin
		}
		if pos >= len(slots) {
			return nil, false
		}
		ordered[pos] = stripNamedArg(arg)
		filled[pos] = true
		pos++
	}
	for _, f := range filled {
		if !f {
			return ordered, false
		}
	}
	return ordered, true
}

// expandVarargs expands a single trailing argument that is a varargs
// array into the values the dispatcher actually receives: Java
// `new Object[]{a, b}` carries two values, not one, and Kotlin
// `*arrayOf(a, b)` spreads the same way. A single array variable
// cannot be counted, so it is left as one value. A cast in front of
// the array (`(Object[]) new Object[]{a, b}` — legal Java, used to
// pin the array type) is stripped first, or the cast value counts
// as one argument instead of two (P2-03).
func expandVarargs(values []string) []string {
	if len(values) != 1 {
		return values
	}
	arg := strings.TrimSpace(values[0])
	if strings.HasPrefix(arg, "*") {
		rest := strings.TrimSpace(arg[1:])
		if strings.HasPrefix(rest, "arrayOf") {
			open := strings.Index(rest, "(")
			if open >= 0 && strings.HasSuffix(rest, ")") {
				inner := strings.TrimSpace(rest[open+1 : len(rest)-1])
				if inner == "" {
					return nil
				}
				return splitParams(inner)
			}
		}
		return values
	}
	// Strip leading (Type) / (Type[]) casts: a cast is a balanced
	// parenthesised type name, not an expression — `(a + b)` is not
	// a type, so it is left alone.
	for strings.HasPrefix(arg, "(") {
		depth := 0
		end := -1
		for i := 0; i < len(arg); i++ {
			switch arg[i] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					end = i
				}
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 || !castTypeRe.MatchString(strings.TrimSpace(arg[1:end])) {
			break
		}
		arg = strings.TrimSpace(arg[end+1:])
	}
	if strings.HasPrefix(arg, "new ") {
		open := strings.Index(arg, "{")
		if open >= 0 && strings.HasSuffix(arg, "}") {
			inner := strings.TrimSpace(arg[open+1 : len(arg)-1])
			if inner == "" {
				return nil
			}
			return splitParams(inner)
		}
	}
	return values
}

// castTypeRe is a Java type name as it appears in a cast: a dotted
// identifier with optional [] suffixes, no operators or spaces.
var castTypeRe = regexp.MustCompile(`^[\p{L}_$][\p{L}\p{N}_$.]*(\[\])*$`)

func (r *DispatchEventRule) Check(ctx *SourceContext) []Diagnostic {
	var diags []Diagnostic
	files := make(map[string]SourceFile, len(ctx.Files))
	for _, f := range ctx.Files {
		files[f.Path] = f
	}
	// The comment-strip + literal-blanking of a file is computed
	// once per file, not once per event method in it: a file with
	// N events used to pay N whole-file strips.
	type strippedFile struct{ text, blank string }
	stripped := make(map[string]strippedFile, len(ctx.Files))
	for _, d := range ctx.Decls {
		if d.Kind != "event" {
			continue
		}
		f, ok := files[d.File]
		if !ok {
			continue
		}
		sf, ok := stripped[d.File]
		if !ok {
			text := codeText(f.Lines)
			sf = strippedFile{text: text, blank: blankLiteralContents(text)}
			stripped[d.File] = sf
		}
		body, bodyLine := eventMethodBody(f, d, sf.text, sf.blank)
		if body == "" {
			continue
		}
		// Calls are searched for in the literal-blanked body, so
		// dispatchEvent text inside a log string is never parsed
		// as a real call. Blanking preserves every offset, so the
		// argument list is then parsed from the unblanked body at
		// the same offsets — the event-name literal stays readable.
		blankBody := blankLiteralContents(body)
		// Find dispatchEvent calls: EventDispatcher.dispatchEvent
		// or a bare dispatchEvent (static import). A different
		// qualifier (foo.dispatchEvent) is some other method —
		// not the MIT dispatcher — so it is skipped.
		searchFrom := 0
		for {
			idx := strings.Index(blankBody[searchFrom:], "dispatchEvent")
			if idx < 0 {
				break
			}
			callAt := searchFrom + idx
			// Word boundary first: without it, "dispatchEvent"
			// matches inside longer identifiers (myDispatchEvent,
			// redispatchEvent) and the "call" that follows is
			// parsed as an event dispatch.
			if callAt > 0 {
				if c := blankBody[callAt-1]; c == '_' || c == '$' ||
					(c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
					searchFrom = callAt + len("dispatchEvent")
					continue
				}
			}
			// The qualifier, if any, ends right before the name.
			// Whitespace is collapsed first, so a qualifier
			// split across lines ("EventDispatcher\n    .") still
			// matches.
			before := strings.TrimRight(blankBody[:callAt], " \t\n\r")
			before = stripWhitespace.Replace(before)
			otherQualifier := false
			if strings.HasSuffix(before, ".") {
				// The full dotted qualifier, not a suffix of it:
				// "com.other.EventDispatcher." used to pass the
				// old HasSuffix("EventDispatcher.") check, so a
				// foreign dispatcher was parsed as MIT's. Only
				// the bare name and MIT's fully-qualified name
				// count.
				qual := before[:len(before)-1]
				i := len(qual)
				for i > 0 {
					c := qual[i-1]
					if c == '.' || c == '_' || c == '$' ||
						(c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
						i--
					} else {
						break
					}
				}
				qual = qual[i:]
				if qual != "EventDispatcher" && qual != "com.google.appinventor.components.runtime.EventDispatcher" {
					otherQualifier = true
				}
			}
			after := callAt + len("dispatchEvent")
			j := after
			for j < len(blankBody) && (blankBody[j] == ' ' || blankBody[j] == '\t' || blankBody[j] == '\n' || blankBody[j] == '\r') {
				j++
			}
			callLine := bodyLine + strings.Count(blankBody[:callAt], "\n")
			searchFrom = after
			if otherQualifier || j >= len(body) || body[j] != '(' {
				continue
			}
			args, _, ok := parseCallArgs(body, j)
			if !ok || len(args) < 2 {
				continue
			}
			// Kotlin named arguments (component = this, eventName =
			// "Wrong", message = message) may arrive in any order:
			// resolve them by parameter name into the canonical
			// order (component, eventName, then the event's
			// parameters) before the checks below read args[1] /
			// args[2:] positionally — reading a reordered call
			// positionally used to skip every check (P1-02). When
			// the order cannot be established, only the event name
			// is checked — and only when it was given by name —
			// and the count and sequential checks are skipped
			// rather than run on the wrong slots.
			orderOK := true
			countOnly := false
			nameArg := ""
			nameKnown := false
			anyNamed := false
			for _, a := range args {
				if _, _, named := splitNamedArg(a); named {
					anyNamed = true
					break
				}
			}
			if anyNamed {
				ordered, complete := reorderDispatchArgs(args, d.ParamNames)
				if ordered == nil {
					orderOK = false
					for _, a := range args {
						if n, v, named := splitNamedArg(a); named && n == "eventName" {
							nameArg, nameKnown = v, true
							break
						}
					}
					if !nameKnown {
						continue // cannot establish anything about this call
					}
				} else {
					args = ordered
					nameArg, nameKnown = args[1], true
					if !complete {
						// Placed but a slot is empty: countable (a
						// named argument is one value) but not
						// sequentially checkable.
						countOnly = true
					}
				}
			} else {
				for i := range args {
					args[i] = stripNamedArg(args[i])
				}
				nameArg, nameKnown = args[1], true
			}
			fileRef := fmt.Sprintf("%s:%d", d.File, callLine)
			// The parameters the values are meant for: the
			// enclosing event's, unless the name turns out to be a
			// different event that exists in this component — then
			// the count/sequential checks use that event's
			// parameters, not the enclosing event's.
			params := d.ParamNames
			var namedEvent *blockDecl
			if name, ok := stringLiteral(nameArg); ok && name != d.Name {
				// R2-M1: only events of THIS component (same
				// enclosing class) count — in a multi-component
				// project another component's same-named event
				// used to drive the count/sequential checks with
				// its own parameters.
				for i := range ctx.Decls {
					if ctx.Decls[i].Kind == "event" && ctx.Decls[i].Class == d.Class && ctx.Decls[i].Name == name {
						namedEvent = &ctx.Decls[i]
						params = namedEvent.ParamNames
						break
					}
				}
			}
			// 1. Event-name mismatch (string literals only).
			if name, ok := stringLiteral(nameArg); ok && name != d.Name {
				msg := fmt.Sprintf("dispatchEvent in event %q passes the event name %q — the event never fires, because no event with that name exists. The name must be %q.", d.Name, name, d.Name)
				if namedEvent != nil {
					msg = fmt.Sprintf("dispatchEvent in event %q passes the event name %q — the name must match the enclosing event method, so it must be %q. %q is a different event in this component, and dispatching it from here is out of contract.", d.Name, name, d.Name, name)
				}
				diags = append(diags, Diagnostic{
					Level:      "ERROR",
					Message:    msg,
					File:       fileRef,
					Suggestion: fmt.Sprintf("Change the event name argument to %q.", d.Name),
				})
			}
			// The order could not be established (reordered named
			// arguments that do not resolve): the name check above
			// is all that can be said — the count and sequential
			// checks need the values in slot order.
			if !orderOK {
				continue
			}
			// 2. Arguments-count mismatch. A single
			// `new Object[]{...}` varargs array carries as many
			// values as it holds, not one — unless the call used
			// named arguments and left a slot empty (countOnly):
			// a named argument is one value, so the placed values
			// are counted as they stand, with no expansion.
			var values []string
			if countOnly {
				for _, v := range args[2:] {
					if v != "" {
						values = append(values, v)
					}
				}
			} else {
				values = expandVarargs(args[2:])
			}
			if len(values) != len(params) {
				which := d.Name
				if namedEvent != nil {
					which = namedEvent.Name
				}
				diags = append(diags, Diagnostic{
					Level:      "ERROR",
					Message:    fmt.Sprintf("dispatchEvent in event %q passes %d argument(s) but the event %q declares %d parameter(s) — the event fires with the wrong data, or not at all.", d.Name, len(values), which, len(params)),
					File:       fileRef,
					Suggestion: fmt.Sprintf("Pass exactly %d argument(s), matching the event's parameters in order.", len(params)),
				})
				continue
			}
			// A placed-but-incomplete named-args call has no full
			// order to check sequentially — the count check above
			// is all that can be said about it.
			if countOnly {
				continue
			}
			// 3. Sequential variable names (warning): a plain
			// variable in slot i that IS a parameter name must be
			// parameter i — anything else in the slot (a literal,
			// a call, an expression, or a local derived from a
			// parameter) is fine. Passing a computed value is
			// legal: dispatchEvent just forwards values, so
			// warning about a non-parameter identifier would tell
			// the user to change correct code.
			// One swapped pair is one warning, not two: the two
			// misplaced slots describe the same swap.
			slotOf := func(name string) int {
				for i, p := range params {
					if p == name {
						return i
					}
				}
				return -1
			}
			seenSlot := make([]bool, len(values))
			for i, arg := range values {
				if seenSlot[i] {
					continue
				}
				arg = strings.TrimSpace(arg)
				if !dispatchIdentRe.MatchString(arg) {
					continue
				}
				j := slotOf(arg)
				if j < 0 || j == i {
					continue
				}
				other := strings.TrimSpace(values[j])
				if j < len(values) && dispatchIdentRe.MatchString(other) && slotOf(other) == i {
					seenSlot[i], seenSlot[j] = true, true
					diags = append(diags, Diagnostic{
						Level:      "WARNING",
						Message:    fmt.Sprintf("dispatchEvent in event %q passes %q and %q swapped — %q sits in the slot of parameter %q and %q sits in the slot of parameter %q, so the arguments are out of order and the event receives the values swapped.", d.Name, arg, other, arg, params[i], other, params[j]),
						File:       fileRef,
						Suggestion: fmt.Sprintf("Pass the parameters in declaration order: %s.", strings.Join(params, ", ")),
					})
					continue
				}
				diags = append(diags, Diagnostic{
					Level:      "WARNING",
					Message:    fmt.Sprintf("dispatchEvent in event %q passes %q in the slot of parameter %q — the arguments are out of order, so the event receives the values swapped.", d.Name, arg, params[i]),
					File:       fileRef,
					Suggestion: fmt.Sprintf("Pass the parameters in declaration order: %s.", strings.Join(params, ", ")),
				})
			}
		}
	}
	return diags
}
