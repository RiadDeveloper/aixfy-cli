package config

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"aixfy/pkg/utils"

	"gopkg.in/yaml.v3"
)

// KotlinConfig contains Kotlin-specific compiler configuration.
type KotlinConfig struct {
	Enabled         bool   `yaml:"-"`
	CompilerVersion string `yaml:"compiler_version"`
}

// UnmarshalYAML implements custom unmarshaling for KotlinConfig to support both map and boolean formats.
func (kc *KotlinConfig) UnmarshalYAML(value *yaml.Node) error {
	if value.Tag == "!!null" {
		kc.Enabled = false
		return nil
	}
	var enabled bool
	if err := value.Decode(&enabled); err == nil {
		kc.Enabled = enabled
		return nil
	}

	// Map form: `kotlin: {enabled: false, compiler_version: ...}`.
	// The old code decoded into a struct whose Enabled field
	// carried `yaml:"-"`, so an `enabled:` sub-key was swallowed
	// and every map enabled Kotlin — `enabled: false` silently
	// meant on (B4-M1). Read it explicitly: an absent key keeps
	// the old "a map means on" behaviour, a present key is
	// honoured. Unknown sub-keys are rejected, so the strict
	// known-fields promise holds inside the map too.
	if value.Kind != yaml.MappingNode {
		// Garbage like `kotlin: "banana"` used to be swallowed (nil)
		// and silently treated as Kotlin-off. Surface the decode
		// error instead.
		var tk struct {
			CompilerVersion string `yaml:"compiler_version"`
		}
		if err := value.Decode(&tk); err != nil {
			return err
		}
		return fmt.Errorf("kotlin: %q is neither a boolean nor a map with enabled/compiler_version", value.Value)
	}
	for i := 0; i+1 < len(value.Content); i += 2 {
		switch value.Content[i].Value {
		case "enabled", "compiler_version":
		default:
			return fmt.Errorf("kotlin: unknown key %q (want enabled or compiler_version)", value.Content[i].Value)
		}
	}
	var km struct {
		Enabled         *bool  `yaml:"enabled"`
		CompilerVersion string `yaml:"compiler_version"`
	}
	if err := value.Decode(&km); err != nil {
		return err
	}
	if km.Enabled == nil {
		kc.Enabled = true
	} else {
		kc.Enabled = *km.Enabled
	}
	kc.CompilerVersion = km.CompilerVersion
	return nil
}

// apiLevel is an integer API level that rejects non-integer YAML
// scalars at decode time. yaml.v3 silently truncates a float scalar
// (34.5) into an int and coerces a quoted "34", so a plain int field
// would accept `compile_sdk: 34.5` as 34 without a word — a silent
// misconfiguration. Only a plain integer scalar decodes.
type apiLevel int

func (a *apiLevel) UnmarshalYAML(value *yaml.Node) error {
	if value.Tag != "!!int" {
		return fmt.Errorf("compile_sdk must be an integer API level, got %q", value.Value)
	}
	var n int
	if err := value.Decode(&n); err != nil {
		return err
	}
	*a = apiLevel(n)
	return nil
}

// javaVersion is an integer Java release that rejects non-integer
// YAML scalars at decode time, like apiLevel above: yaml.v3
// silently truncates a float scalar (17.5) into an int and coerces
// a quoted "17", so a plain int field would accept
// `java_version: 17.5` as 17 without a word. Only a plain integer
// scalar decodes.
type javaVersion int

func (j *javaVersion) UnmarshalYAML(value *yaml.Node) error {
	if value.Tag != "!!int" {
		return fmt.Errorf("java_version must be an integer Java release, got %q", value.Value)
	}
	var n int
	if err := value.Decode(&n); err != nil {
		return err
	}
	*j = javaVersion(n)
	return nil
}

// JavaRelease returns the --release level the build compiles with:
// 8 when java_version is unset (the default, forever), else 11, 17
// or 21.
func (c *Config) JavaRelease() int {
	if c.JavaVersion == 0 {
		return 8
	}
	return int(c.JavaVersion)
}

// JvmTarget returns the Kotlin --jvm-target string for the same
// level: "1.8" for the default, else "11", "17" or "21".
func (c *Config) JvmTarget() string {
	if c.JavaVersion == 0 {
		return "1.8"
	}
	return strconv.Itoa(int(c.JavaVersion))
}

// NativeConfig holds the `native:` key: prebuilt JNI libraries to
// pack into the .aix, plus which ABIs to ship. See
// pkg/commands/native.go for the MIT mapping — each listed .so is
// staged at files/<abi>/<name>.so (STORED, never compressed) and
// must also be declared by a component's @UsesNativeLibraries
// annotation, which is what makes MIT's build server copy it into
// the APK. An absent `native:` key changes nothing.
//
// Phase 2 (NDK compile): the same key also drives compiling C/C++
// from cpp/CMakeLists.txt with CMake (see
// pkg/commands/native_cpp.go). Compiling is on when `compile:` is
// true, or — when `compile:` is absent — when cpp/CMakeLists.txt
// exists; `compile: false` turns it off even then. The compiled
// .so files feed the same staging path as the prebuilt ones: one
// code path, not two.
type NativeConfig struct {
	// JniLibs lists project-relative .so paths, one per ABI, with
	// the ABI as the immediate parent directory — e.g.
	// "jni/arm64-v8a/libfoo.so". The directory names the ABI; a
	// bare .so with no ABI directory fails the build, because the
	// same file must never be copied into every ABI directory (a
	// wrong-architecture .so crashes at loadLibrary time).
	JniLibs []string `yaml:"jni_libs"`
	// TargetABIs lists the ABIs to ship. Empty means the default
	// pair (arm64-v8a + armeabi-v7a — see NativeTargetABIs). A .so
	// listed for an ABI outside this list is skipped with a loud
	// warning, and an annotation entry for such an ABI is dropped
	// from the "native" build-info key the same way.
	TargetABIs []string `yaml:"target_abis"`
	// Strip disables the size-control stripping of the staged .so
	// files when explicitly false. Nil (absent) means stripping is
	// on: every staged .so is run through llvm-strip --strip-all
	// when a strip tool can be found, and the build prints the
	// before/after sizes. Stripping never touches the project's
	// own .so files — only the staged copies in the build dir.
	Strip *bool `yaml:"strip"`
	// Compile enables compiling C/C++ sources under cpp/ with
	// CMake (cpp/CMakeLists.txt is the build driver). Nil
	// (absent) means "auto": compiling is on exactly when
	// cpp/CMakeLists.txt exists. True forces it on (a missing
	// CMakeLists.txt or zero C/C++ sources then fails the build
	// loudly); false forces it off even when a CMakeLists.txt
	// exists. Compiling needs a real NDK + CMake on the machine —
	// aixfy never bundles an NDK (see native_cpp.go).
	Compile *bool `yaml:"compile"`
	// NdkPath is an explicit NDK directory for this project,
	// checked before every other discovery step (see
	// findNDKWithPath). A path that is not a real NDK (no
	// source.properties) fails the build loudly with install
	// instructions instead of silently falling through to another
	// NDK — an explicit path that does not work is a mistake, not
	// a preference.
	NdkPath string `yaml:"ndk_path"`
	// Platform is the Android API level the native code targets
	// (-DANDROID_PLATFORM=android-<n>). 0 (absent) means the
	// minSdk floor: max(21, min_sdk). Set it higher only when the
	// native code needs newer NDK APIs; it can never be below 21
	// (NDK r28c-era toolchains drop older platforms for new ABIs,
	// and aixfy's minSdk floor is 21 anyway).
	Platform int `yaml:"platform"`
}

