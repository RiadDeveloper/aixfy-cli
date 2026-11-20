package analyzer

import (
	"strings"
	"testing"

	"aixfy/pkg/config"
)

// B11: class regexes accept visibility modifiers (Kotlin) and
// record/sealed/non-sealed (Java).
func TestP2B11_ClassRegexVisibilityAndRecord(t *testing.T) {
	cases := []struct{ lang, src, want string }{
		{"kotlin", "public class Foo {", "Foo"},
		{"kotlin", "internal class Bar {", "Bar"},
		{"kotlin", "private class Baz {", "Baz"},
		{"kotlin", "protected open class Qux {", "Qux"},
		{"java", "public record Point(int x) {", "Point"},
		{"java", "public sealed class Shape permits Circle {", "Shape"},
		{"java", "public non-sealed class Circle extends Shape {", "Circle"},
	}
	for _, tc := range cases {
		var m []string
		if tc.lang == "kotlin" {
			m = ktClassRe.FindStringSubmatch(tc.src)
		} else {
			m = javaClassRe.FindStringSubmatch(tc.src)
		}
		if len(m) < 2 || m[1] != tc.want {
			t.Fatalf("%s %q must match class %s, got %v", tc.lang, tc.src, tc.want, m)
		}
	}
}

// B12: Min-SDK rule flags Base64 (26) and CompletableFuture (24).
func TestP2B12_MinSdkBase64AndCompletableFuture(t *testing.T) {
	cfg := &config.Config{MinSDK: 7}
	ctx := &SourceContext{Cfg: cfg, Files: []SourceFile{
		{Path: "A.java", Lang: "java", Lines: []string{"package x;", "import java.util.Base64;", "public class A { Base64.Encoder e; }"}, Imports: []string{"java.util.Base64"}},
		{Path: "B.java", Lang: "java", Lines: []string{"package x;", "import java.util.concurrent.CompletableFuture;", "public class B { CompletableFuture<String> f; }"}, Imports: []string{"java.util.concurrent.CompletableFuture"}},
	}}
	diags := (&MinSdkApiRule{}).Check(ctx)
	var got26, got24 bool
	for _, d := range diags {
		if strings.Contains(d.Message, "java.util.Base64") && strings.Contains(d.Message, "API 26+") {
			got26 = true
		}
		if strings.Contains(d.Message, "CompletableFuture") && strings.Contains(d.Message, "API 24+") {
			got24 = true
		}
	}
	if !got26 || !got24 {
		t.Fatalf("expected Base64@26 and CompletableFuture@24 diagnostics, got %+v", diags)
	}
}
