package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Conversion accuracy audit (2026-12-23): rush.yml/fast.yml
// however written must land in aixfy.yml exactly — live where
// Aixfy has the setting, preserved as a comment where it does
// not, never silently dropped or silently changed.

func writeProjFile(t *testing.T, proj, rel, content string) {
	t.Helper()
	p := filepath.Join(proj, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func readAixfyYML(t *testing.T, dest string) (string, map[string]any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dest, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatalf("migrated aixfy.yml does not parse: %v\n%s", err, b)
	}
	return string(b), m
}

func TestMigrateFastYMLVariants(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "VariantExt")
	// Capitalised keys, quoted numbers/booleans, flow list,
	// single-value list, anchors, premium keys, unknown keys.
	writeProjFile(t, proj, "fast.yml", `
Author: "Jane: Doe"
Authors: [Second Author]
Min_SDK: "21"
r8: "true"
proguard: false
desugar_dex: false
gen_docs: yes
compile_sdk: 36
target_platform: Kodular
excludes: com.example:bad-lib
shared_deps: [com.google.code.gson:gson:2.10.1]
xmls:
  - xml/layout.xml
app_assets: app_assets/logo.png
override: [com.google.code.gson:gson:2.11.0]
java_home: /opt/jdk17
resolver: maven
xtend: true
omit_provided_classes: true
apply_rules: true
desugar_core: true
fastguard: true
syntax: 17
jni_libs: [arm64-v8a/libfoo.so]
target_abis: arm64-v8a, x86_64
dependencies: com.example:one:1.0.0
compile_time: [com.example:provided:2.0.0]
provided_dependencies: [com.example:provided2:3.0.0]
repositories: [https://jitpack.io]
assets: [data.json]
default_args: -r -b
R8_fullMode: true
my_custom_key:
  nested: value
version: 1.10
`)
	writeProjFile(t, proj, "src/com/example/VariantExt.java", "package com.example;\npublic class VariantExt {}\n")
	writeProjFile(t, proj, "src/AndroidManifest.xml", "<manifest package=\"com.example\"></manifest>\n")
	writeProjFile(t, proj, "assets/data.json", "{}")
	writeProjFile(t, proj, "assets/arm64-v8a/libfoo.so", "so")
	writeProjFile(t, proj, "cpp/CMakeLists.txt", "cmake_minimum_required(VERSION 3.10)\n")

	dest, err := MigrateFast(filepath.Join(proj, "fast.yml"), false, 0, dir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateFast: %v", err)
	}
	raw, m := readAixfyYML(t, dest)
	checks := map[string]any{
		"min_sdk": 21, "R8": true, "proguard": false,
		"desugar_dex": false, "desugar": false, "gen_docs": true,
		"compile_sdk": 36, "target_platform": "kodular",
		"filter_mit_classes": true, "collect_rules": true,
		"desugar_jdk_libs": true, "obfuscate_strings": true,
		"java_version": 17, "resolver": "maven", "xtend": true,
		"java_home": "/opt/jdk17", "version": "1.10",
	}
	for k, want := range checks {
		if m[k] != want {
			t.Errorf("aixfy.yml %s = %v, want %v\n%s", k, m[k], want, raw)
		}
	}
	authors, _ := m["authors"].([]any)
	if len(authors) != 2 || authors[0] != "Jane: Doe" || authors[1] != "Second Author" {
		t.Errorf("authors = %v\n%s", m["authors"], raw)
	}
	for _, k := range []string{"excludes", "shared_deps", "xmls", "app_assets", "override", "repositories", "assets", "dependencies"} {
		if _, ok := m[k]; !ok {
			t.Errorf("aixfy.yml missing live key %s\n%s", k, raw)
		}
	}
	prov, _ := m["provided_dependencies"].([]any)
	if len(prov) != 2 {
		t.Errorf("provided_dependencies = %v, want compile_time + provided_dependencies merged\n%s", prov, raw)
	}
	native, _ := m["native"].(map[string]any)
	if native == nil {
		t.Fatalf("native: missing\n%s", raw)
	}
	if jni, _ := native["jni_libs"].([]any); len(jni) != 1 || jni[0] != "assets/arm64-v8a/libfoo.so" {
		t.Errorf("native.jni_libs = %v", native["jni_libs"])
	}
	if abis, _ := native["target_abis"].([]any); len(abis) != 2 || abis[0] != "arm64-v8a" || abis[1] != "x86_64" {
		t.Errorf("native.target_abis = %v", native["target_abis"])
	}
	// No-equivalent and unknown keys: preserved, not live.
	for _, k := range []string{"default_args", "R8_fullMode", "my_custom_key"} {
		if _, live := m[k]; live {
			t.Errorf("%s written live, want preserved comment\n%s", k, raw)
		}
		if !strings.Contains(raw, "# "+k+":") && !strings.Contains(raw, "# "+k) {
			t.Errorf("%s not preserved in aixfy.yml\n%s", k, raw)
		}
	}
	if !strings.Contains(raw, "# -r -b") && !strings.Contains(raw, "-r -b") {
		t.Errorf("default_args value lost\n%s", raw)
	}
	// cpp/ rides along out of place.
	if _, err := os.Stat(filepath.Join(dest, "cpp", "CMakeLists.txt")); err != nil {
		t.Errorf("cpp/ not copied: %v", err)
	}
}