type Config struct {
	// Name, Package and Language are accepted for compatibility (other
	// builders and hand-written configs carry them) but the build never
	// reads them: the extension name/package come from the source files
	// and the language from the source file extensions. They exist here
	// only so strict decoding does not reject a config that carries them.
	Name     string   `yaml:"name"`
	Package  string   `yaml:"package"`
	Language string   `yaml:"language"`
	Version  string   `yaml:"version"`
	Author   string   `yaml:"author"` // Singular fallback for fast-cli
	Authors  []string `yaml:"authors"`
	MinSDK   int      `yaml:"min_sdk"`
	// ObfuscateStrings runs an ASM pass over the extension's OWN
	// classes after compiling (post-compile, pre-D8) that replaces
	// LDC string constants with a decryptor call (char-level XOR,
	// key per class from the class name) and injects a tiny
	// decryptor helper into the merged jar. Dependencies are never
	// touched — the pass runs on the sources jar, which holds only
	// the extension's classes. Annotation values are untouched
	// (they live in annotations, not method code, and the processor
	// already extracted them). Honest limits: reflection on a
	// string class name (Class.forName("com.foo.Bar")) breaks,
	// because the literal is no longer in the constant pool; and a
	// `static final String` constant keeps its value in the field's
	// ConstantValue attribute (its use sites are still hidden, but
	// the field declaration itself is not).
	ObfuscateStrings bool `yaml:"obfuscate_strings"`
	// java.time, List.of, streams and friends work on minSdk 21/24
	// devices, where the platform does not have them. Off by default
	// (false) — it pulls the desugared implementations into the DEX,
	// which costs .aix size. Wired as desugar_jdk_libs 2.1.5: the
	// old bundled R8 3.3.75 could not parse the 2.x config (format
	// version 200); R8/D8 9.5.33 parses it fine (Batch B item 3:
	// live D8 + R8 builds of a desugar project), so 2.1.5 is the
	// pin now. 1.1.5 was the last 1.x and worked until then.
	//
	// HONEST LIMIT (Batch B2, verified live 2026-11-22): the flag
	// does NOT make those APIs work below their platform level.
	// D8 with --desugared-lib rewrites the references to j$.* but
	// bundles no j$ implementations, and the j$ classes cannot be
	// bundled into AndroidRuntime.jar — D8 refuses to merge a dex
	// containing j$.* classes with ordinary program classes, and
	// MIT's build server dexes the jar with no --desugared-lib and
	// no L8 step at all (zero hits for "desugar"/"j$" in
	// appinventor-sources buildserver/). So a desugar-built
	// extension still needs API 26+ for java.time (API 24+ for
	// streams, Optional, java.util.function) at runtime; below
	// that it throws NoClassDefFoundError. The flag is kept so old
	// aixfy.yml files still load, and the build warns when it is
	// on below API 26 — see the warning in pkg/commands/build.go
	// and the execD8 comment there. Raise min_sdk, or avoid the
	// APIs, or use a repackaged backport (e.g. ThreeTenABP's
	// org.threeten.bp) for old devices.
	DesugarJdkLibs bool `yaml:"desugar_jdk_libs"`
	// with: 11, 17 or 21. Unset (0) means the default 1.8, forever
	// — never change the default. It wires `javac --release <v>`
	// and Kotlin `--jvm-target <v>`; java_version 21 needs a JDK
	// 21+ to compile and an R8 8.x or newer to dex (the bundled
	// R8 is 9.5.33 since the second-pass round, so 21 dexes; with an older R8
	// the build fails loudly — see checkJavaVersionR8).
	JavaVersion javaVersion `yaml:"java_version"`
	// CompileSDK selects the Android API level (android.jar) the
	// extension compiles against. 0 (absent) means the bundled
	// android.jar, exactly as before. Any other value must be a real
	// API level (1-37) at least min_sdk; a level with a bundled jar
	// (platform/android-<level>/) uses that jar, otherwise the jar
	// is downloaded through the resolver (see
	// LibService.AndroidJarPathFor) and the build fails loudly when
	// the level cannot be obtained.
	CompileSDK     apiLevel `yaml:"compile_sdk"`
	Desugar        bool     `yaml:"desugar"`
	DesugarSources bool     `yaml:"desugar_sources"`
	DesugarDeps    bool     `yaml:"desugar_deps"`
	DesugarDex     bool     `yaml:"desugar_dex"` // fast-cli alias
	R8             bool     `yaml:"R8"`
	Proguard       *bool    `yaml:"proguard"`
	CollectRules   bool     `yaml:"collect_rules"`
	Resolver       string   `yaml:"resolver"`
	// ResolverSet reports whether aixfy.yml actually sets
	// `resolver:` (M-1): LoadConfig fills Resolver with the
	// platform default (gradle on desktop, maven on Android)
	// when the key is absent, so the value alone cannot tell an
	// explicit `resolver: gradle` from an unset key. That
	// distinction matters to ideSyncDrift — an unset key must
	// match whatever resolver the last sync used (often a CLI
	// --maven flag), or `aixfy ide` warns "resolver changed" on
	// every run for a project whose yml never changed. Never
	// decoded from YAML; set by LoadConfig only.
	ResolverSet  bool     `yaml:"-"`
	Repositories []string `yaml:"repositories"`
	Dependencies []string `yaml:"dependencies"`
	// SharedDeps lists dependencies to bundle whole, unoptimized, with
	// the extension — the same coordinate form as `dependencies:`
	// (e.g. 'com.google.code.gson:gson:2.10.1'). A shared dependency
	// is resolved through the existing resolver, then shipped as-is:
	// an AAR lands whole under <package>/aars/ and a plain JAR whole
	// under <package>/files/, both named in the "libraries" field of
	// component_build_infos.json (see pkg/commands/shared_deps.go
	// for the MIT mapping). Its classes are never merged into
	// AndroidRuntime.jar and never touched by R8/ProGuard shrinking,
	// so the same library stays loadable as-is and cannot cause
	// duplicate-class problems when several extensions in one app
	// use it. Listing a dependency here that is also in
	// `dependencies:` is fine — it is the same dep, just shipped
	// whole. An entry that cannot be resolved, or that duplicates
	// another shared entry / an already-shipped AAR (same
	// group:artifact), fails the build loudly.
	SharedDeps  []string `yaml:"shared_deps"`
	CompileTime []string `yaml:"compile_time"`
	Excludes    []string `yaml:"excludes"`
	Assets      []string `yaml:"assets"`
	// AppAssets lists application-level assets: project-relative
	// file paths (e.g. "app_assets/logo.png") that land in the
	// app's APK assets under the extension's package (see
	// pkg/commands/app_assets.go for the MIT mapping — MIT has no
	// mechanism for an extension to add a top-level app asset, so
	// these ship at assets/<basename> in the .aix and are declared
	// in the "assets" arrays, exactly like `assets:` entries).
	AppAssets []string `yaml:"app_assets"`
	Xmls      []string `yaml:"xmls"`
	// Native holds the `native:` key (nil when absent — the feature
	// is off and nothing about native libraries changes). See
	// NativeConfig above and pkg/commands/native.go.
	Native  *NativeConfig `yaml:"native"`
	GenDocs bool          `yaml:"gen_docs"`
	// Components lists the component names (the "name" in
	// components.json, e.g. AdMobSdk) in the order they appear in
	// the generated documentation, the block images and the .aix's
	// components.json. Components not listed keep their original
	// order after the listed ones; unknown names are warned about
	// and ignored. Empty means the processor's order (alphabetical).
	Components []string `yaml:"components"`
	// DefaultArgs declares default argument values for methods, keyed
	// by "Component.Method" with one entry per parameter:
	//
	//	default_args:
	//	  PropTest.TriggerEvent:
	//	    message: "Hello"
	//
	// NOTE on the name: Fast's wiki documents a `default_args` key
	// too, but there it means CLI flags passed to every build/sync
	// (e.g. `default_args: -r -b`). Aixfy's key is a different,
	// native thing: defaults for method parameters. At build time
	// each entry is validated against the real method signature
	// (unknown component/method/parameter or a value of the wrong
	// type fails the build) and written into components.json as the
	// parameter's `defaultValue` (+ `defaultValueType`) — the exact
	// fields MIT's own processor emits for a parameter annotated
	// with @DefaultValue. That is the only mechanism MIT's format
	// can carry: there is no "call with fewer arguments" in
	// App Inventor, and the live Designer does not pre-fill an
	// extension method's sockets from components.json (MIT
	// hardcodes socket defaults for its built-in components only).
	// So the defaults surface where components.json is read: the
	// generated block images show the default in the socket, and
	// documentation.md lists it next to the parameter. The Java
	// method itself is unchanged — the default is metadata, not a
	// runtime fallback.
	DefaultArgs map[string]map[string]interface{} `yaml:"default_args"`
	// ShadowBlocks draws a value into every method-parameter and
	// setter socket in the generated block images: the parameter's
	// existing default value when it has one (@DesignerProperty
	// defaultValue / default_args), else a type-based placeholder
	// (text "text", number 0, boolean true, color swatch, empty
	// list/dictionary makers). Off by default. PNG-only: MIT's
	// components.json has no Designer shadow support (checked
	// against appinventor-sources — the Designer never pre-fills
	// an extension method's sockets), so the flag changes the
	// images, not the Designer.
	ShadowBlocks     bool `yaml:"shadow_blocks"`
	AutoVersion      bool `yaml:"auto_version"`
	VersionedAix     bool `yaml:"versioned_aix"`
	Deannonate       bool `yaml:"deannonate"`
	FilterMitClasses bool `yaml:"filter_mit_classes"`
	// OptimizeAars strips the classes (and other build-only files) out of
	// shipped AARs: their classes join AndroidRuntime.jar instead, so the
	// .aix carries each class once instead of twice. App Inventor already
	// supports such "optimized AARs" — its own bundled libraries ship
	// without classes.jar (GenerateClasses skips a null classes.jar).
	// Only the resources (res/, manifest, R.txt, assets/, jni/) still
	// ship inside the AAR. False means every resource AAR ships whole.
	OptimizeAars         bool     `yaml:"optimize_aars"`
	Homepage             string   `yaml:"homepage"`
	License              string   `yaml:"license"`
	ProvidedDependencies []string `yaml:"provided_dependencies"`
	// Override replaces a directly declared library with another version (or
	// a local file) — e.g. to use a newer gson than the one the
	// App Inventor runtime ships:
	//
	//	override:
	//	  - 'com.google.code.gson:gson:2.11.0'
	//	  - 'my-fixed-lib.jar'
	//
	// Each entry is a Maven coordinate (group:artifact:version) or
	// a local .jar/.aar file in deps/. An override replaces the
	// declared artifact with the same group:artifact (coordinate)
	// or the same basename (file) in BOTH the compile classpath
	// AND the shipped runtime-jar merge — so a library that is
	// also a compile dependency is merged at the override version,
	// not the declared one. The named declared library must exist
	// (declare it under dependencies:, shared_deps:,
	// provided_dependencies: or compile_time:, or override a jar
	// bundled in runtime/) and the replacement must
	// resolve (run `aixfy sync` for a remote coordinate, or put
	// the file in deps/) — otherwise the build fails loudly.
	// With the Gradle resolver, an override to an OLDER version
	// than the declared one cannot win (Gradle keeps the newest
	// version of a library); that also fails loudly — pick a newer
	// version, or switch the project to the Maven resolver.
	Override []string `yaml:"override"`
	// Relocate lists the library packages to rename ("shade") under this
	// extension's own package at build time, e.g. ['com.google.gson'].
	// Every class of a listed package is moved to
	// <extension-package>.repacked.<original-package>, so two extensions
	// shipping the same library can never clash at runtime. The
	// extension's own classes are never relocated. Empty means no
	// relocation. Keep rules in src/proguard-rules.pro are written
	// with the ORIGINAL class names and rewritten through the
	// relocation map before the shrinker runs, so a keep naming a
	// relocated class still matches.
	Relocate []string `yaml:"relocate"`
	// RepackageAars lists whole AARs to repackage under this extension's
	// own package, e.g. ['androidx.appcompat:appcompat']. Each entry is
	// a Maven coordinate WITHOUT the version (group:artifact), or a file
	// name for a local AAR in deps/. A repackaged AAR ships as
	// <your-package>.repacked.<file>.aar, with its classes, manifest
	// package and resources renamed, so two extensions shipping
	// different versions of the same AAR can never clash at app build
	// time (App Inventor de-duplicates AARs by package name). Empty
	// means every resource AAR ships whole, as before.
	RepackageAars []string `yaml:"repackage_aars"`
	// OriginalNames lists Java packages whose classes keep their
	// original names inside a repackaged AAR, because native code
	// finds them by name (JNI). Keep as few as possible — kept classes
	// can still clash with another extension shipping the same ones.
	OriginalNames []string     `yaml:"original_names"`
	Kotlin        KotlinConfig `yaml:"kotlin"`
	KotlinVersion string       `yaml:"kotlin_version"`
	// Xtend enables Xtend sources: `.xtend` files under `src/`
	// (same layout as the Java sources) are compiled with the
	// Xtend compiler (org.eclipse.xtend 2.38.0, from Maven
	// Central) to generated Java, which then feeds the normal
	// javac pipeline — pre-compile pass, annotation processor,
	// D8 — exactly like a hand-written .java file. Off by
	// default: with it on, `aixfy sync` also fetches the compiler
	// (a build tool, like kotlinc) and the two runtime libraries
	// the generated code may need (org.eclipse.xtend.lib and
	// org.eclipse.xtext.xbase.lib), which ship merged into
	// AndroidRuntime.jar like any other compile dependency —
	// MIT's runtime does not provide them, unlike the Kotlin
	// stdlib. A `.xtend` file with the flag off fails the build
	// loudly instead of being silently skipped.
	Xtend bool `yaml:"xtend"`
	// JavaHome pins the JDK used to compile this project (javac, kotlinc,
	// desugar, D8/R8). Empty means JAVA_HOME or the JDK on PATH. The
	// Gradle daemon that resolves dependencies always uses the system
	// JDK (it needs 17+), so java_home never breaks dependency sync.
	JavaHome string `yaml:"java_home"`
	// TargetPlatform selects the builder the extension targets:
	// appinventor (default), kodular, niotron or androidbuilder. It
	// only selects which builder's block images the generated docs
	// embed inline (and list first) — the compile classpath does NOT
	// switch: Kodular/Niotron/AndroidBuilder runtime jars are not
	// publicly downloadable from a stable source, so the extension
	// still compiles against the bundled MIT App Inventor runtime
	// classes. See NormalizeTargetPlatform.
	TargetPlatform string `yaml:"target_platform"`
}

