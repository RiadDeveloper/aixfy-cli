package commands

// Review loop 2026-12-03, cycle 5, area A — targeted tests for
// A5-M1, A5-L1, A5-L2, A5-L3 and A5-L4. Each test FAILS on the
// unfixed code (new helpers do not compile there; the L4 test
// pins the helper contract the call site must honour) and PASSES
// after the fix.

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// minimalClassWithMetadata builds a minimal valid class file for
// com/example/Widget whose class-level RuntimeVisibleAnnotations
// carry one annotation of the given descriptor. descriptor == ""
// means no annotations at all. withArrayValue adds one
// element_value_pair (d1 = ["x"]) to exercise the annotation
// element-value skipping in classHasKotlinMetadata.
func minimalClassWithMetadata(t *testing.T, descriptor string, withArrayValue bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	put16 := func(v int) {
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(v))
		buf.Write(b[:])
	}
	// Constant pool: 1 Widget, 2 Object, 3 RuntimeVisibleAnnotations,
	// 4 descriptor, 5 "d1", 6 "x", 7 Class(1), 8 Class(2).
	utf8s := []string{"com/example/Widget", "java/lang/Object", "RuntimeVisibleAnnotations"}
	if descriptor != "" {
		utf8s = append(utf8s, descriptor)
	}
	if withArrayValue {
		utf8s = append(utf8s, "d1", "x")
	}
	buf.Write([]byte{0xCA, 0xFE, 0xBA, 0xBE})
	put16(0)
	put16(52)
	put16(1 + len(utf8s) + 2)
	for _, s := range utf8s {
		buf.WriteByte(1)
		put16(len(s))
		buf.WriteString(s)
	}
	buf.WriteByte(7)
	put16(1)
	buf.WriteByte(7)
	put16(2)
	put16(0x0021)
	put16(len(utf8s) + 1)
	put16(len(utf8s) + 2)
	put16(0) // interfaces
	put16(0) // fields
	put16(0) // methods
	if descriptor == "" {
		put16(0) // attributes
		return buf.Bytes()
	}
	var body bytes.Buffer
	put16b := func(v int) {
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(v))
		body.Write(b[:])
	}
	put16b(1) // num_annotations
	put16b(4) // type_index -> descriptor
	if withArrayValue {
		put16b(1) // num_element_value_pairs
		put16b(5) // element_name_index -> "d1"
		body.WriteByte('[')
		put16b(1) // array length
		body.WriteByte('s')
		put16b(6) // const_value_index -> "x"
	} else {
		put16b(0)
	}
	put16(1) // attributes
	put16(3) // attribute_name_index -> RuntimeVisibleAnnotations
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], uint32(len(body.Bytes())))
	buf.Write(lb[:])
	buf.Write(body.Bytes())
	return buf.Bytes()
}

// A5-M1: only a class-level kotlin.Metadata annotation counts —
// another annotation, no annotation, or the descriptor appearing
// merely as a Utf8 string must not.
func TestClassHasKotlinMetadata(t *testing.T) {
	if !classHasKotlinMetadata(minimalClassWithMetadata(t, "Lkotlin/Metadata;", false)) {
		t.Error("class with class-level @Metadata not detected")
	}
	if !classHasKotlinMetadata(minimalClassWithMetadata(t, "Lkotlin/Metadata;", true)) {
		t.Error("class with @Metadata carrying an array element value not detected")
	}
	if classHasKotlinMetadata(minimalClassWithMetadata(t, "Lcom/example/Other;", false)) {
		t.Error("class with a different annotation falsely detected as carrying @Metadata")
	}
	if classHasKotlinMetadata(minimalClassWithMetadata(t, "", false)) {
		t.Error("class with no annotations falsely detected as carrying @Metadata")
	}
	// The descriptor as a bare Utf8 string (a string literal, a
	// debug signature) is not an annotation.
	utf8Only := minimalClass(t,
		[]string{"Lkotlin/Metadata;", "java/lang/Object", "Test"},
		[]int{2}, 4, 4)
	if classHasKotlinMetadata(utf8Only) {
		t.Error("class mentioning Lkotlin/Metadata only as a Utf8 string falsely detected")
	}
	for _, bad := range [][]byte{nil, {}, {0xCA, 0xFE, 0xBA, 0xBE}, []byte("not a class file")} {
		if classHasKotlinMetadata(bad) {
			t.Errorf("malformed input falsely detected as carrying @Metadata")
		}
	}
}

