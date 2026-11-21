package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// applyDefaultArgs validates the aixfy.yml `default_args:` map against
// the real method signatures in components.json at path and writes each
// default into the matching parameter as `defaultValue` (+ the matching
// `defaultValueType`). An empty map leaves the file untouched, so a
// project without the key builds byte-identically to before.
//
// The fields written are the exact ones MIT's own processor emits for
// a parameter annotated with @DefaultValue — no invented fields, so
// the Designer, the block-image renderer and documentation.md all read
// them the same way they read an annotation default. A default already
// on the parameter (from @DefaultValue in the source) is overwritten:
// the config is the author's explicit choice at build time.
//
// Every failure names the component, method and parameter, e.g.
// `default_args: PropTest.TriggerEvent: unknown parameter "msg"`.
// Unknown component/method/parameter, a value of the wrong type for
// the parameter, and a type that takes no default (component, any,
// ...) are all hard errors: a bad default must fail the build, never
// ship silently.
//
// What the defaults do NOT do: the Java method is unchanged, and
// App Inventor has no "call with fewer arguments" — the live
// Designer does not pre-fill an extension method's sockets from
// components.json (MIT hardcodes socket defaults for its built-in
// components only). The defaults surface where components.json is
// read: the generated block images show the default in the socket
// and documentation.md lists it next to the parameter.
func applyDefaultArgs(path string, defaults map[string]map[string]interface{}) error {
	if len(defaults) == 0 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("default_args: read components.json: %w", err)
	}
	var comps []map[string]interface{}
	if err := json.Unmarshal(data, &comps); err != nil {
		return fmt.Errorf("default_args: parse components.json: %w", err)
	}

	// Index components by name, and each component's methods by name.
	compIndex := make(map[string]map[string]interface{}, len(comps))
	for _, comp := range comps {
		if name, _ := comp["name"].(string); name != "" {
			if _, dup := compIndex[name]; !dup {
				compIndex[name] = comp
			}
		}
	}

	// Sorted keys, so the first error is deterministic (Go maps
	// iterate in random order).
	keys := make([]string, 0, len(defaults))
	for k := range defaults {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, key := range keys {
		params := defaults[key]
		compName, methodName, ok := strings.Cut(key, ".")
		if !ok || compName == "" || methodName == "" || strings.Contains(methodName, ".") {
			return fmt.Errorf("default_args: key %q must be \"Component.Method\"", key)
		}
		comp, ok := compIndex[compName]
		if !ok {
			return fmt.Errorf("default_args: no component named %q", compName)
		}
		method, methodNames, err := findMethod(comp, methodName)
		if err != nil {
			return fmt.Errorf("default_args: %s: %v (methods: %s)", compName, err, strings.Join(methodNames, ", "))
		}
		paramIndex, paramNames, err := indexMethodParams(method)
		if err != nil {
			return fmt.Errorf("default_args: %s.%s: %v", compName, methodName, err)
		}
		paramKeys := make([]string, 0, len(params))
		for p := range params {
			paramKeys = append(paramKeys, p)
		}
		sort.Strings(paramKeys)
		for _, paramName := range paramKeys {
			param, ok := paramIndex[paramName]
			if !ok {
				return fmt.Errorf("default_args: %s.%s: unknown parameter %q (parameters: %s)", compName, methodName, paramName, strings.Join(paramNames, ", "))
			}
			defValue, defType, err := encodeParamDefault(compName, methodName, param, params[paramName])
			if err != nil {
				return err
			}
			param["defaultValue"] = defValue
			param["defaultValueType"] = defType
		}
	}

	// Same rewrite as incrementComponentVersions in build.go:
	// unmarshal into generic maps and re-marshal indented, so no
	// field the processor wrote is dropped. No HTML escaping
	// (marshalMetadataJSON): MarshalIndent would turn the literal
	// "<" in e.g. a text default into \u003c.
	updated, err := marshalMetadataJSON(comps)
	if err != nil {
		return fmt.Errorf("default_args: encode components.json: %w", err)
	}
	return replaceFileAtomic(path, updated)
}

// findMethod returns the method map named methodName on comp, or an
// error plus the component's method names (for the error message).
func findMethod(comp map[string]interface{}, methodName string) (map[string]interface{}, []string, error) {
	methods, _ := comp["methods"].([]interface{})
	var names []string
	for _, mVal := range methods {
		m, ok := mVal.(map[string]interface{})
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		names = append(names, name)
		if name == methodName {
			return m, names, nil
		}
	}
	return nil, names, fmt.Errorf("no method named %q", methodName)
}