// NewDefaultConfig returns a Config with default values.
func NewDefaultConfig() *Config {
	proguardDefault := false
	// The default resolver is Gradle on every platform, Android
	// included: on the phone the launcher runs Gradle embedded
	// in its own JVM (no daemon process for Android to refuse),
	// so a project syncs the same way everywhere. Projects with
	// no dependencies, or only bundled runtime libraries, never
	// spawn Gradle at all (offline bundled resolution), so the
	// default costs nothing until a real dependency appears.
	// `resolver: maven` / --maven still select the built-in
	// Maven engine anywhere.
	resolver := "gradle"
	return &Config{
		MinSDK:         7,
		Desugar:        false,
		DesugarSources: false,
		DesugarDeps:    false,
		DesugarDex:     false,
		R8:             false,
		Proguard:       &proguardDefault,
		// Consumer keep rules ship with libraries because only
		// the library author knows what reflection reaches;
		// collecting them is the safe default (2026-12-27).
		// collect_rules: false opts out explicitly.
		CollectRules:         true,
		Resolver:             resolver,
		TargetPlatform:       "appinventor",
		GenDocs:              false,
		Components:           []string{},
		ShadowBlocks:         false,
		AutoVersion:          true,
		VersionedAix:         false,
		Deannonate:           true,
		FilterMitClasses:     false,
		OptimizeAars:         false,
		Assets:               []string{},
		AppAssets:            []string{},
		Authors:              []string{},
		Dependencies:         []string{},
		SharedDeps:           []string{},
		CompileTime:          []string{},
		Excludes:             []string{},
		Xmls:                 []string{},
		ProvidedDependencies: []string{},
		Override:             []string{},
		Relocate:             []string{},
		RepackageAars:        []string{},
		OriginalNames:        []string{},
		Repositories:         []string{},
		Kotlin: KotlinConfig{
			Enabled:         false,
			CompilerVersion: utils.DefaultKtVersion,
		},
	}
}

