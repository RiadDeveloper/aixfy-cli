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
		"shadow_blocks: false",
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

func TestValidateCreateArgsXtend(t *testing.T) {
	for _, lang := range []string{"xtend", "Xtend", "XTEND"} {
		if err := validateCreateArgs("MyExt", "com.example", lang, false); err != nil {
			t.Fatalf("validateCreateArgs with %q should pass: %v", lang, err)
		}
	}
	if err := validateCreateArgs("MyExt", "com.example", "groovy", false); err == nil {
		t.Fatalf("an unsupported language should still fail")
	}
}

func TestCreateXtendScaffoldsXtendProject(t *testing.T) {
	dir := createTestProject(t, "XtendExt", "com.example", "xtend", false, false)
	xtendSrc, err := os.ReadFile(filepath.Join(dir, "src", "com", "example", "xtendext", "XtendExt.xtend"))
	if err != nil {
		t.Fatalf("Xtend source not at the expected path: %v", err)
	}
	src := string(xtendSrc)
	for _, want := range []string{
		"package com.example.xtendext",
		"class XtendExt extends AndroidNonvisibleComponent",
		"def int SumAll(YailList listOfInts)",
		"@DesignerComponent(",
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("Xtend starter is missing %q:\n%s", want, src)
		}
	}
	// Exactly one source file, in Xtend: no Java/Kotlin starter.
	if _, err := os.Stat(filepath.Join(dir, "src", "com", "example", "xtendext", "XtendExt.java")); err == nil {
		t.Fatalf("Xtend project should not scaffold a .java starter")
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "com", "example", "xtendext", "XtendExt.kt")); err == nil {
		t.Fatalf("Xtend project should not scaffold a .kt starter")
	}
	data, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "xtend: true") {
		t.Fatalf("Xtend aixfy.yml must enable xtend:\n%s", string(data))
	}
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatalf("Xtend aixfy.yml does not parse: %v", err)
	}
	if !cfg.Xtend {
		t.Fatalf("Xtend aixfy.yml parsed with Xtend off")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Xtend aixfy.yml fails validation: %v", err)
	}
}

func TestCreateXtendAllHasSingleXtendKey(t *testing.T) {
	dir := createTestProject(t, "XtendAll", "com.example", "xtend", false, true)
	data, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	yml := string(data)
	if strings.Count(yml, "xtend:") != 1 {
		t.Fatalf("--all Xtend aixfy.yml must carry exactly one xtend key, got %d:\n%s", strings.Count(yml, "xtend:"), yml)
	}
	if !strings.Contains(yml, "xtend: true") {
		t.Fatalf("--all Xtend aixfy.yml must keep xtend: true:\n%s", yml)
	}
	if _, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml")); err != nil {
		t.Fatalf("--all Xtend aixfy.yml does not parse: %v", err)
	}
}

func TestDefaultPackageFor(t *testing.T) {
	cases := map[string]string{
		"TestExt":      "com.example.testext",
		"myExtension":  "com.example.myextension",
		"my-extension": "com.example.myextension",
		"MyExt2":       "com.example.myext2",
	}
	for name, want := range cases {
		got, ok := defaultPackageFor(name)
		if !ok || got != want {
			t.Fatalf("defaultPackageFor(%q) = %q, %v; want %q, true", name, got, ok, want)
		}
	}
	for _, name := range []string{"class", "123abc", ""} {
		if got, ok := defaultPackageFor(name); ok {
			t.Fatalf("defaultPackageFor(%q) = %q, true; want no default", name, got)
		}
	}
}

// E-L3 (review 2026-12-02-late): Windows reserved device names must
// be rejected up front — a project or package segment named CON,
// PRN, AUX, NUL, COM1–COM9 or LPT1–LPT9 scaffolds fine on
// Linux/macOS and fails only at the final rename on Windows, with a
// bare OS error after all files were written. The match is
// case-insensitive and exact: COM1 is reserved, COM10 and myCOM1
// are not.
func TestValidateCreateArgsWindowsReservedNames(t *testing.T) {
	rejectedNames := []string{"con", "CON", "Con", "prn", "AUX", "nul", "com1", "COM9", "lpt1", "LPT9"}
	for _, name := range rejectedNames {
		if err := validateCreateArgs(name, "com.example", "java", false); err == nil {
			t.Errorf("validateCreateArgs(%q) must fail — it is a Windows reserved device name", name)
		} else if !strings.Contains(err.Error(), "reserved device name") {
			t.Errorf("validateCreateArgs(%q) error must name the reserved device: %v", name, err)
		}
	}
	rejectedPkgs := []string{"com.example.con", "com.COM1.foo", "com.example.NUL", "con.example", "com.lpt9"}
	for _, pkg := range rejectedPkgs {
		if err := validateCreateArgs("MyExt", pkg, "java", false); err == nil {
			t.Errorf("validateCreateArgs(%q) must fail — a package segment is a Windows reserved device name", pkg)
		} else if !strings.Contains(err.Error(), "reserved device name") {
			t.Errorf("validateCreateArgs(%q) error must name the reserved device: %v", pkg, err)
		}
	}
	// Exact match only: COM10, a name containing a reserved word,
	// and COM0 (COM1–COM9 are reserved, COM0 is not) all pass.
	accepted := [][2]string{
		{"MyExt", "com.example.com10"},
		{"myCOM1", "com.example"},
		{"Concord", "com.example"},
		{"MyExt", "com.example.com0"},
		{"com10", "com.example"},
	}
	for _, tc := range accepted {
		if err := validateCreateArgs(tc[0], tc[1], "java", false); err != nil {
			t.Errorf("validateCreateArgs(%q, %q) must pass — not a reserved device name: %v", tc[0], tc[1], err)
		}
	}
}

// The appended package segment is derived from the extension name,
// so it can be reserved even when the typed name and package are
// not: "c-o-n" appends "con". Run must refuse before writing
// anything.
func TestCreateDerivedSegmentReservedName(t *testing.T) {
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
	if code := cc.Run("c-o-n", "com.example", "Test", "java", 4, false, false); code == 0 {
		t.Fatalf("create c-o-n must fail — its appended package segment is the reserved name con")
	}
	if _, err := os.Stat(filepath.Join(dir, "c-o-n")); !os.IsNotExist(err) {
		t.Fatalf("refused create must not leave a project directory behind")
	}
}