// A5-M1: the enumeration behind the keepnames rules — the
// @Metadata class is listed, a plain class is not, and
// kotlin/Metadata itself is excluded (the -keep rule already
// keeps the annotation type whole).
func TestKotlinMetadataClasses(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "in.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"com/example/Widget.class":    minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"com/example/Plain.class":     minimalClassWithMetadata(t, "", false),
		"kotlin/Metadata.class":       minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"META-INF/main.kotlin_module": []byte("module"),
	})
	classes, err := kotlinMetadataClasses(jarPath)
	if err != nil {
		t.Fatalf("kotlinMetadataClasses: %v", err)
	}
	if len(classes) != 1 || classes[0] != "com/example/Widget" {
		t.Fatalf("kotlinMetadataClasses = %v, want [com/example/Widget]", classes)
	}
	if _, err := kotlinMetadataClasses(filepath.Join(dir, "missing.jar")); err == nil {
		t.Fatal("kotlinMetadataClasses on a missing jar must fail")
	}
}

// A5-M1 as amended by A6-M2: when kotlin-reflect ships,
// gatherProguardRules must emit a -keep rule for every non-stdlib
// class carrying @Metadata — that is what stops R8/ProGuard
// renaming them and dropping the annotation. A5-M1 used -keepnames
// here, but A6-M2 proved keepnames leaves ghost properties: the
// shrinker removes unused accessors while @Metadata still names
// them, so reflect throws reading them. Non-stdlib @Metadata
// classes therefore get -keep (members survive too); stdlib
// kotlin/* classes keep -keepnames, so the whole stdlib is not
// kept alive. Without reflect anywhere, no keep/keepnames rule may
// appear (non-reflect shrink output stays byte-identical).
func TestGatherProguardRulesKeepKotlinMetadataWhenReflectPresent(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	jarPath := filepath.Join(dir, "merged.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"com/example/Widget.class": minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"com/example/Plain.class":  minimalClassWithMetadata(t, "", false),
	})
	reflectJar := makeTestClassJar(t, "kotlin/reflect/jvm/internal/ReflectionFactory.class")
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc.refOnlyJars = []string{reflectJar}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, jarPath, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	if !strings.Contains(joined, "-keep class com.example.Widget { *; }") {
		t.Errorf("gatherProguardRules missing -keep for the @Metadata class with reflect present;\n got:\n%s", joined)
	}
	if strings.Contains(joined, "-keepnames class com.example.Widget") {
		t.Errorf("gatherProguardRules keepnamed a non-stdlib @Metadata class (members would be ghosted, A6-M2);\n got:\n%s", joined)
	}
	if strings.Contains(joined, "-keepnames class com.example.Plain") {
		t.Errorf("gatherProguardRules keepnamed a class without @Metadata;\n got:\n%s", joined)
	}

	// Negative: the same merged jar, no reflect anywhere, must
	// get no keep/keepnames rule at all.
	bc2 := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	rules2, err := bc2.gatherProguardRules(&config.Config{CollectRules: false}, jarPath, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	if strings.Contains(strings.Join(rules2, "\n"), "-keepnames class com.example.") || strings.Contains(strings.Join(rules2, "\n"), "-keep class com.example.") {
		t.Errorf("gatherProguardRules kept Kotlin classes with no reflect present;\n got:\n%s", strings.Join(rules2, "\n"))
	}

	// Negative: reflect present but no class carries @Metadata —
	// no keepnames rule to emit.
	plainJar := filepath.Join(dir, "plain.jar")
	writeDupTestJar(t, plainJar, map[string][]byte{
		"com/example/Plain.class": minimalClassWithMetadata(t, "", false),
	})
	bc3 := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc3.refOnlyJars = []string{reflectJar}
	rules3, err := bc3.gatherProguardRules(&config.Config{CollectRules: false}, plainJar, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	if strings.Contains(strings.Join(rules3, "\n"), "-keepnames class com.example.") {
		t.Errorf("gatherProguardRules keepnamed classes when none carries @Metadata;\n got:\n%s", strings.Join(rules3, "\n"))
	}
}

// A5-L3: the keepKotlin flip predicate — a jar with a
// .kotlin_module counts, and so does a Java-written jar that
// merely references kotlin/* (the KtMetaTest shape: kotlinref.jar
// has no Kotlin-compiled code, yet the stdlib fallback merges real
// Kotlin classes behind it). A plain jar and an empty list do not.
func TestKotlinInDeps(t *testing.T) {
	real, err := os.ReadFile("testdata/kotlin_refs.class")
	if err != nil {
		t.Fatal(err)
	}
	plain := minimalClass(t, []string{"java/lang/Object"}, []int{1}, 2, 2)
	moduleJar := makeSourcesJar(t, map[string][]byte{
		"META-INF/lib.kotlin_module": []byte("module"),
		"com/lib/Kt.class":           plain,
	})
	refJar := makeSourcesJar(t, map[string][]byte{"com/lib/KtLib.class": real})
	plainJar := makeSourcesJar(t, map[string][]byte{"com/lib/Plain.class": plain})
	if !kotlinInDeps([]string{moduleJar}) {
		t.Fatal("jar with a .kotlin_module not detected")
	}
	if !kotlinInDeps([]string{refJar}) {
		t.Fatal("jar merely referencing kotlin/* not detected — the A5-L3 shape")
	}
	if !kotlinInDeps([]string{plainJar, refJar}) {
		t.Fatal("mixed jar list with one kotlin-referencing jar not detected")
	}
	if kotlinInDeps([]string{plainJar}) {
		t.Fatal("plain jar detected as Kotlin")
	}
	if kotlinInDeps(nil) {
		t.Fatal("empty jar list detected as Kotlin")
	}
	if kotlinInDeps([]string{filepath.Join(t.TempDir(), "missing.jar")}) {
		t.Fatal("missing jar detected as Kotlin")
	}
}

// shrinkFixture builds the A5-L1/A5-L2 fixture: a pre-shrink jar
// with two .kotlin_module files (one for com.example.kotlib, one
// for untouched com.example.other), the Widget/LibKt classes, and
// kotlin-reflect shipping whole in refOnlyJars (the KtReflectShared
// shape). It returns the BuildCommand, the pre-shrink jar path,
// and a snapshot taken from it.
func shrinkFixture(t *testing.T) (*BuildCommand, string, *kotlinShrinkSnapshot) {
	t.Helper()
	dir := t.TempDir()
	preJar := filepath.Join(dir, "pre.jar")
	writeDupTestJar(t, preJar, map[string][]byte{
		"com/example/kotlib/Widget.class": minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"com/example/kotlib/LibKt.class":  []byte("fake-class-bytes"),
		"com/example/other/Bar.class":     []byte("fake-class-bytes"),
		"META-INF/main.kotlin_module":     []byte("\x00\x00header com.example.kotlib LibKt tail"),
		"META-INF/other.kotlin_module":    []byte("\x00\x00header com.example.other tail"),
	})
	reflectJar := makeTestClassJar(t, "kotlin/reflect/jvm/internal/ReflectionFactory.class")
	bc := &BuildCommand{lgr: services.NewLogger(), keepKotlin: true}
	bc.refOnlyJars = []string{reflectJar}
	snap, err := bc.snapshotKotlinBeforeShrink(preJar)
	if err != nil {
		t.Fatalf("snapshotKotlinBeforeShrink: %v", err)
	}
	if snap == nil || !snap.reflectPresent || snap.metadataClasses != 1 {
		t.Fatalf("snapshot = %+v, want reflect present with 1 @Metadata class", snap)
	}
	return bc, preJar, snap
}

// shrunkJar writes the post-shrink jar for the fixture: Widget
// renamed to repacked/a, LibKt removed, Bar kept — the R8 shape
// from the cycle-5 review.
func shrunkJar(t *testing.T, dir string) string {
	t.Helper()
	postJar := filepath.Join(dir, "post.jar")
	writeDupTestJar(t, postJar, map[string][]byte{
		"com/example/refl/reflecttest/repacked/a.class": []byte("fake-class-bytes"),
		"com/example/other/Bar.class":                   []byte("fake-class-bytes"),
		"kotlin/Metadata.class":                         []byte("fake-class-bytes"),
	})
	return postJar
}

// A5-L1 + A5-L2: with kotlin-reflect present, the restored modules
// must pass the staleness check — the module naming the renamed /
// removed classes is dropped with a warning, the untouched
// package's module is restored byte-identical. Before the fix the
// R8 restore put the pre-shrink bytes back verbatim (stale) and
// the ProGuard path restored nothing at all.
func TestRestoreKotlinModulesAfterShrinkDropsStaleWhenReflectPresent(t *testing.T) {
	bc, _, snap := shrinkFixture(t)
	postJar := shrunkJar(t, t.TempDir())
	if err := bc.restoreKotlinModulesAfterShrink(postJar, snap, "R8"); err != nil {
		t.Fatalf("restoreKotlinModulesAfterShrink: %v", err)
	}
	kept := readDupTestJar(t, postJar)
	if _, ok := kept["META-INF/main.kotlin_module"]; ok {
		t.Fatal("stale module META-INF/main.kotlin_module was restored although its LibKt was removed and its Widget renamed")
	}
	if got := string(kept["META-INF/other.kotlin_module"]); got != "\x00\x00header com.example.other tail" {
		t.Fatalf("untouched module must be restored byte-identical, got %q", got)
	}
}

// A5-L2 (pin behaviour): without reflect nothing reads the modules,
// so they are restored verbatim even though classes were renamed
// or removed — non-reflect shrink output is unchanged by the
// staleness check.
func TestRestoreKotlinModulesAfterShrinkVerbatimWithoutReflect(t *testing.T) {
	dir := t.TempDir()
	preJar := filepath.Join(dir, "pre.jar")
	writeDupTestJar(t, preJar, map[string][]byte{
		"com/example/kotlib/Widget.class": minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"com/example/kotlib/LibKt.class":  []byte("fake-class-bytes"),
		"META-INF/main.kotlin_module":     []byte("\x00\x00header com.example.kotlib LibKt tail"),
	})
	bc := &BuildCommand{lgr: services.NewLogger(), keepKotlin: true}
	snap, err := bc.snapshotKotlinBeforeShrink(preJar)
	if err != nil {
		t.Fatalf("snapshotKotlinBeforeShrink: %v", err)
	}
	if snap == nil || snap.reflectPresent {
		t.Fatalf("snapshot = %+v, want no reflect present", snap)
	}
	postJar := shrunkJar(t, dir)
	if err := bc.restoreKotlinModulesAfterShrink(postJar, snap, "R8"); err != nil {
		t.Fatalf("restoreKotlinModulesAfterShrink: %v", err)
	}
	kept := readDupTestJar(t, postJar)
	if got := string(kept["META-INF/main.kotlin_module"]); got != "\x00\x00header com.example.kotlib LibKt tail" {
		t.Fatalf("module without reflect must be restored verbatim, got %q", got)
	}
}

// A5-L2: the shrinker drop warns with the shrinker's name, never
// with relocation wording.
func TestDropStaleKotlinModulesAfterShrink(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "in.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"META-INF/lib.kotlin_module":   []byte("\x00\x00header com.example.lib tail"),
		"META-INF/other.kotlin_module": []byte("\x00\x00header com.example.other tail"),
	})
	var warnings []string
	dropped, err := dropStaleKotlinModulesAfterShrink(jarPath, map[string]bool{"com/example/lib/Foo": true}, "R8", func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("dropStaleKotlinModulesAfterShrink: %v", err)
	}
	if len(dropped) != 1 || dropped[0] != "META-INF/lib.kotlin_module" {
		t.Fatalf("dropped = %v, want [META-INF/lib.kotlin_module]", dropped)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "R8") || !strings.Contains(warnings[0], "shrunk jar") || strings.Contains(warnings[0], "relocat") {
		t.Fatalf("warning must name the shrinker and the shrunk jar, never a relocation; got %v", warnings)
	}
	kept := readDupTestJar(t, jarPath)
	if _, ok := kept["META-INF/lib.kotlin_module"]; ok {
		t.Fatal("stale module is still in the jar")
	}
	if _, ok := kept["META-INF/other.kotlin_module"]; !ok {
		t.Fatal("untouched module was dropped")
	}
}