// LoadConfig reads and parses the configuration from a file.
func LoadConfig(filePath string) (*Config, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}

	cfg := NewDefaultConfig()
	// Strict decoding: an unknown key (usually a typo like
	// `min_skd: 99`) used to be silently ignored, so doctor reported
	// a broken config as valid. KnownFields makes it an error.
	// shadow_blocks / authors / homepage stay parsed (they are struct
	// fields) but are documented as ignored by the build.
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		return nil, err
	}
	// A second YAML document used to be silently ignored — only the
	// first was ever decoded. Error on a second non-empty document
	// instead of dropping config the author thought was live.
	var extra yaml.Node
	if err := dec.Decode(&extra); err != nil && err != io.EOF {
		return nil, err
	} else if err == nil && !isEmptyYAMLDocument(&extra) {
		return nil, fmt.Errorf("aixfy.yml contains more than one YAML document (only a single document is supported)")
	}

	// Normalize fast-cli aliases
	if len(cfg.Authors) == 0 && cfg.Author != "" {
		cfg.Authors = []string{cfg.Author}
	}
	// M-1: record whether `resolver:` was actually set. The
	// main decode above runs over NewDefaultConfig, so an unset
	// key is indistinguishable from an explicit default in the
	// value alone. A pointer probe tells them apart: nil means
	// the key is absent. The file already passed strict decoding
	// above, so a probe error here is impossible in practice.
	var keyProbe struct {
		Resolver *string `yaml:"resolver"`
		// Kotlin is probed the same way: whether the `kotlin:`
		// key is present at all decides whether a top-level
		// `kotlin_version:` pin may imply Kotlin-on (B5-M1).
		Kotlin *yaml.Node `yaml:"kotlin"`
	}
	if err := yaml.Unmarshal(data, &keyProbe); err == nil && keyProbe.Resolver != nil {
		cfg.ResolverSet = true
	}
	// A java_home written with forward slashes (C:/Users/...) must
	// come back in the OS-native form: every other path the tool
	// produces uses native separators, and a raw yml value would
	// compare unequal to them (notably on Windows, where Clean
	// turns / into \). Clean is a no-op for an already-native
	// path, so Linux behaviour is unchanged.
	if cfg.JavaHome != "" {
		cfg.JavaHome = filepath.Clean(cfg.JavaHome)
	}
	if cfg.DesugarDex || cfg.DesugarSources || cfg.DesugarDeps {
		cfg.Desugar = true
	}
	// B5-M1: a pin implies Kotlin-on ONLY when the `kotlin:` key
	// is absent — the create template enables Kotlin for Kotlin
	// projects by writing `kotlin_version:` alone. Applied
	// unconditionally, the pin vetoed an explicit off-switch
	// (`kotlin: false` / `kotlin: {enabled: false}`) and silently
	// re-enabled Kotlin. When the key is present, the author's
	// choice stands; the pin still sets the version.
	// B7-L2: normalise the pin (and the map version) once here —
	// a padded pin (' 2.4.21') used to load untrimmed, then fail
	// every downstream use (getKotlinLibDir joins the raw version
	// into a path) and false-conflict with the identical map
	// version. validKotlinVersionPin already treats the trimmed
	// form as canonical, so trim (and unquote) at load. A pin
	// that trims to nothing is left as-is so Validate still
	// rejects it as not-a-version.
	if cfg.KotlinVersion != "" {
		if trimmed := normalizeKotlinVersionPin(cfg.KotlinVersion); trimmed != "" {
			cfg.KotlinVersion = trimmed
		}
		if keyProbe.Kotlin == nil {
			cfg.Kotlin.Enabled = true
		}
		// B6-L4: the pin must not silently overwrite an explicit
		// `kotlin.compiler_version:` — when the map sets a
		// different version, the two author-chosen versions
		// contradict each other, and the map value used to be
		// discarded without a word (a template pin vetoed a
		// deliberate downgrade). Refuse loudly naming both; an
		// equal value is the same version twice and loads fine.
		// The keyProbe.Kotlin node cannot be read for this: a
		// *yaml.Node probe field comes back empty (Kind 0) in
		// this yaml.v3 — it only supports the nil check B5-M1
		// uses. Probe the map's compiler_version with a second,
		// struct-shaped decode instead; a scalar `kotlin:`
		// (true/false) fails that decode, which just means there
		// is no map version to conflict with.
		var kotlinMapProbe struct {
			Kotlin *struct {
				CompilerVersion *string `yaml:"compiler_version"`
			} `yaml:"kotlin"`
		}
		if err := yaml.Unmarshal(data, &kotlinMapProbe); err == nil && kotlinMapProbe.Kotlin != nil && kotlinMapProbe.Kotlin.CompilerVersion != nil {
			mapVer := normalizeKotlinVersionPin(*kotlinMapProbe.Kotlin.CompilerVersion)
			// B7-L2: skip the conflict when Kotlin is disabled —
			// neither version is ever used there, so a disabled
			// feature must not veto the whole config.
			if cfg.Kotlin.Enabled && mapVer != "" && mapVer != cfg.KotlinVersion {
				return nil, fmt.Errorf("kotlin_version: %q conflicts with kotlin.compiler_version: %q — both set the Kotlin compiler version; remove one, or make them agree", cfg.KotlinVersion, mapVer)
			}
		}
		cfg.Kotlin.CompilerVersion = cfg.KotlinVersion
	}
	// B7-L2: a map-only version is normalised too, for the same
	// downstream reason (the getKotlinLibDir path join).
	if cfg.Kotlin.CompilerVersion != "" {
		if trimmed := normalizeKotlinVersionPin(cfg.Kotlin.CompilerVersion); trimmed != "" {
			cfg.Kotlin.CompilerVersion = trimmed
		}
	}
	if cfg.Kotlin.Enabled && cfg.Kotlin.CompilerVersion == "" {
		cfg.Kotlin.CompilerVersion = utils.DefaultKtVersion
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

// isEmptyYAMLDocument reports whether a decoded document carries no
// content: a bare trailing "---" (or trailing blank lines) decodes to
// a null document, which is not a second config.
func isEmptyYAMLDocument(n *yaml.Node) bool {
	if n == nil || n.Kind == 0 {
		return true
	}
	if n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return true
		}
		return isEmptyYAMLDocument(n.Content[0])
	}
	return n.Tag == "!!null" && n.Value == ""
}

