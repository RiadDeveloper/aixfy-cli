package commands

import (
	"testing"

	"aixfy/pkg/resolver"
)

// hasMergeableDep backs the merge tripwire (J12 AarRes, Phase 4):
// a resolved list with no compile/runtime artifact merges nothing,
// so the build must fail loudly instead of shipping an .aix with
// its dependencies silently dropped.
func TestHasMergeableDep(t *testing.T) {
	cases := []struct {
		name string
		deps []resolver.Artifact
		want bool
	}{
		{"empty", nil, false},
		{"provided only", []resolver.Artifact{{Coordinate: "com.example:lib:1.0", Scope: resolver.ScopeProvided}}, false},
		{"compile", []resolver.Artifact{{Coordinate: "com.example:lib:1.0", Scope: resolver.ScopeCompile}}, true},
		{"runtime", []resolver.Artifact{{Coordinate: "com.example:lib:1.0", Scope: resolver.ScopeRuntime}}, true},
		{"mixed", []resolver.Artifact{
			{Coordinate: "com.example:a:1.0", Scope: resolver.ScopeProvided},
			{Coordinate: "com.example:b:1.0", Scope: resolver.ScopeCompile},
		}, true},
	}
	for _, tc := range cases {
		if got := hasMergeableDep(tc.deps); got != tc.want {
			t.Errorf("%s: hasMergeableDep = %v, want %v", tc.name, got, tc.want)
		}
	}
}