// indexMethodParams indexes a method's params by name and returns
// the param names in order (for error messages).
func indexMethodParams(method map[string]interface{}) (map[string]map[string]interface{}, []string, error) {
	raw, ok := method["params"]
	if !ok {
		return nil, nil, fmt.Errorf("method has no parameters")
	}
	params, ok := raw.([]interface{})
	if !ok {
		return nil, nil, fmt.Errorf("method params are not a list")
	}
	index := make(map[string]map[string]interface{}, len(params))
	var names []string
	for _, pVal := range params {
		p, ok := pVal.(map[string]interface{})
		if !ok {
			continue
		}
		name, _ := p["name"].(string)
		if name == "" {
			continue
		}
		if _, dup := index[name]; !dup {
			index[name] = p
			names = append(names, name)
		}
	}
	return index, names, nil
}

// encodeParamDefault turns one YAML value into the (defaultValue,
// defaultValueType) strings components.json carries for the
// parameter, checking the value against the parameter's real YAIL
// type and helper. Errors name the component, method and parameter.
func encodeParamDefault(compName, methodName string, param map[string]interface{}, value interface{}) (string, string, error) {
	where := compName + "." + methodName
	paramName, _ := param["name"].(string)
	paramType, _ := param["type"].(string)

	// Helper parameters first: their YAIL type is the underlying
	// Java type (e.g. a fully-qualified enum), not the text the user
	// sees — the helper decides what the value must be.
	if helper, ok := param["helper"].(map[string]interface{}); ok {
		helperType, _ := helper["type"].(string)
		switch helperType {
		case "OPTION_LIST":
			s, ok := value.(string)
			if !ok {
				return "", "", fmt.Errorf("default_args: %s: parameter %q is an option list but the default is %s", where, paramName, describeYAMLValue(value))
			}
			data, _ := helper["data"].(map[string]interface{})
			options, _ := data["options"].([]interface{})
			var names []string
			for _, oVal := range options {
				o, ok := oVal.(map[string]interface{})
				if !ok {
					continue
				}
				name, _ := o["name"].(string)
				optValue, _ := o["value"].(string)
				names = append(names, name)
				if s == name || (optValue != "" && s == optValue) {
					// The block image renders the dropdown from
					// defaultOpt, not from defaultValue, so set
					// both: the image shows the chosen option.
					data["defaultOpt"] = name
					return name, "text", nil
				}
			}
			return "", "", fmt.Errorf("default_args: %s: parameter %q: %q is not an option (options: %s)", where, paramName, s, strings.Join(names, ", "))
		case "ASSET":
			s, ok := value.(string)
			if !ok {
				return "", "", fmt.Errorf("default_args: %s: parameter %q is an asset path but the default is %s", where, paramName, describeYAMLValue(value))
			}
			return s, "text", nil
		}
	}

	switch paramType {
	case "text":
		s, ok := value.(string)
		if !ok {
			return "", "", fmt.Errorf("default_args: %s: parameter %q is text but the default is %s", where, paramName, describeYAMLValue(value))
		}
		if isColorParam(param) {
			if !isColorDefault(s) {
				return "", "", fmt.Errorf("default_args: %s: parameter %q is a color but the default %q is not a color (want #RRGGBB, #AARRGGBB or &HRRGGBB)", where, paramName, s)
			}
			return s, "color", nil
		}
		return s, "text", nil
	case "number":
		switch v := value.(type) {
		case int:
			return strconv.Itoa(v), "number", nil
		case int64:
			return strconv.FormatInt(v, 10), "number", nil
		case float64:
			return strconv.FormatFloat(v, 'g', -1, 64), "number", nil
		default:
			return "", "", fmt.Errorf("default_args: %s: parameter %q is a number but the default is %s", where, paramName, describeYAMLValue(value))
		}
	case "boolean":
		b, ok := value.(bool)
		if !ok {
			return "", "", fmt.Errorf("default_args: %s: parameter %q is boolean but the default is %s", where, paramName, describeYAMLValue(value))
		}
		return strconv.FormatBool(b), "boolean", nil
	case "list":
		items, ok := value.([]interface{})
		if !ok {
			return "", "", fmt.Errorf("default_args: %s: parameter %q is a list but the default is %s", where, paramName, describeYAMLValue(value))
		}
		// An empty list encodes to "" — and the block renderer
		// splits "" on "," into ONE empty item, so an empty default
		// would render as a list with one empty item instead of an
		// empty list. Fail loudly instead.
		if len(items) == 0 {
			return "", "", fmt.Errorf("default_args: %s: parameter %q: an empty list is not a valid default — the block renderer would show one empty item instead of an empty list", where, paramName)
		}
		// The block renderer splits a list default on "," to draw
		// the make-a-list shadow block, so the encoding is the
		// comma-joined items — and an item holding a comma would
		// silently split into two.
		parts := make([]string, 0, len(items))
		for _, item := range items {
			part, err := formatScalar(item)
			if err != nil {
				return "", "", fmt.Errorf("default_args: %s: parameter %q: list items must be text, numbers or booleans: %v", where, paramName, err)
			}
			if strings.Contains(part, ",") {
				return "", "", fmt.Errorf("default_args: %s: parameter %q: list item %q holds a comma, which the block renderer would split", where, paramName, part)
			}
			parts = append(parts, part)
		}
		return strings.Join(parts, ","), "list", nil
	case "dictionary":
		m, ok := value.(map[string]interface{})
		if !ok {
			return "", "", fmt.Errorf("default_args: %s: parameter %q is a dictionary but the default is %s", where, paramName, describeYAMLValue(value))
		}
		// An empty dictionary encodes to "" — and the renderer
		// splits "" on "," into ONE empty pair, so an empty default
		// would render as a dictionary with one empty pair instead
		// of an empty dictionary. Fail loudly instead.
		if len(m) == 0 {
			return "", "", fmt.Errorf("default_args: %s: parameter %q: an empty dictionary is not a valid default — the block renderer would show one empty pair instead of an empty dictionary", where, paramName)
		}
		// Same "," split as lists (the renderer splits pairs on
		// ","), plus ":" splits each pair — so neither may appear
		// in a key or a value. Keys are sorted: YAML maps have no
		// order, and the build must stay reproducible.
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, k := range keys {
			if strings.ContainsAny(k, ",:") {
				return "", "", fmt.Errorf("default_args: %s: parameter %q: dictionary key %q holds a comma or colon, which the block renderer would split", where, paramName, k)
			}
			v, err := formatScalar(m[k])
			if err != nil {
				return "", "", fmt.Errorf("default_args: %s: parameter %q: dictionary values must be text, numbers or booleans: %v", where, paramName, err)
			}
			if strings.ContainsAny(v, ",:") {
				return "", "", fmt.Errorf("default_args: %s: parameter %q: dictionary value %q holds a comma or colon, which the block renderer would split", where, paramName, v)
			}
			pairs = append(pairs, k+":"+v)
		}
		return strings.Join(pairs, ","), "dictionary", nil
	default:
		return "", "", fmt.Errorf("default_args: %s: parameter %q has type %q, which takes no default (supported: text, number, boolean, list, dictionary)", where, paramName, paramType)
	}
}