// ValidTargetPlatforms are the builders target_platform accepts,
// in canonical order.
var ValidTargetPlatforms = []string{"appinventor", "kodular", "niotron", "androidbuilder"}

// targetPlatformDisplayNames maps each platform to the name the docs
// use for it.
var targetPlatformDisplayNames = map[string]string{
	"appinventor":    "MIT App Inventor",
	"kodular":        "Kodular",
	"niotron":        "Niotron",
	"androidbuilder": "Android Builder",
}

// NormalizeTargetPlatform lowercases and trims the value, defaults
// "" to "appinventor", and fails loudly on anything else — a typo
// like `target_platform: kodularr` must not silently build docs for
// the wrong builder.
func NormalizeTargetPlatform(value string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return "appinventor", nil
	}
	for _, p := range ValidTargetPlatforms {
		if v == p {
			return v, nil
		}
	}
	return "", fmt.Errorf("target_platform %q is not supported (want one of: appinventor, kodular, niotron, androidbuilder)", value)
}

// TargetPlatformDisplayName returns the human name of a normalized
// platform ("MIT App Inventor" for appinventor); an unknown value is
// returned as-is.
func TargetPlatformDisplayName(platform string) string {
	if name, ok := targetPlatformDisplayNames[platform]; ok {
		return name
	}
	return platform
}