// A5-L4: the module check for one repackaged AAR must see only
// that AAR's own relocated classes. The A5-L4 shape: this AAR's
// classes in com.example.shared stay put (original_names keeps
// the package), a sibling repackaged AAR's class in the same
// package is in `extra` — passing the union drops this AAR's
// module for a relocation that never happened in this jar, while
// the relocated-only set keeps it. The call site in
// relocateAarClasses must pass the relocated-only set; this test
// pins the contract that set must satisfy.
func TestDropStaleKotlinModulesA5L4SiblingPackage(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "in.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"META-INF/lib.kotlin_module":    []byte("\x00\x00header com.example.shared tail"),
		"com/example/shared/Kept.class": []byte("fake-class-bytes"),
	})
	// Relocated-only: nothing in this jar moved (original_names
	// kept com.example.shared) — the module must survive.
	var warnings []string
	dropped, err := dropStaleKotlinModules(jarPath, map[string]bool{}, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("dropStaleKotlinModules (relocated-only): %v", err)
	}
	if len(dropped) != 0 || len(warnings) != 0 {
		t.Fatalf("relocated-only set must keep the module, dropped=%v warnings=%v", dropped, warnings)
	}
	if _, ok := readDupTestJar(t, jarPath)["META-INF/lib.kotlin_module"]; !ok {
		t.Fatal("module was dropped although nothing in this jar moved")
	}
	// The old union: the sibling AAR's class in the same package
	// would have dropped it — proving the set, not the helper,
	// is what decides the false positive.
	jarPath2 := filepath.Join(dir, "in2.jar")
	writeDupTestJar(t, jarPath2, map[string][]byte{
		"META-INF/lib.kotlin_module":    []byte("\x00\x00header com.example.shared tail"),
		"com/example/shared/Kept.class": []byte("fake-class-bytes"),
	})
	dropped, err = dropStaleKotlinModules(jarPath2, map[string]bool{"com/example/shared/Sibling": true}, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("dropStaleKotlinModules (union): %v", err)
	}
	if len(dropped) != 1 {
		t.Fatalf("the sibling-class union must drop the module (this is the A5-L4 false positive), dropped=%v", dropped)
	}
}

// Guard: a build with no Kotlin and no reflect pays nothing for
// the pre-shrink snapshot.
func TestSnapshotKotlinBeforeShrinkSkipsNonKotlin(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "plain.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"com/example/Plain.class": []byte("fake-class-bytes"),
	})
	bc := &BuildCommand{lgr: services.NewLogger()}
	snap, err := bc.snapshotKotlinBeforeShrink(jarPath)
	if err != nil {
		t.Fatalf("snapshotKotlinBeforeShrink: %v", err)
	}
	if snap != nil {
		t.Fatalf("snapshot must be nil for a non-Kotlin build without reflect, got %+v", snap)
	}
	if err := bc.restoreKotlinModulesAfterShrink(jarPath, snap, "R8"); err != nil {
		t.Fatalf("restore with a nil snapshot must be a no-op: %v", err)
	}
}