func TestMigrateFastDefaultsAndVersionFromAnnotation(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "LabelLike")
	writeProjFile(t, proj, "fast.yml", "author: JEWEL\n")
	writeProjFile(t, proj, "src/com/jewel/LabelLike.java", `package com.jewel;
import com.google.appinventor.components.annotations.DesignerComponent;
@DesignerComponent(version = 1, versionName = "1.1", description = "x", iconName = "icon.png")
public class LabelLike {}
`)
	writeProjFile(t, proj, "assets/icon.png", "png")
	dest, err := MigrateFast(filepath.Join(proj, "fast.yml"), true, 0, dir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateFast: %v", err)
	}
	raw, m := readAixfyYML(t, dest)
	if m["version"] != "1.1" {
		t.Errorf("version = %v, want annotation versionName 1.1\n%s", m["version"], raw)
	}
	if m["min_sdk"] != 14 {
		t.Errorf("min_sdk = %v, want Fast default 14\n%s", m["min_sdk"], raw)
	}
	if m["desugar_dex"] != true || m["desugar"] != true {
		t.Errorf("desugar defaults = %v/%v, want Fast default true\n%s", m["desugar_dex"], m["desugar"], raw)
	}
}

func TestMigrateFastKotlinVariants(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "KtExt")
	// kotlin map form with an old pin Aixfy cannot load: the pin
	// is preserved, the bundled compiler is used, migration
	// still succeeds with a loadable aixfy.yml.
	writeProjFile(t, proj, "fast.yml", "author: A\nmin_sdk: 21\nkotlin:\n  enabled: true\n  compiler_version: 1.9.24\n  mystery: 1\n")
	writeProjFile(t, proj, "src/com/example/KtExt.kt", "package com.example\nclass KtExt\n")
	dest, err := MigrateFast(filepath.Join(proj, "fast.yml"), true, 0, dir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateFast: %v", err)
	}
	raw, m := readAixfyYML(t, dest)
	kt, _ := m["kotlin"].(map[string]any)
	if kt == nil || kt["compiler_version"] != DefaultKtVersion {
		t.Errorf("kotlin = %v, want bundled %s\n%s", m["kotlin"], DefaultKtVersion, raw)
	}
	if !strings.Contains(raw, "1.9.24") {
		t.Errorf("old kotlin pin not preserved\n%s", raw)
	}
	if !strings.Contains(raw, "mystery") {
		t.Errorf("unknown kotlin sub-key not preserved\n%s", raw)
	}
}

func TestMigrateYMLErrorsAreLoud(t *testing.T) {
	cases := map[string]string{
		"multi-doc":      "author: A\n---\nauthor: B\n",
		"dup-case":       "author: A\nAuthor: B\n",
		"dup-exact":      "author: A\nauthor: B\n",
		"fractional-sdk": "author: A\nmin_sdk: 21.5\n",
		"sdk-range":      "author: A\nmin_sdk: 99\n",
		"bad-bool":       "author: A\ngen_docs: banana\n",
	}
	for name, yml := range cases {
		dir := t.TempDir()
		proj := filepath.Join(dir, "BadExt")
		writeProjFile(t, proj, "fast.yml", yml)
		writeProjFile(t, proj, "src/com/example/BadExt.java", "package com.example;\npublic class BadExt {}\n")
		if _, err := MigrateFast(filepath.Join(proj, "fast.yml"), true, 0, dir, nil, nil); err == nil {
			t.Errorf("%s: MigrateFast succeeded, want loud error", name)
		}
		// Nothing moved on a parse error.
		if _, err := os.Stat(filepath.Join(proj, "fast.yml")); err != nil {
			t.Errorf("%s: fast.yml moved despite parse error", name)
		}
	}
}