// NativeTargetABIs returns the ABIs a `native:` config ships:
// the listed target_abis, or the default pair (arm64-v8a +
// armeabi-v7a) when the list is empty. Nil when there is no
// `native:` key at all (feature off).
//
// The default is a decision, not an accident (2026-11-27): Google
// Play requires 64-bit support, so arm64-v8a is mandatory, and
// armeabi-v7a still covers the large share of real 32-bit devices.
// x86_64 is emulator/Chromebook-only, and native libraries never
// work in the Companion/emulator anyway, so shipping it by default
// multiplied the .so payload for no real device. armeabi (ARMv5)
// cannot be built by any modern NDK (support removed in r17) and
// has ~no devices left — it stays opt-in, prebuilt only, via an
// explicit target_abis. An author who wants all four lists them.
func (c *Config) NativeTargetABIs() []string {
	if c.Native == nil {
		return nil
	}
	if len(c.Native.TargetABIs) == 0 {
		return []string{"arm64-v8a", "armeabi-v7a"}
	}
	return c.Native.TargetABIs
}

// NativeStripEnabled reports whether staged .so files are stripped
// (see NativeConfig.Strip): on unless the config explicitly sets
// `strip: false` under `native:`. With no `native:` key there is
// nothing to strip, so it reports false.
func (c *Config) NativeStripEnabled() bool {
	if c.Native == nil || c.Native.Strip == nil {
		return c.Native != nil
	}
	return *c.Native.Strip
}

// NativeCompileABIs returns the ABIs C/C++ compilation builds
// for: the listed target_abis when set, otherwise the default pair
// (arm64-v8a + armeabi-v7a — same default as NativeTargetABIs, for
// the same reasons). armeabi (ARMv5) is never in this list — the
// NDK removed armeabi support in r17, and its own toolchain file
// refuses it ("armeabi is no longer supported. Use armeabi-v7a.")
// — so an armeabi .so can only ever arrive prebuilt, via jni_libs.
// Nil when there is no `native:` key at all.
func (c *Config) NativeCompileABIs() []string {
	if c.Native == nil {
		return nil
	}
	var out []string
	if len(c.Native.TargetABIs) == 0 {
		out = []string{"arm64-v8a", "armeabi-v7a"}
	} else {
		for _, abi := range c.Native.TargetABIs {
			if abi != "armeabi" {
				out = append(out, abi)
			}
		}
	}
	return out
}

// NativePlatform returns the Android API level the native code
// targets: the explicit `native.platform` when set, otherwise the
// minSdk floor — max(21, min_sdk). 0 when there is no `native:`
// key at all.
func (c *Config) NativePlatform() int {
	if c.Native == nil {
		return 0
	}
	if c.Native.Platform != 0 {
		return c.Native.Platform
	}
	if c.MinSDK > 21 {
		return c.MinSDK
	}
	return 21
}

// Validate checks the parsed values: min_sdk must be a real Android
// API level and resolver must be one of the engines the tool knows.
// isWindowsAbsolutePath reports whether s is an absolute Windows
// path: a drive-letter path (C:\... or C:/...) or a UNC path
// (\\server\share\...). filepath.IsAbs cannot be used for this —
// it answers for the runtime OS, so on Linux a Windows path looks
// relative and slipped through Validate's absolute-path check,
// only to fail later as "missing from deps/". The string itself
// is checked, so the rejection holds on every OS. A drive-relative
// path (C:foo.jar, no slash after the colon) is not absolute and
// is left for the later check to reject as missing.
func isWindowsAbsolutePath(s string) bool {
	if len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return true
	}
	return strings.HasPrefix(s, `\\`)
}

// validateLocalDepFile rejects a local .jar/.aar entry that is not
// a file inside deps/: absolute paths (Unix or Windows, including
// UNC) and any ".." segment escape deps/ and would compile against
// a jar outside the project. A drive-relative path (C:foo.jar, no
// slash after the colon) is not absolute and is left for the later
// check to reject as missing, as in B3-L9.
func validateLocalDepFile(entry string) error {
	if strings.HasPrefix(entry, "/") || isWindowsAbsolutePath(entry) || strings.Contains(entry, "..") {
		return fmt.Errorf("%q must be a file inside deps/ (no absolute paths, no \"..\")", entry)
	}
	return nil
}

// validateLocalDepLists applies validateLocalDepFile to the local
// .jar/.aar entries of a dep list. Maven coordinates carry no
// .jar/.aar suffix and pass through untouched.
func validateLocalDepLists(listName string, entries []string) error {
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.HasSuffix(strings.ToLower(entry), ".jar") || strings.HasSuffix(strings.ToLower(entry), ".aar") {
			if err := validateLocalDepFile(entry); err != nil {
				return fmt.Errorf("%s: %v", listName, err)
			}
		}
	}
	return nil
}

