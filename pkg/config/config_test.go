package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P1-8: strict config — unknown keys, bad min_sdk, bad resolver fail.
func TestLoadConfigStrict(t *testing.T) {
	cases := []struct {
		name string
		yml  string
	}{
		{"unknown key", "min_skd: 99\n"},
		{"min_sdk out of range", "min_sdk: 99\n"},
		{"bad resolver", "resolver: bogus\n"},
		{"kotlin garbage", "kotlin: \"banana\"\n"},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%s: LoadConfig should have failed", tc.name)
		}
	}
}

// name/package/language are accepted for compatibility (other builders
// and hand-written configs carry them) but never read by the build.
// Strict decoding used to reject them, which broke ErrTest's fixture
// config — and the rejection was silent in `build` (no error printed).
func TestLoadConfigNamePackageLanguageAccepted(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	yml := "name: ErrTest\npackage: com.example.errtest\nauthor: Test\nversion: '1.0'\nlanguage: java\nmin_sdk: 7\n"
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.Name != "ErrTest" || cfg.Package != "com.example.errtest" || cfg.Language != "java" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// default_args: a valid map parses (values keep their YAML types);
// bad keys, empty method maps and empty values fail at load time.
// Whether the named component/method/parameter exists is checked at
// build time against components.json, not here.
func TestLoadConfigDefaultArgs(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	yml := "default_args:\n  PropTest.TriggerEvent:\n    message: 'Hello'\n  PropTest.SetCount:\n    count: 42\n  PropTest.SetFlag:\n    enabled: true\n"
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.DefaultArgs["PropTest.TriggerEvent"]["message"] != "Hello" {
		t.Fatalf("default_args = %+v", cfg.DefaultArgs)
	}
	if cfg.DefaultArgs["PropTest.SetCount"]["count"] != 42 {
		t.Fatalf("default_args count = %v (%T)", cfg.DefaultArgs["PropTest.SetCount"]["count"], cfg.DefaultArgs["PropTest.SetCount"]["count"])
	}
	if cfg.DefaultArgs["PropTest.SetFlag"]["enabled"] != true {
		t.Fatalf("default_args enabled = %v", cfg.DefaultArgs["PropTest.SetFlag"]["enabled"])
	}
}

func TestLoadConfigDefaultArgsInvalid(t *testing.T) {
	cases := []struct {
		name string
		yml  string
	}{
		{"no dot in key", "default_args:\n  TriggerEvent:\n    message: 'x'\n"},
		{"empty method", "default_args:\n  PropTest.:\n    message: 'x'\n"},
		{"empty component", "default_args:\n  .TriggerEvent:\n    message: 'x'\n"},
		{"two dots in key", "default_args:\n  PropTest.TriggerEvent.Extra:\n    message: 'x'\n"},
		{"no parameters", "default_args:\n  PropTest.TriggerEvent: {}\n"},
		{"empty value", "default_args:\n  PropTest.TriggerEvent:\n    message:\n"},
		{"not a map", "default_args: '-r -b'\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "aixfy.yml")
			if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(p); err == nil {
				t.Errorf("LoadConfig should have failed for %q", tc.yml)
			}
		})
	}
}
func TestLoadConfigKnownIgnoredKeys(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	yml := "authors:\n  - 'John: Doe'\nshadow_blocks: false\nhomepage: 'https://example.com'\nmin_sdk: 21\nresolver: maven\n"
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.MinSDK != 21 || cfg.Resolver != "maven" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if len(cfg.Authors) != 1 || cfg.Authors[0] != "John: Doe" {
		t.Fatalf("authors = %v", cfg.Authors)
	}
	if !strings.Contains(cfg.Homepage, "example.com") {
		t.Fatalf("homepage = %q", cfg.Homepage)
	}
}

// override: — a Maven coordinate or a local .jar/.aar file; anything
// else fails at load time, before the build starts.
func TestLoadConfigOverride(t *testing.T) {
	valid := []string{
		"override:\n  - 'com.google.code.gson:gson:2.11.0'\n",
		"override:\n  - 'my-fixed-lib.jar'\n  - 'other.aar'\n",
	}
	for _, yml := range valid {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Errorf("LoadConfig(%q) failed: %v", yml, err)
		} else if len(cfg.Override) == 0 {
			t.Errorf("LoadConfig(%q) lost the override entries", yml)
		}
	}

	invalid := []struct {
		name string
		yml  string
	}{
		{"empty entry", "override:\n  - ''\n"},
		{"bare group", "override:\n  - 'com.google.code.gson'\n"},
		{"empty part", "override:\n  - 'com.google.code.gson::2.11.0'\n"},
		{"absolute file", "override:\n  - '/tmp/evil.jar'\n"},
		{"traversal", "override:\n  - '../evil.jar'\n"},
		// B3-L9: Windows absolute paths must be rejected on every
		// OS, not just on Windows — filepath.IsAbs answers for
		// the runtime OS, so on Linux these used to pass Validate
		// and fail later as "missing from deps/".
		{"windows drive-letter backslash", "override:\n  - 'C:\\deps\\evil.jar'\n"},
		{"windows drive-letter slash", "override:\n  - 'C:/deps/evil.jar'\n"},
		{"windows UNC", "override:\n  - '\\\\server\\share\\evil.jar'\n"},
	}
	for _, tc := range invalid {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%s: LoadConfig should have failed", tc.name)
		}
	}
}