// isColorParam reports whether the parameter is a color: the
// processor writes isColor as the @IsColor value (a string such as
// "white") or as a JSON boolean in older output.
func isColorParam(param map[string]interface{}) bool {
	switch v := param["isColor"].(type) {
	case string:
		return v != ""
	case bool:
		return v
	default:
		return false
	}
}

// isColorDefault accepts the color spellings the block renderer
// understands: #RRGGBB, #AARRGGBB, &HRRGGBB, &HAARRGGBB.
func isColorDefault(s string) bool {
	hex := s
	switch {
	case strings.HasPrefix(hex, "#"):
		hex = hex[1:]
	case strings.HasPrefix(hex, "&H"):
		hex = hex[2:]
	default:
		return false
	}
	if len(hex) != 6 && len(hex) != 8 {
		return false
	}
	for _, r := range hex {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

// formatScalar renders one YAML scalar the way components.json
// stores it (defaultValue is always a string). Containers are an
// error, not a guess.
func formatScalar(v interface{}) (string, error) {
	switch t := v.(type) {
	case string:
		return t, nil
	case bool:
		return strconv.FormatBool(t), nil
	case int:
		return strconv.Itoa(t), nil
	case int64:
		return strconv.FormatInt(t, 10), nil
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64), nil
	case nil:
		return "", fmt.Errorf("empty value")
	default:
		return "", fmt.Errorf("a list or mapping is not a scalar value")
	}
}

// describeYAMLValue renders a YAML value for an error message:
// "a number (42)", "a boolean (true)", "a list", "a mapping".
func describeYAMLValue(v interface{}) string {
	switch t := v.(type) {
	case string:
		return fmt.Sprintf("a string (%q)", t)
	case bool:
		return fmt.Sprintf("a boolean (%v)", t)
	case int:
		return fmt.Sprintf("a number (%d)", t)
	case int64:
		return fmt.Sprintf("a number (%d)", t)
	case float64:
		return fmt.Sprintf("a number (%s)", strconv.FormatFloat(t, 'g', -1, 64))
	case []interface{}:
		return "a list"
	case map[string]interface{}:
		return "a mapping"
	case nil:
		return "empty"
	default:
		return fmt.Sprintf("a %T value", v)
	}
}
