package commands

// Audit repro (2026-11-21): default-package component -> broken scaffold.
// Verbatim behaviour of scaffoldJavaTest (test.go:580-583) and
// scaffoldKotlinTest (test.go:642-644) when comp.pkg == "".
import (
	"strings"
	"testing"
)

func TestAuditScaffoldEmptyPackageJava(t *testing.T) {
	out := scaffoldJavaTest(&componentInfo{pkg: "", class: "Foo"})
	if strings.Contains(out, "package ;") {
		t.Errorf("scaffoldJavaTest with empty package emits invalid Java %q", firstLine(out))
	}
}

func TestAuditScaffoldEmptyPackageKotlin(t *testing.T) {
	out := scaffoldKotlinTest(&componentInfo{pkg: "", class: "Foo"})
	if strings.HasPrefix(out, "package \n") {
		t.Errorf("scaffoldKotlinTest with empty package emits invalid Kotlin %q", firstLine(out))
	}
}

func firstLine(s string) string {
	if i := strings.Index(s, "\n"); i >= 0 {
		return s[:i]
	}
	return s
}
