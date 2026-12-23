package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// LabelView shape (real Fast project, phone 2026-12-23): fast.yml
// declares R8+proguard both true, deannonate/gen_docs/
// shadow_blocks true, filter_mit_classes false; the template
// proguard-rules.pro carries the -dontskipnonpubliclibrary-
// classmember typo; sources use Fast positional annotations.
// Migration must carry every setting, fix the typo and rewrite
// the annotations so the first build succeeds.
func TestMigrateFastLabelViewShape(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "LabelView")
	write := func(rel, content string) {
		p := filepath.Join(proj, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("fast.yml", "author: JEWEL\nmin_sdk: 14\nproguard: true\nR8: true\ndesugar_dex: true\ngen_docs: true\nshadow_blocks: true\nauto_version: false\ndeannonate: true\nfilter_mit_classes: false\n")
	write("src/proguard-rules.pro", "-repackageclasses %packageName%.repacked\n-dontskipnonpubliclibraryclasses\n-dontskipnonpubliclibraryclassmember\n")
	write("src/com/jewel/labelview/LabelView.java", `package com.jewel.labelview;
import com.google.appinventor.components.annotations.IsColor;
import com.google.appinventor.components.annotations.Shadow;
import com.google.appinventor.components.annotations.SimpleFunction;
public class LabelView {
  @SimpleFunction("Create a label")
  public void CreateLabel(@Shadow("8") float size, @IsColor("white") int color) {}
}
`)
	write("src/AndroidManifest.xml", "<manifest package=\"com.jewel.labelview\"></manifest>\n")
	write("assets/icon.png", "png")

	dest, err := MigrateFast(filepath.Join(proj, "fast.yml"), true, 0, dir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateFast: %v", err)
	}
	yml, err := os.ReadFile(filepath.Join(dest, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"min_sdk: 14", "proguard: false", "R8: true", "desugar_dex: true",
		"gen_docs: true", "shadow_blocks: true", "auto_version: false",
		"deannonate: true", "filter_mit_classes: false", "JEWEL",
	} {
		if !strings.Contains(string(yml), want) {
			t.Errorf("aixfy.yml missing %q:\n%s", want, yml)
		}
	}
	rules, _ := os.ReadFile(filepath.Join(dest, "src", "proguard-rules.pro"))
	if !strings.Contains(string(rules), "-dontskipnonpubliclibraryclassmembers") ||
		strings.Contains(string(rules), "-dontskipnonpubliclibraryclassmember\n") {
		t.Errorf("proguard typo not fixed:\n%s", rules)
	}
	src, _ := os.ReadFile(filepath.Join(dest, "src", "com", "jewel", "labelview", "LabelView.java"))
	for _, want := range []string{`@SimpleFunction(description = "Create a label")`, `@IsColor @Shadow("white")`} {
		if !strings.Contains(string(src), want) {
			t.Errorf("source missing %q:\n%s", want, src)
		}
	}
}

func TestFixProguardRuleTypos(t *testing.T) {
	fixed, notes := FixProguardRuleTypos("-keep class X { *; }\n-dontskipnonpubliclibraryclassmember\n# -keepclassmember in a comment stays\n")
	if len(notes) != 1 || !strings.Contains(fixed, "-dontskipnonpubliclibraryclassmembers") {
		t.Fatalf("fixed=%q notes=%v", fixed, notes)
	}
	if _, notes := FixProguardRuleTypos("-keep class X { *; }\n"); notes != nil {
		t.Fatalf("clean rules produced notes %v", notes)
	}
}
