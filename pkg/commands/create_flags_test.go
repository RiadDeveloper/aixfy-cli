package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// create --case-sensitive / --all (gap 24). The exact Fast behaviour
// is UNVERIFIED (wiki page failed to load; -all never mentioned in a
// topic post), so these tests pin aixfy's own documented decisions:
// --case-sensitive keeps typed case and keeps the validity checks;
// --all writes aixfy's own full key set, live with defaults.

func TestValidateCreateArgsCaseSensitive(t *testing.T) {
	if err := validateCreateArgs("MyExt", "com.Example", "java", true); err != nil {
		t.Fatalf("mixed-case package with --case-sensitive should pass: %v", err)
	}
	if err := validateCreateArgs("myExtension", "com.example", "java", true); err != nil {
		t.Fatalf("camelCase name with --case-sensitive should pass: %v", err)
	}
	if err := validateCreateArgs("MyExt", "com.Example", "java", false); err == nil {
		t.Fatalf("mixed-case package without --case-sensitive should fail")
	}
	if err := validateCreateArgs("MyExt", "com.CLASS.foo", "java", true); err == nil {
		t.Fatalf("keyword package segment should fail even with --case-sensitive")
	}
	if err := validateCreateArgs("class", "com.example", "java", true); err == nil {
		t.Fatalf("keyword class name should fail even with --case-sensitive")
	}
}

func createTestProject(t *testing.T, name, pkg, lang string, caseSensitive, all bool) string {
	t.Helper()
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	if code := cc.Run(name, pkg, "Test", lang, 4, caseSensitive, all); code != 0 {
		t.Fatalf("create %s returned %d", name, code)
	}
	return filepath.Join(dir, name)
}

func TestCreateCaseSensitiveKeepsTypedCase(t *testing.T) {
	dir := createTestProject(t, "myExtension", "com.example", "java", true, false)
	src, err := os.ReadFile(filepath.Join(dir, "src", "com", "example", "myExtension", "myExtension.java"))
	if err != nil {
		t.Fatalf("case-sensitive source not at the typed-case path: %v", err)
	}
	if !strings.Contains(string(src), "package com.example.myExtension;") {
		t.Fatalf("source has the wrong package line:\n%s", string(src))
	}
	if !strings.Contains(string(src), "public class myExtension ") && !strings.Contains(string(src), "public class myExtension\n") {
		t.Fatalf("source has the wrong class name:\n%s", string(src))
	}
}

func TestCreateDefaultNormalisesCase(t *testing.T) {
	dir := createTestProject(t, "myExtension", "com.example", "java", false, false)
	src, err := os.ReadFile(filepath.Join(dir, "src", "com", "example", "myextension", "MyExtension.java"))
	if err != nil {
		t.Fatalf("default source not at the normalised path: %v", err)
	}
	if !strings.Contains(string(src), "package com.example.myextension;") {
		t.Fatalf("source has the wrong package line:\n%s", string(src))
	}
}

func TestCreateAllWritesFullKeySet(t *testing.T) {
	dir := createTestProject(t, "AllTest", "com.example", "java", false, true)
	data, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	yml := string(data)
	for _, want := range []string{
		"target_platform: appinventor",
		"compile_sdk: 0",
		"collect_rules: false",
		"desugar: false",
		"desugar_sources: false",
		"desugar_deps: false",
		"desugar_dex: false",
		"optimize_aars: false",
		"resolver: gradle",
		"license: ''",
		"java_home: ''",
		"dependencies: []",
		"shared_deps: []",
		"repositories: []",
		"relocate: []",
		"repackage_aars: []",
		"original_names: []",
		"compile_time: []",
		"provided_dependencies: []",
		"excludes: []",
		"assets: []",
		"xmls: []",
		"app_assets: []",
		"default_args: {}",
		"obfuscate_strings: false",
		"desugar_jdk_libs: false",
		"xtend: false",
		"components: []",
		"override: []",
	} {
		if !strings.Contains(yml, want) {
			t.Fatalf("--all aixfy.yml is missing %q\n%s", want, yml)
		}
	}
	if strings.Contains(yml, "# dependencies:") || strings.Contains(yml, "# shared_deps:") {
		t.Fatalf("--all left commented dependency keys behind")
	}
	// The --all file must parse, and the live values must be the
	// defaults the build uses when the key is absent.
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatalf("--all aixfy.yml does not parse: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("--all aixfy.yml fails validation: %v", err)
	}
	if cfg.Resolver != "gradle" || cfg.CompileSDK != 0 || len(cfg.Dependencies) != 0 || len(cfg.Components) != 0 {
		t.Fatalf("--all values did not round-trip: resolver=%q compile_sdk=%d deps=%v components=%v", cfg.Resolver, cfg.CompileSDK, cfg.Dependencies, cfg.Components)
	}
}

func TestCreateAllKotlinKeepsKotlinDefaults(t *testing.T) {
	dir := createTestProject(t, "AllKt", "com.example", "kotlin", false, true)
	data, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	yml := string(data)
	if !strings.Contains(yml, "desugar_dex: true") {
		t.Fatalf("--all Kotlin aixfy.yml should keep desugar_dex: true live:\n%s", yml)
	}
	if !strings.Contains(yml, "kotlin_version: '2.4.21'") {
		t.Fatalf("--all Kotlin aixfy.yml should keep the kotlin_version pin:\n%s", yml)
	}
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatalf("--all Kotlin aixfy.yml does not parse: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("--all Kotlin aixfy.yml fails validation: %v", err)
	}
}

func TestCreateDefaultStaysStarterSet(t *testing.T) {
	dir := createTestProject(t, "PlainTest", "com.example", "java", false, false)
	data, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	yml := string(data)
	if strings.Contains(yml, "obfuscate_strings: false") || strings.Contains(yml, "components: []") {
		t.Fatalf("default create should not write the --all keys")
	}
	if !strings.Contains(yml, "# dependencies:") {
		t.Fatalf("default create should keep the commented dependency examples")
	}
}