func (c *Config) Validate() error {
	if c.MinSDK < 1 || c.MinSDK > 37 {
		return fmt.Errorf("min_sdk %d is out of range (1-37)", c.MinSDK)
	}
	if c.CompileSDK < 0 || c.CompileSDK > 37 {
		return fmt.Errorf("compile_sdk %d is out of range (0 = default, or 1-37)", c.CompileSDK)
	}
	// 0 means "not set" (use the bundled android.jar). Any real level
	// must be at least min_sdk: compiling against an older API than
	// the extension claims to support makes no sense.
	if c.CompileSDK != 0 && int(c.CompileSDK) < c.MinSDK {
		return fmt.Errorf("compile_sdk %d is below min_sdk %d (compile_sdk must be at least min_sdk)", c.CompileSDK, c.MinSDK)
	}
	// Kotlin 2.4 dropped language versions 1.x entirely: the
	// compiler rejects -language-version 1.9 with "language version
	// 1.9 is no longer supported". Catch a stale pin here, at load
	// time, with a message that says what to do — instead of
	// letting the compiler fail cryptically mid-build. A pin newer
	// than the bundled engine is an error too: the driver would
	// only warn and clamp to the engine version, so a newer pin
	// silently compiles as the engine and a newer-only API fails
	// as an unresolved reference. The ceiling is
	// utils.DefaultKtVersion — the bundled engine version, which
	// must track services.KotlinEngineVersion (guarded by
	// TestKotlinEngineVersionMatchesDefault in pkg/services).
	// B7-L3: the error names the key the user actually wrote —
	// a map-only `kotlin.compiler_version:` used to fail as
	// `kotlin_version:`, a key that does not exist in the file.
	for _, kv := range []struct {
		label string
		ver   string
	}{
		{"kotlin_version", c.KotlinVersion},
		{"kotlin.compiler_version", c.Kotlin.CompilerVersion},
	} {
		ver := kv.ver
		if ver == "" {
			continue
		}
		// A pin is a version, never a path: parseKotlinVersion
		// only reads the first two segments, so a pin like
		// "2.4.21/../../../evil" used to pass this check — and
		// the pin is later joined into a directory path
		// (getKotlinLibDir), so the "../" segments escaped the
		// tool tree and put attacker jars on an executed
		// classpath (aixfy test, KaptCli fallback). Reject
		// anything that is not dotted numbers (one "-RC" style
		// suffix tolerated) before anything else reads it.
		if !validKotlinVersionPin(ver) {
			return fmt.Errorf("%s %q is not a version like \"2.4.21\"", kv.label, ver)
		}
		major, _, ok := parseKotlinVersion(ver)
		if !ok {
			return fmt.Errorf("%s %q is not a version like \"2.4.21\"", kv.label, ver)
		}
		if major < 2 {
			return fmt.Errorf("%s %q is no longer supported — the Kotlin 2.4 compiler dropped language versions 1.x; remove the pin or raise it to 2.0 or newer (the bundled default is %s)", kv.label, ver, utils.DefaultKtVersion)
		}
		if cmp, ok := compareKotlinVersion(ver, utils.DefaultKtVersion); ok && cmp > 0 {
			return fmt.Errorf("%s %q is newer than the bundled Kotlin compiler engine (%s) — the build would silently compile with %s instead; remove the pin or set it to %s or older", kv.label, ver, utils.DefaultKtVersion, utils.DefaultKtVersion, utils.DefaultKtVersion)
		}
	}
	switch c.Resolver {
	case "", "gradle", "maven":
	default:
		return fmt.Errorf("resolver %q is not supported (want gradle or maven)", c.Resolver)
	}
	// Shape checks for `repositories:` — a URL is the only thing
	// that can go here, and both resolvers take it verbatim: the
	// Maven path joins it into HTTP requests, the Gradle path
	// renders it into the generated build script. A newline in an
	// entry (a YAML block scalar, or a pasted multi-line value)
	// used to reach the Gradle script raw and fail the sync with
	// a Groovy parse error naming no `aixfy.yml` entry, so reject
	// control characters and non-URLs here, at load time, with
	// the entry named. http(s) needs a host; file:// is allowed
	// for a local Gradle/Maven repo dir.
	for _, repo := range c.Repositories {
		if strings.TrimSpace(repo) == "" {
			return fmt.Errorf("repositories: an entry is empty (want a repository URL like \"https://example.com/maven2\")")
		}
		for _, r := range repo {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("repositories: %q contains a control character — a repository URL must be a single line", repo)
			}
		}
		u, err := url.Parse(repo)
		if err != nil {
			return fmt.Errorf("repositories: %q is not a valid URL (%v)", repo, err)
		}
		switch u.Scheme {
		case "http", "https":
			if u.Host == "" {
				return fmt.Errorf("repositories: %q is not a valid repository URL (an http(s) URL needs a host)", repo)
			}
		case "file":
		default:
			return fmt.Errorf("repositories: %q is not a valid repository URL (want an http(s):// or file:// URL)", repo)
		}
	}
	normalized, err := NormalizeTargetPlatform(c.TargetPlatform)
	if err != nil {
		return err
	}
	c.TargetPlatform = normalized
	// Shape checks for `shared_deps`: entries must name something.
	// Whether the coordinate parses and resolves is checked at
	// build/sync time (resolveSharedDeps), where the error can name
	// the entry and say what to do about it.
	for _, dep := range c.SharedDeps {
		if strings.TrimSpace(dep) == "" {
			return fmt.Errorf("shared_deps: an entry is empty (want a dependency coordinate like \"group:artifact:version\")")
		}
	}
	// Shape checks for `excludes:` — an empty segment matches
	// nothing under Maven (exclusionMatches: "" never equals a
	// group, artifact or version) but would widen to a whole group
	// or module under Gradle (gradleExcludeRules drops the empty
	// side), so a typo-shaped entry must fail at load time on both
	// resolvers naming the entry, instead of silently doing
	// nothing on one and over-excluding on the other (B6-L3). A
	// version/classifier segment is NOT rejected here: it is a real
	// Maven exclusion, and only the Gradle render rejects it
	// (B6-M1) — a Maven project may keep using it.
	for _, ex := range c.Excludes {
		if strings.TrimSpace(ex) == "" {
			return fmt.Errorf("excludes: an entry is empty (want an exclusion like \"group:artifact\")")
		}
		for _, seg := range strings.Split(ex, ":") {
			if strings.TrimSpace(seg) == "" {
				return fmt.Errorf("excludes: %q has an empty segment — an exclusion entry is \"group\", \"group:artifact\", or a full coordinate \"group:artifact:version\" with no empty part", ex)
			}
		}
	}
	// Shape checks for `native:`: entries must name something, and
	// target_abis entries are normalised (trimmed, lowercased) here
	// so every later check sees one spelling. An unknown ABI name
	// is rejected here too — a typo used to be silently ignored
	// (the prebuilt path simply shipped nothing for it), so the
	// known list is named in the error. Whether a listed .so
	// exists and is a real ELF for that ABI is still checked at
	// build time (commands.ValidateNativeLibs), where the error
	// can name the file and the ABI.
	if c.Native != nil {
		for i, abi := range c.Native.TargetABIs {
			abi = strings.ToLower(strings.TrimSpace(abi))
			if abi == "" {
				return fmt.Errorf("native: target_abis has an empty entry (want one of: armeabi, armeabi-v7a, arm64-v8a, x86_64)")
			}
			switch abi {
			case "armeabi", "armeabi-v7a", "arm64-v8a", "x86_64":
			default:
				return fmt.Errorf("native: target_abis has an unknown ABI %q (want one of: armeabi, armeabi-v7a, arm64-v8a, x86_64)", abi)
			}
			c.Native.TargetABIs[i] = abi
		}
		seenABI := make(map[string]bool, len(c.Native.TargetABIs))
		for _, abi := range c.Native.TargetABIs {
			if seenABI[abi] {
				return fmt.Errorf("native: target_abis lists %q more than once", abi)
			}
			seenABI[abi] = true
		}
		for _, entry := range c.Native.JniLibs {
			if strings.TrimSpace(entry) == "" {
				return fmt.Errorf("native: jni_libs has an empty entry (want a project-relative .so path like \"jni/arm64-v8a/libfoo.so\")")
			}
		}
		// native.platform is the -DANDROID_PLATFORM level: 0
		// means "the minSdk floor" (see NativePlatform); a set
		// value below 21 is rejected — the NDK toolchains aixfy
		// targets drop older platforms, and aixfy's minSdk floor
		// is 21 anyway.
		if c.Native.Platform != 0 && (c.Native.Platform < 21 || c.Native.Platform > 37) {
			return fmt.Errorf("native: platform %d is out of range (want 21-37, or leave it out for the minSdk floor)", c.Native.Platform)
		}
	}
	// Shape checks for default_args: keys must be
	// "Component.Method" and every method must name at least one
	// parameter with a real value. Whether the component/method/
	// parameter actually exists — and whether the value fits the
	// parameter's type — is checked at build time against
	// components.json (applyDefaultArgs), because only the
	// processor knows the real signatures.
	for key, params := range c.DefaultArgs {
		comp, method, ok := strings.Cut(key, ".")
		if !ok || comp == "" || method == "" || strings.Contains(method, ".") {
			return fmt.Errorf("default_args: key %q must be \"Component.Method\"", key)
		}
		if len(params) == 0 {
			return fmt.Errorf("default_args: %q names no parameters", key)
		}
		for param, value := range params {
			if param == "" {
				return fmt.Errorf("default_args: %q has an empty parameter name", key)
			}
			if value == nil {
				return fmt.Errorf("default_args: %s: parameter %q needs a value", key, param)
			}
		}
	}
	// java_version: only 11, 17 and 21 are offered (0 = unset =
	// the 1.8 default). Anything else — 8 (just omit the key),
	// 25, preview releases — fails here with the allowed list
	// named, instead of dying halfway through compilation with a
	// javac error.
	switch c.JavaVersion {
	case 0, 11, 17, 21:
	default:
		return fmt.Errorf("java_version %d is not supported (want 11, 17 or 21; omit it for the 1.8 default)", c.JavaVersion)
	}
	// B4-L3: the deps/ rule for the other four lists (see the
	// override check below): a local .jar/.aar entry must be a
	// file inside deps/, so `../escape.jar` fails here at load
	// time instead of compiling against a jar outside deps/.
	for _, l := range []struct {
		name    string
		entries []string
	}{
		{"dependencies:", c.Dependencies},
		{"shared_deps:", c.SharedDeps},
		{"provided_dependencies:", c.ProvidedDependencies},
		{"compile_time:", c.CompileTime},
	} {
		if err := validateLocalDepLists(l.name, l.entries); err != nil {
			return err
		}
	}
	// Shape checks for override: each entry is a Maven coordinate
	// (group:artifact:version, at least three colon-separated
	// non-empty parts) or a local .jar/.aar file in deps/. Whether
	// the named provided library exists and the replacement
	// resolves is checked at build/sync time (ValidateOverrides),
	// where the error can name the entry and say what to do.
	//
	// B4-L3: the same "a file inside deps/" rule applies to a
	// local .jar/.aar entry in any of the other four lists, not
	// just override: (B3-L9 closed it for override: only).
	// A `../escape.jar` under dependencies: used to pass Validate
	// and compile against a jar outside deps/; an absolute path
	// failed later as a nonsense "deps/<abs-path>" missing file.
	// validateLocalDepFile is shared by all five lists so the
	// check fires at load time for every one of them.
	for _, entry := range c.Override {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return fmt.Errorf("override: an entry is empty (want a Maven coordinate like \"group:artifact:version\" or a local file like \"my-lib.jar\")")
		}
		if strings.HasSuffix(strings.ToLower(entry), ".jar") || strings.HasSuffix(strings.ToLower(entry), ".aar") {
			if err := validateLocalDepFile(entry); err != nil {
				return fmt.Errorf("override: %v", err)
			}
			continue
		}
		parts := strings.Split(entry, ":")
		if len(parts) < 3 {
			return fmt.Errorf("override: %q is neither a Maven coordinate (\"group:artifact:version\") nor a .jar/.aar file", entry)
		}
		for _, part := range parts {
			if strings.TrimSpace(part) == "" {
				return fmt.Errorf("override: %q has an empty part (want \"group:artifact:version\")", entry)
			}
		}
	}
	return nil
}