// M-1: LoadConfig records whether `resolver:` was actually set
// — an unset key loads as the platform default, which must not
// be mistaken for an explicit choice.
func TestLoadConfigResolverSet(t *testing.T) {
	for _, tc := range []struct {
		name string
		yml  string
		want bool
	}{
		{"unset", "dependencies:\n  - 'com.example:demo:1.0'\n", false},
		{"explicit gradle", "resolver: gradle\n", true},
		{"explicit maven", "resolver: maven\n", true},
		{"commented out", "name: Test\n# resolver: gradle\n", false},
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Fatalf("%s: LoadConfig failed: %v", tc.name, err)
		}
		if cfg.ResolverSet != tc.want {
			t.Errorf("%s: ResolverSet = %v, want %v (Resolver = %q)", tc.name, cfg.ResolverSet, tc.want, cfg.Resolver)
		}
	}
}

// The default resolver is Gradle on every platform (Android runs
// it embedded in the launcher JVM; bundled-only projects never
// spawn it). No GOOS branch may reintroduce a Maven default.
func TestDefaultResolverIsGradle(t *testing.T) {
	if got := NewDefaultConfig().Resolver; got != "gradle" {
		t.Fatalf("NewDefaultConfig().Resolver = %q, want gradle", got)
	}
}

// java_version: — 11, 17, 21 only; unset means the 1.8 default.
// Non-integer YAML scalars (17.5, "17") are rejected at decode time,
// like compile_sdk.
func TestLoadConfigJavaVersion(t *testing.T) {
	valid := []struct {
		yml     string
		release int
		target  string
	}{
		{"java_version: 11\n", 11, "11"},
		{"java_version: 17\n", 17, "17"},
		{"java_version: 21\n", 21, "21"},
		{"min_sdk: 7\n", 8, "1.8"},
	}
	for _, tc := range valid {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Errorf("LoadConfig(%q) failed: %v", tc.yml, err)
			continue
		}
		if cfg.JavaRelease() != tc.release {
			t.Errorf("LoadConfig(%q): JavaRelease() = %d, want %d", tc.yml, cfg.JavaRelease(), tc.release)
		}
		if cfg.JvmTarget() != tc.target {
			t.Errorf("LoadConfig(%q): JvmTarget() = %q, want %q", tc.yml, cfg.JvmTarget(), tc.target)
		}
	}

	invalid := []struct {
		name string
		yml  string
	}{
		{"8 is the default, not a value", "java_version: 8\n"},
		{"25 never", "java_version: 25\n"},
		{"float", "java_version: 17.5\n"},
		{"quoted", "java_version: \"17\"\n"},
	}
	for _, tc := range invalid {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%s: LoadConfig should have failed", tc.name)
		}
	}
}

// desugar_jdk_libs: off by default; true only when asked.
func TestLoadConfigDesugarJdkLibs(t *testing.T) {
	for _, tc := range []struct {
		yml  string
		want bool
	}{
		{"min_sdk: 7\n", false},
		{"desugar_jdk_libs: true\n", true},
		{"desugar_jdk_libs: false\n", false},
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Errorf("LoadConfig(%q) failed: %v", tc.yml, err)
			continue
		}
		if cfg.DesugarJdkLibs != tc.want {
			t.Errorf("LoadConfig(%q): DesugarJdkLibs = %v, want %v", tc.yml, cfg.DesugarJdkLibs, tc.want)
		}
	}
}

// obfuscate_strings: off by default; true only when asked.
func TestLoadConfigObfuscateStrings(t *testing.T) {
	for _, tc := range []struct {
		yml  string
		want bool
	}{
		{"min_sdk: 7\n", false},
		{"obfuscate_strings: true\n", true},
		{"obfuscate_strings: false\n", false},
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Errorf("LoadConfig(%q) failed: %v", tc.yml, err)
			continue
		}
		if cfg.ObfuscateStrings != tc.want {
			t.Errorf("LoadConfig(%q): ObfuscateStrings = %v, want %v", tc.yml, cfg.ObfuscateStrings, tc.want)
		}
	}
}

// xtend: off by default; true only when asked.
func TestLoadConfigXtend(t *testing.T) {
	for _, tc := range []struct {
		yml  string
		want bool
	}{
		{"min_sdk: 7\n", false},
		{"xtend: true\n", true},
		{"xtend: false\n", false},
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Errorf("LoadConfig(%q) failed: %v", tc.yml, err)
			continue
		}
		if cfg.Xtend != tc.want {
			t.Errorf("LoadConfig(%q): Xtend = %v, want %v", tc.yml, cfg.Xtend, tc.want)
		}
	}
}
