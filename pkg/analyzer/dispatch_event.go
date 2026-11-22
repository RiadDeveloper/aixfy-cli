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
//  3. sequential variable names: trailing arguments that are plain
//     variables must name the event's parameters, in declaration order.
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

var dispatchIdentRe = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// codeText strips // and /* */ comments from source lines, replacing
// them with spaces so offsets and line numbers survive, while leaving
// string and char literals intact — the event-name literal has to
// stay readable, and a brace inside a string must not unbalance the
// body scan.
func codeText(lines []string) string {
	var b strings.Builder
	inBlock := false
	for _, line := range lines {
		i := 0
		for i < len(line) {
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

// eventMethodBody returns the brace body of an event method as code
// text (comments stripped, strings intact), or "" when the method has
// no brace body. startLine is the 1-based line the body opens on.
func eventMethodBody(f SourceFile, d blockDecl) (string, int) {
	text := codeText(f.Lines)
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
	for ; i < len(text); i++ {
		switch text[i] {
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
	for j := bodyStart; j < len(text); j++ {
		switch text[j] {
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
// comma inside one never splits.
func parseCallArgs(text string, open int) ([]string, int, bool) {
	depth := 0
	i := open
	for ; i < len(text); i++ {
		c := text[i]
		if c == '"' || c == '\'' {
			quote := c
			i++
			for i < len(text) && text[i] != quote {
				if text[i] == '\\' {
					i++
				}
				i++
			}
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

// stringLiteral unquotes a plain "..." literal (unescaping \" and
// \\), or reports false when the argument is not a plain literal.
func stringLiteral(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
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
	return b.String(), true
}

func (r *DispatchEventRule) Check(ctx *SourceContext) []Diagnostic {
	var diags []Diagnostic
	files := make(map[string]SourceFile, len(ctx.Files))
	for _, f := range ctx.Files {
		files[f.Path] = f
	}
	for _, d := range ctx.Decls {
		if d.Kind != "event" {
			continue
		}
		f, ok := files[d.File]
		if !ok {
			continue
		}
		body, bodyLine := eventMethodBody(f, d)
		if body == "" {
			continue
		}
		// Find dispatchEvent calls: EventDispatcher.dispatchEvent
		// or a bare dispatchEvent (static import). A different
		// qualifier (foo.dispatchEvent) is some other method —
		// not the MIT dispatcher — so it is skipped.
		searchFrom := 0
		for {
			idx := strings.Index(body[searchFrom:], "dispatchEvent")
			if idx < 0 {
				break
			}
			callAt := searchFrom + idx
			// The qualifier, if any, ends right before the name.
			before := strings.TrimRight(body[:callAt], " \t\n\r")
			otherQualifier := false
			if strings.HasSuffix(before, "EventDispatcher.") {
				// The MIT dispatcher — checked.
			} else if strings.HasSuffix(before, ".") {
				otherQualifier = true
			}
			after := callAt + len("dispatchEvent")
			j := after
			for j < len(body) && (body[j] == ' ' || body[j] == '\t' || body[j] == '\n' || body[j] == '\r') {
				j++
			}
			callLine := bodyLine + strings.Count(body[:callAt], "\n")
			searchFrom = after
			if otherQualifier || j >= len(body) || body[j] != '(' {
				continue
			}
			args, _, ok := parseCallArgs(body, j)
			if !ok || len(args) < 2 {
				continue
			}
			fileRef := fmt.Sprintf("%s:%d", d.File, callLine)
			// 1. Event-name mismatch (string literals only).
			if name, ok := stringLiteral(args[1]); ok && name != d.Name {
				diags = append(diags, Diagnostic{
					Level:      "ERROR",
					Message:    fmt.Sprintf("dispatchEvent in event %q passes the event name %q — the event never fires, because no event with that name exists. The name must be %q.", d.Name, name, d.Name),
					File:       fileRef,
					Suggestion: fmt.Sprintf("Change the event name argument to %q.", d.Name),
				})
			}
			// 2. Arguments-count mismatch.
			values := args[2:]
			if len(values) != len(d.ParamNames) {
				diags = append(diags, Diagnostic{
					Level:      "ERROR",
					Message:    fmt.Sprintf("dispatchEvent in event %q passes %d argument(s) but the event declares %d parameter(s) — the event fires with the wrong data, or not at all.", d.Name, len(values), len(d.ParamNames)),
					File:       fileRef,
					Suggestion: fmt.Sprintf("Pass exactly %d argument(s), matching the event's parameters in order.", len(d.ParamNames)),
				})
				continue
			}
			// 3. Sequential variable names (warning): a plain
			// variable in slot i must be parameter i. Anything
			// else in the slot (a literal, a call, an expression)
			// is fine — it fills the slot without naming a
			// parameter.
			for i, arg := range values {
				arg = strings.TrimSpace(arg)
				if !dispatchIdentRe.MatchString(arg) {
					continue
				}
				expected := ""
				if i < len(d.ParamNames) {
					expected = d.ParamNames[i]
				}
				if expected == "" || arg == expected {
					continue
				}
				isParam := false
				for _, p := range d.ParamNames {
					if p == arg {
						isParam = true
						break
					}
				}
				if isParam {
					diags = append(diags, Diagnostic{
						Level:      "WARNING",
						Message:    fmt.Sprintf("dispatchEvent in event %q passes %q in the slot of parameter %q — the arguments are out of order, so the event receives the values swapped.", d.Name, arg, expected),
						File:       fileRef,
						Suggestion: fmt.Sprintf("Pass the parameters in declaration order: %s.", strings.Join(d.ParamNames, ", ")),
					})
				} else {
					diags = append(diags, Diagnostic{
						Level:      "WARNING",
						Message:    fmt.Sprintf("dispatchEvent in event %q passes %q, which is not a parameter of the event — parameter %d is %q.", d.Name, arg, i+1, expected),
						File:       fileRef,
						Suggestion: fmt.Sprintf("Pass the event's parameters in order: %s.", strings.Join(d.ParamNames, ", ")),
					})
				}
			}
		}
	}
	return diags
}
