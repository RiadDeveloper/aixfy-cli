package commands

import "testing"

// Repro: a Java param with a generic type containing a comma is split
// into two bogus params.
func TestAuditParseParamListGenericComma(t *testing.T) {
	params := parseParamList("Map<String, Integer> counts, String name", false)
	t.Logf("parsed: %+v", params)
	if len(params) != 2 {
		t.Fatalf("BUG: expected 2 params, got %d: %+v", len(params), params)
	}
	if params[0].typeName != "Map<String, Integer>" || params[0].name != "counts" {
		t.Errorf("BUG: first param wrong: type=%q name=%q (want Map<String, Integer>/counts)", params[0].typeName, params[0].name)
	}
	if params[1].typeName != "String" || params[1].name != "name" {
		t.Errorf("second param wrong: type=%q name=%q (want String/name)", params[1].typeName, params[1].name)
	}
}

// Nested generics: the inner comma must not split either.
func TestAuditParseParamListNestedGenerics(t *testing.T) {
	params := parseParamList("Map<String, List<Integer>> counts, String name", false)
	if len(params) != 2 {
		t.Fatalf("expected 2 params, got %d: %+v", len(params), params)
	}
	if params[0].typeName != "Map<String, List<Integer>>" || params[0].name != "counts" {
		t.Errorf("first param wrong: type=%q name=%q (want Map<String, List<Integer>>/counts)", params[0].typeName, params[0].name)
	}
}

// Plain params without generics still parse exactly as before.
func TestAuditParseParamListPlain(t *testing.T) {
	params := parseParamList("int a, String b, double c", false)
	if len(params) != 3 {
		t.Fatalf("expected 3 params, got %d: %+v", len(params), params)
	}
	want := []componentParam{{"int", "a"}, {"String", "b"}, {"double", "c"}}
	for i, w := range want {
		if params[i] != w {
			t.Errorf("param %d wrong: got %+v, want %+v", i, params[i], w)
		}
	}
	if got := parseParamList("", false); got != nil {
		t.Errorf("empty list should give nil, got %+v", got)
	}
	if got := parseParamList("List<String> items", false); len(got) != 1 || got[0].typeName != "List<String>" || got[0].name != "items" {
		t.Errorf("single generic param wrong: %+v", got)
	}
}

// Kotlin "name: Type" params with a generic type.
func TestAuditParseParamListKotlinGeneric(t *testing.T) {
	params := parseParamList("counts: Map<String, Integer>, name: String", true)
	if len(params) != 2 {
		t.Fatalf("expected 2 params, got %d: %+v", len(params), params)
	}
	if params[0].typeName != "Map<String, Integer>" || params[0].name != "counts" {
		t.Errorf("first param wrong: type=%q name=%q (want Map<String, Integer>/counts)", params[0].typeName, params[0].name)
	}
	if params[1].typeName != "String" || params[1].name != "name" {
		t.Errorf("second param wrong: type=%q name=%q (want String/name)", params[1].typeName, params[1].name)
	}
}