func TestMigrateRush1Variants(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "RushOne")
	writeProjFile(t, proj, "rush.yml", `
name: RushOne
description: "A: description"
homepage: https://example.com/rushone
license: LICENSE.txt
min_sdk: "19"
version:
  number: "3"
  name: 2.5
  channel: beta
authors: Solo Author
build:
  release:
    optimize: true
    strip: true
  kotlin:
    enable: false
assets:
  icon: icon.png
  other: [data.txt]
deps: com.example:dep:1.0.0
repositories: [https://jitpack.io]
custom_thing: keepme
`)
	writeProjFile(t, proj, "src/AndroidManifest.xml", "<manifest package=\"com.example.rushone\"></manifest>\n")
	writeProjFile(t, proj, "src/com/example/rushone/RushOne.java", "package com.example.rushone;\npublic class RushOne {}\n")
	writeProjFile(t, proj, "icon.png", "png")
	writeProjFile(t, proj, "assets/data.txt", "data")

	dest, err := MigrateRush(filepath.Join(proj, "rush.yml"), true, 0, dir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	raw, m := readAixfyYML(t, dest)
	if m["min_sdk"] != 19 || m["version"] != "2.5" || m["proguard"] != true {
		t.Errorf("min_sdk/version/proguard = %v/%v/%v\n%s", m["min_sdk"], m["version"], m["proguard"], raw)
	}
	if m["homepage"] != "https://example.com/rushone" || m["license"] != "LICENSE.txt" {
		t.Errorf("homepage/license not live: %v %v\n%s", m["homepage"], m["license"], raw)
	}
	if repos, _ := m["repositories"].([]any); len(repos) != 1 {
		t.Errorf("repositories dropped: %v\n%s", m["repositories"], raw)
	}
	for _, want := range []string{"channel", "beta", "strip", "custom_thing", "keepme"} {
		if !strings.Contains(raw, want) {
			t.Errorf("preserved %q missing\n%s", want, raw)
		}
	}
	src, _ := os.ReadFile(filepath.Join(dest, "src/com/example/rushone/RushOne.java"))
	for _, want := range []string{"version = 3", `versionName = "2.5"`, "A: description", "helpUrl", "licenseName", `iconName = "icon.png"`} {
		if !strings.Contains(string(src), want) {
			t.Errorf("source missing %q:\n%s", want, src)
		}
	}
}

func TestMigrateRush2Shape(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "Counter")
	writeProjFile(t, proj, "rush.yaml", `
version: '1.2.0'
min_sdk: 21
homepage: https://github.com/example/counter
license: LICENSE.txt
authors: [Jane]
assets:
  - greeting.txt
dependencies:
  - com.google.code.gson:gson:2.13.1
  - com.example:provided-lib:1.0.0
  - com.example:shared-lib:1.0.0
  - com.example:private-lib:1.0.0
libraries:
  com.google.errorprone:error_prone_annotations: exclude
  com.example:provided-lib: provided
  com.example:shared-lib: shared
  com.example:private-lib: private
original_names:
  - androidx.datastore.core
repositories:
  - https://jitpack.io
kotlin:
  compiler_version: '2.4.20'
desugar: true
`)
	writeProjFile(t, proj, "src/AndroidManifest.xml", "<manifest package=\"com.example.counter\"></manifest>\n")
	writeProjFile(t, proj, "src/com/example/counter/Counter.kt", `package com.example.counter
import com.shreyashsaitwal.rush.annotations.Extension
@Extension(description = "Counts things", icon = "icon.png")
class Counter
`)
	writeProjFile(t, proj, "assets/greeting.txt", "hi")
	writeProjFile(t, proj, "assets/icon.png", "png")
	writeProjFile(t, proj, "res/values/strings.xml", "<resources/>\n")

	dest, err := MigrateRush(filepath.Join(proj, "rush.yaml"), false, 0, dir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	raw, m := readAixfyYML(t, dest)
	if m["version"] != "1.2.0" || m["min_sdk"] != 21 || m["R8"] != true || m["desugar"] != true {
		t.Errorf("version/min_sdk/R8/desugar = %v/%v/%v/%v\n%s", m["version"], m["min_sdk"], m["R8"], m["desugar"], raw)
	}
	deps, _ := m["dependencies"].([]any)
	prov, _ := m["provided_dependencies"].([]any)
	shared, _ := m["shared_deps"].([]any)
	excludes, _ := m["excludes"].([]any)
	joined := func(items []any) string {
		var parts []string
		for _, it := range items {
			parts = append(parts, it.(string))
		}
		return strings.Join(parts, " ")
	}
	if strings.Contains(joined(deps), "provided-lib") || !strings.Contains(joined(prov), "provided-lib") {
		t.Errorf("provided placement wrong: deps=%v provided=%v\n%s", deps, prov, raw)
	}
	if !strings.Contains(joined(shared), "shared-lib") {
		t.Errorf("shared placement wrong: %v\n%s", shared, raw)
	}
	if !strings.Contains(joined(excludes), "error_prone_annotations") {
		t.Errorf("exclude placement wrong: %v\n%s", excludes, raw)
	}
	if !strings.Contains(raw, "private-lib") || !strings.Contains(raw, "# libraries") {
		t.Errorf("private placement not preserved\n%s", raw)
	}
	if _, ok := m["original_names"]; !ok {
		t.Errorf("original_names dropped\n%s", raw)
	}
	if repos, _ := m["repositories"].([]any); len(repos) != 1 {
		t.Errorf("repositories dropped\n%s", raw)
	}
	kt, _ := m["kotlin"].(map[string]any)
	if kt == nil || kt["compiler_version"] != "2.4.20" {
		t.Errorf("kotlin = %v\n%s", m["kotlin"], raw)
	}
	src, _ := os.ReadFile(filepath.Join(dest, "src/com/example/counter/Counter.kt"))
	if strings.Contains(string(src), "@Extension") || !strings.Contains(string(src), "@DesignerComponent") ||
		!strings.Contains(string(src), "Counts things") || !strings.Contains(string(src), `iconName = "icon.png"`) {
		t.Errorf("@Extension not converted:\n%s", src)
	}
	if _, err := os.Stat(filepath.Join(dest, "res/values/strings.xml")); err != nil {
		t.Errorf("res/ not copied: %v", err)
	}
}

