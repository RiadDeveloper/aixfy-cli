package commands

import (
	"strings"
	"testing"

	"aixfy/pkg/config"
)

// D-P2-11: dropOverriddenSyncRoots removes the declared roots an
// override replaces from both sync root lists, while the override
// entry itself stays as a provided-scope root.

func TestDropOverriddenSyncRootsDropsDeclared(t *testing.T) {
	cfg := &config.Config{
		Dependencies:         []string{"com.example:lib:2.0"},
		ProvidedDependencies: []string{"com.example:other:1.0"},
		Override:             []string{"com.example:lib:1.0"},
	}
	coords := []string{"com.example:lib:2.0", "com.example:keep:1.0"}
	provided := []string{"com.example:lib:2.0", "com.example:other:1.0", "com.example:lib:1.0"}
	gotCoords, gotProvided := dropOverriddenSyncRoots(cfg, coords, provided)
	if strings.Join(gotCoords, ",") != "com.example:keep:1.0" {
		t.Errorf("compile roots = %v, want [com.example:keep:1.0] (declared lib:2.0 dropped)", gotCoords)
	}
	if strings.Join(gotProvided, ",") != "com.example:other:1.0,com.example:lib:1.0" {
		t.Errorf("provided roots = %v, want [com.example:other:1.0 com.example:lib:1.0] (declared dropped, override kept)", gotProvided)
	}
}

func TestDropOverriddenSyncRootsKeepsSameVersion(t *testing.T) {
	// An override at the same version as the declared root is a
	// no-op: the root stays (it IS the override version).
	cfg := &config.Config{
		Dependencies: []string{"com.example:lib:1.0"},
		Override:     []string{"com.example:lib:1.0"},
	}
	gotCoords, gotProvided := dropOverriddenSyncRoots(cfg,
		[]string{"com.example:lib:1.0"}, []string{"com.example:lib:1.0"})
	if strings.Join(gotCoords, ",") != "com.example:lib:1.0" || strings.Join(gotProvided, ",") != "com.example:lib:1.0" {
		t.Errorf("same-version override dropped its own root: coords=%v provided=%v", gotCoords, gotProvided)
	}
}

func TestDropOverriddenSyncRootsSkipsFileOverrides(t *testing.T) {
	// A local .jar override has no POM to walk, so the declared
	// roots stay exactly as they were.
	cfg := &config.Config{
		Dependencies: []string{"com.example:lib:2.0"},
		Override:     []string{"lib-1.0.jar"},
	}
	gotCoords, gotProvided := dropOverriddenSyncRoots(cfg,
		[]string{"com.example:lib:2.0"}, []string{"com.example:other:1.0"})
	if strings.Join(gotCoords, ",") != "com.example:lib:2.0" || strings.Join(gotProvided, ",") != "com.example:other:1.0" {
		t.Errorf("file override changed the roots: coords=%v provided=%v", gotCoords, gotProvided)
	}
}

func TestDropOverriddenSyncRootsNoOverridesIsNoop(t *testing.T) {
	cfg := &config.Config{Dependencies: []string{"com.example:lib:2.0"}}
	gotCoords, gotProvided := dropOverriddenSyncRoots(cfg,
		[]string{"com.example:lib:2.0"}, []string{"com.example:other:1.0"})
	if strings.Join(gotCoords, ",") != "com.example:lib:2.0" || strings.Join(gotProvided, ",") != "com.example:other:1.0" {
		t.Errorf("no overrides changed the roots: coords=%v provided=%v", gotCoords, gotProvided)
	}
}
