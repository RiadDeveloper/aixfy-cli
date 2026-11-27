package analyzer

// C-P2-10: three analyzer nits in rules.go.
// (1) strconv.ParseFloat accepts "NaN"/"Inf" — the Designer cannot
// use those as numeric defaults, so they must warn like any other
// non-numeric default.
// (2) os.Stat errors other than not-exist were treated as "the file
// exists" — the check passed silently. A Stat failure (permissions,
// ENOTDIR, I/O) must say the file could not be checked.
// (3) `assets:` entries (and icon names) were joined onto assets/
// with no ".." check — "../aixfy.yml" resolves to a file that
// exists, so the check blessed a path outside assets/.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/blocks"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

func TestC_P2_10_NumericDefaultNaNInfWarns(t *testing.T) {
	for _, def := range []string{"NaN", "Inf", "+Inf", "-Inf", "Infinity", "nan"} {
		if diags := fixF7dDiags(t, "number", def); len(diags) != 1 {
			t.Fatalf("type number with default %q must warn once, got %+v", def, diags)
		}
	}
	for _, def := range []string{"1.5", "0", "-3", "1e3"} {
		if diags := fixF7dDiags(t, "number", def); len(diags) != 0 {
			t.Fatalf("type number with default %q must pass, got %+v", def, diags)
		}
	}
}

func TestC_P2_10_AssetsTraversalRejected(t *testing.T) {
	dir := t.TempDir()
	// ../aixfy.yml exists (it is the project file itself) — the old
	// code Stat'd it, found it, and passed the entry silently.
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: x\n"), 0644); err != nil {
		t.Fatalf("write aixfy.yml: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "good.png"), []byte("x"), 0644); err != nil {
		t.Fatalf("write good.png: %v", err)
	}
	fs := &services.FileService{Cwd: dir}
	cfg := &config.Config{Assets: []string{"../aixfy.yml", "/etc/passwd", "good.png"}}
	diags := (&AssetIntegrityRule{}).Check(fs, cfg, nil, nil)
	if len(diags) != 2 {
		t.Fatalf("expected 2 ERRORs (traversal + absolute), got %+v", diags)
	}
	for _, d := range diags {
		if d.Level != "ERROR" || !strings.Contains(d.Message, "escapes the assets/ directory") {
			t.Fatalf("unexpected diagnostic: %+v", d)
		}
	}
}

func TestC_P2_10_IconTraversalWarns(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "icon.png"), []byte("x"), 0644); err != nil {
		t.Fatalf("write icon.png: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	fs := &services.FileService{Cwd: dir}
	diags := (&AssetIntegrityRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", IconName: "../icon.png"}}, nil)
	if len(diags) != 1 || diags[0].Level != "WARNING" || !strings.Contains(diags[0].Message, "escapes the assets/ directory") {
		t.Fatalf("traversal icon must warn once, got %+v", diags)
	}
}

func TestC_P2_10_StatErrorIsNotExists(t *testing.T) {
	dir := t.TempDir()
	// assets/foo is a FILE, so Stat(assets/foo/bar.png) fails with
	// ENOTDIR — not IsNotExist. The old code read that as "exists"
	// and passed silently.
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "foo"), []byte("x"), 0644); err != nil {
		t.Fatalf("write foo: %v", err)
	}
	fs := &services.FileService{Cwd: dir}
	cfg := &config.Config{Assets: []string{"foo/bar.png"}}
	diags := (&AssetIntegrityRule{}).Check(fs, cfg, nil, nil)
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, "could not be checked") {
		t.Fatalf("ENOTDIR asset must be one ERROR naming the failed check, got %+v", diags)
	}
	// Same shape for the icon (WARNING level).
	diags = (&AssetIntegrityRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", IconName: "foo/bar.png"}}, nil)
	if len(diags) != 1 || diags[0].Level != "WARNING" || !strings.Contains(diags[0].Message, "could not be checked") {
		t.Fatalf("ENOTDIR icon must be one WARNING naming the failed check, got %+v", diags)
	}
}