func TestMigrateRushAnnotationExistsPreservesDescription(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "HasAnn")
	writeProjFile(t, proj, "rush.yml", "name: HasAnn\ndescription: From rush yml\nversion:\n  number: 1\n  name: '1.0'\n")
	writeProjFile(t, proj, "src/AndroidManifest.xml", "<manifest package=\"com.example.hasann\"></manifest>\n")
	writeProjFile(t, proj, "src/com/example/hasann/HasAnn.java", `package com.example.hasann;
import com.google.appinventor.components.annotations.DesignerComponent;
@DesignerComponent(version = 1, description = "From source")
public class HasAnn {}
`)
	dest, err := MigrateRush(filepath.Join(proj, "rush.yml"), true, 0, dir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	raw, _ := readAixfyYML(t, dest)
	if !strings.Contains(raw, "From rush yml") {
		t.Errorf("rush.yml description lost when annotation exists\n%s", raw)
	}
}

func TestMigrateFastAnchorsMergeAndInvalidLiveValues(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "AnchorExt")
	writeProjFile(t, proj, "fast.yml", `
defaults: &defaults
  min_sdk: 24
  gen_docs: true
<<: *defaults
author: &me Anchor Author
authors: [*me]
compile_sdk: 21
repositories: [not-a-url]
native:
  target_abis: [arm64-v8a, mips]
  platform: 19
unknown_anchor: *me
`)
	writeProjFile(t, proj, "src/com/example/AnchorExt.java", "package com.example;\npublic class AnchorExt {}\n")
	dest, err := MigrateFast(filepath.Join(proj, "fast.yml"), true, 0, dir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateFast: %v", err)
	}
	raw, m := readAixfyYML(t, dest)
	if m["min_sdk"] != 24 || m["gen_docs"] != true {
		t.Errorf("merge key values lost: min_sdk=%v gen_docs=%v\n%s", m["min_sdk"], m["gen_docs"], raw)
	}
	// Values Aixfy would reject at load are preserved, not live.
	for _, k := range []string{"compile_sdk", "repositories"} {
		if _, live := m[k]; live {
			t.Errorf("%s written live despite being unloadable\n%s", k, raw)
		}
		if !strings.Contains(raw, k) {
			t.Errorf("%s not preserved\n%s", k, raw)
		}
	}
	if native, _ := m["native"].(map[string]any); native != nil {
		if _, ok := native["target_abis"]; ok {
			t.Errorf("unknown ABI written live\n%s", raw)
		}
	}
	if !strings.Contains(raw, "mips") || !strings.Contains(raw, "Anchor Author") {
		t.Errorf("preserved values lost\n%s", raw)
	}
	// The defaults anchor map itself is an unknown key: preserved.
	if !strings.Contains(raw, "defaults") {
		t.Errorf("anchor map not preserved\n%s", raw)
	}
}