// compareKotlinVersion compares two dotted Kotlin versions
// numerically (2.4.22 > 2.4.21, 2.5 > 2.4.21, 2.4.21 == 2.4.21);
// ok is false when either side does not parse as dotted numbers.
func compareKotlinVersion(a, b string) (int, bool) {
	parse := func(v string) ([]int, bool) {
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if i := strings.IndexAny(v, "-+"); i >= 0 {
			v = v[:i]
		}
		parts := strings.Split(v, ".")
		nums := make([]int, 0, len(parts))
		for _, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil, false
			}
			nums = append(nums, n)
		}
		return nums, true
	}
	an, okA := parse(a)
	bn, okB := parse(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < len(an) && i < len(bn); i++ {
		if an[i] != bn[i] {
			if an[i] < bn[i] {
				return -1, true
			}
			return 1, true
		}
	}
	switch {
	case len(an) < len(bn):
		return -1, true
	case len(an) > len(bn):
		return 1, true
	default:
		return 0, true
	}
}

// normalizeKotlinVersionPin trims surrounding whitespace and quotes
// from a version pin — the canonical form validKotlinVersionPin
// checks against. Used at load time (B7-L2) so a padded pin
// (' 2.4.21') never reaches a path join or a version compare
// untrimmed.
func normalizeKotlinVersionPin(ver string) string {
	return strings.Trim(strings.TrimSpace(ver), `"'`)
}

// validKotlinVersionPin reports whether ver is a plain dotted version
// like "2.4.21" (quotes and one trailing "-RC" style suffix tolerated).
// A pin is a version, never a path: it must contain no "/" or "\"
// and no "..", and the part before any suffix must be dotted numbers
// only. Anything else is rejected before the pin reaches a path join
// (see getKotlinLibDir) or a version compare.
func validKotlinVersionPin(ver string) bool {
	ver = strings.Trim(strings.TrimSpace(ver), `"'`)
	if ver == "" || strings.ContainsAny(ver, `/\`) || strings.Contains(ver, "..") {
		return false
	}
	if i := strings.IndexAny(ver, "-+"); i >= 0 {
		ver = ver[:i]
	}
	if ver == "" {
		return false
	}
	for _, p := range strings.Split(ver, ".") {
		if p == "" {
			return false
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// parseKotlinVersion splits a version like "2.4.21" (quotes and a
// trailing "-RC" style suffix tolerated) into major/minor. ok is
// false when the first two parts are not numbers.
func parseKotlinVersion(ver string) (major, minor int, ok bool) {
	ver = strings.Trim(strings.TrimSpace(ver), `"'`)
	if i := strings.IndexAny(ver, "-+"); i >= 0 {
		ver = ver[:i]
	}
	parts := strings.Split(ver, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return major, minor, true
}
