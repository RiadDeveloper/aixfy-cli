package commands

// Review loop 2026-12-03, cycle 6, area A — targeted tests for
// A6-M1, A6-M2, A6-M3 and A6-L1. Each test FAILS on the unfixed
// code and PASSES after the fix (verified with the patch
// round-trip: apply fix, test passes; revert the fix only, test
// fails; re-apply, test passes).

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// minimalAnnotatedClass builds a minimal valid class file for
// com/example/Widget carrying the given class-level annotations
// (descriptors, e.g. "Lkotlin/Metadata;") plus the given fields
// and methods ([name, descriptor] pairs, zero attributes each).
// It is the member-bearing counterpart of
// minimalClassWithMetadata in review_cycle5a_test.go.
func minimalAnnotatedClass(t *testing.T, descriptors []string, fields [][2]string, methods [][2]string) []byte {
	t.Helper()
	utf8s := []string{"com/example/Widget", "java/lang/Object", "RuntimeVisibleAnnotations"}
	utf8s = append(utf8s, descriptors...)
	for _, f := range fields {
		utf8s = append(utf8s, f[0], f[1])
	}
	for _, m := range methods {
		utf8s = append(utf8s, m[0], m[1])
	}
	idx := make(map[string]int, len(utf8s))
	for i, s := range utf8s {
		idx[s] = i + 1
	}
	var buf bytes.Buffer
	put16 := func(v int) {
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(v))
		buf.Write(b[:])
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
	put16(len(fields))
	for _, f := range fields {
		put16(0x0012) // private final
		put16(idx[f[0]])
		put16(idx[f[1]])
		put16(0) // attributes
	}
	put16(len(methods))
	for _, m := range methods {
		put16(0x0011) // public final
		put16(idx[m[0]])
		put16(idx[m[1]])
		put16(0) // attributes
	}
	if len(descriptors) == 0 {
		put16(0) // attributes
		return buf.Bytes()
	}
	var body bytes.Buffer
	put16b := func(v int) {
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(v))
		body.Write(b[:])
	}
	put16b(len(descriptors))
	for _, d := range descriptors {
		put16b(idx[d])
		put16b(0) // num_element_value_pairs
	}
	put16(1) // attributes
	put16(3) // attribute_name_index -> RuntimeVisibleAnnotations
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], uint32(len(body.Bytes())))
	buf.Write(lb[:])
	buf.Write(body.Bytes())
	return buf.Bytes()
}

// A6-M1: the merge must admit *.kotlin_builtins files under the
// keepKotlin gate, byte-identical, like .kotlin_module files.
// Without keepKotlin they must stay out, like the modules.
func TestMergeJarEntriesAdmitsKotlinBuiltins(t *testing.T) {
	dir := t.TempDir()
	depJar := filepath.Join(dir, "stdlib.jar")
	writeDupTestJar(t, depJar, map[string][]byte{
		"kotlin/jvm/internal/Intrinsics.class": []byte("fake-class-bytes"),
		"kotlin/kotlin.kotlin_builtins":        []byte("builtins-bytes"),
		"kotlin/ranges/ranges.kotlin_builtins": []byte("ranges-builtins"),
		"META-INF/kotlin-stdlib.kotlin_module": []byte("module-bytes"),
		"other/random.txt":                     []byte("not merged"),
	})
	merge := func(keepKotlin bool) map[string][]byte {
		cfg := config.NewDefaultConfig()
		cfg.MinSDK = 26
		bc := &BuildCommand{lgr: services.NewLogger(), keepKotlin: keepKotlin}
		mergedPath := filepath.Join(dir, "merged.jar")
		mf, err := os.Create(mergedPath)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(mf)
		addedPaths := make(map[string]bool)
		origins := make(map[string]mergedClassOrigin)
		mergeDupTestJar(t, bc, zw, depJar, addedPaths, origins, cfg)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := mf.Close(); err != nil {
			t.Fatal(err)
		}
		return readDupTestJar(t, mergedPath)
	}
	merged := merge(true)
	if got := string(merged["kotlin/kotlin.kotlin_builtins"]); got != "builtins-bytes" {
		t.Fatalf("kotlin/kotlin.kotlin_builtins not merged byte-identical, got %q", got)
	}
	if got := string(merged["kotlin/ranges/ranges.kotlin_builtins"]); got != "ranges-builtins" {
		t.Fatalf("kotlin/ranges/ranges.kotlin_builtins not merged, got %q", got)
	}
	if _, ok := merged["other/random.txt"]; ok {
		t.Fatal("non-class non-Kotlin resource must not merge")
	}
	mergedNoKt := merge(false)
	if _, ok := mergedNoKt["kotlin/kotlin.kotlin_builtins"]; ok {
		t.Fatal("builtins must not merge when keepKotlin is false")
	}
	if _, ok := mergedNoKt["META-INF/kotlin-stdlib.kotlin_module"]; ok {
		t.Fatal("modules must not merge when keepKotlin is false")
	}
}

// A6-M1: the shrinker snapshot/restore must carry the builtins
// files too — restoring only the modules would undo the merge
// fix one step later. A post-shrink jar missing both gets both
// back byte-identical (no classes moved, so no staleness drop).
func TestSnapshotRestoreCarriesKotlinBuiltins(t *testing.T) {
	dir := t.TempDir()
	preJar := filepath.Join(dir, "pre.jar")
	writeDupTestJar(t, preJar, map[string][]byte{
		"com/example/kotlib/Widget.class":      minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"com/example/other/Bar.class":          []byte("fake-class-bytes"),
		"META-INF/main.kotlin_module":          []byte("module-bytes"),
		"kotlin/kotlin.kotlin_builtins":        []byte("builtins-bytes"),
		"kotlin/ranges/ranges.kotlin_builtins": []byte("ranges-builtins"),
	})
	reflectJar := makeTestClassJar(t, "kotlin/reflect/jvm/internal/ReflectionFactory.class")
	bc := &BuildCommand{lgr: services.NewLogger(), keepKotlin: true}
	bc.refOnlyJars = []string{reflectJar}
	snap, err := bc.snapshotKotlinBeforeShrink(preJar)
	if err != nil {
		t.Fatalf("snapshotKotlinBeforeShrink: %v", err)
	}
	if snap == nil || len(snap.builtins) != 2 {
		t.Fatalf("snapshot must carry 2 builtins files, got %+v", snap)
	}
	postJar := filepath.Join(dir, "post.jar")
	writeDupTestJar(t, postJar, map[string][]byte{
		"com/example/kotlib/Widget.class": []byte("fake-class-bytes"),
		"com/example/other/Bar.class":     []byte("fake-class-bytes"),
	})
	if err := bc.restoreKotlinModulesAfterShrink(postJar, snap, "R8"); err != nil {
		t.Fatalf("restoreKotlinModulesAfterShrink: %v", err)
	}
	kept := readDupTestJar(t, postJar)
	if got := string(kept["kotlin/kotlin.kotlin_builtins"]); got != "builtins-bytes" {
		t.Fatalf("builtins not restored byte-identical, got %q", got)
	}
	if got := string(kept["kotlin/ranges/ranges.kotlin_builtins"]); got != "ranges-builtins" {
		t.Fatalf("ranges builtins not restored, got %q", got)
	}
	if got := string(kept["META-INF/main.kotlin_module"]); got != "module-bytes" {
		t.Fatalf("module not restored byte-identical, got %q", got)
	}
}

// A6-M3: the stdlib classes kotlin-reflect references must be
// found by scanning the reflect jar's constant pools, and the
// shrinker rules must -keep them whole (class, name and members)
// — a library jar does not do it (R8 keeps nothing from
// --classpath references, ProGuard renames what it keeps).
func TestGatherProguardRulesKeepsStdlibClassesReferencedByReflect(t *testing.T) {
	dir := t.TempDir()
	// A real Kotlin class (testdata/kotlin_refs.class) as the
	// reflect jar's contents: its constant pool references
	// kotlin/jvm/internal/Intrinsics and kotlin/text/StringsKt.
	// The entry name makes the jar count as kotlin-reflect.
	refsBytes, err := os.ReadFile("testdata/kotlin_refs.class")
	if err != nil {
		t.Fatal(err)
	}
	reflectJar := filepath.Join(dir, "reflect.jar")
	writeDupTestJar(t, reflectJar, map[string][]byte{
		"kotlin/reflect/jvm/internal/Probe.class": refsBytes,
	})
	referenced, err := jarReferencedKotlinClasses(reflectJar)
	if err != nil {
		t.Fatalf("jarReferencedKotlinClasses: %v", err)
	}
	for _, want := range []string{"kotlin/jvm/internal/Intrinsics", "kotlin/text/StringsKt"} {
		found := false
		for _, got := range referenced {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("jarReferencedKotlinClasses = %v, missing %s", referenced, want)
		}
	}
	if _, err := jarReferencedKotlinClasses(filepath.Join(dir, "missing.jar")); err == nil {
		t.Fatal("jarReferencedKotlinClasses on a missing jar must fail")
	}

	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	jarPath := filepath.Join(dir, "merged.jar")
	// The program jar must actually contain the referenced
	// stdlib classes (A7-L2: the A6-M3 rules are intersected
	// with the program jar, so a referenced class that is not
	// in it gets no rule).
	writeDupTestJar(t, jarPath, map[string][]byte{
		"com/example/Widget.class":             minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"kotlin/jvm/internal/Intrinsics.class": {},
		"kotlin/text/StringsKt.class":          {},
	})
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc.refOnlyJars = []string{reflectJar}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, jarPath, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	for _, want := range []string{"kotlin/jvm/internal/Intrinsics", "kotlin/text/StringsKt"} {
		if !strings.Contains(joined, "-keep class "+strings.ReplaceAll(want, "/", ".")+" { *; }") {
			t.Errorf("rules must -keep stdlib class %s referenced by the reflect jar;\n got:\n%s", want, joined)
		}
	}
	// kotlin/Metadata is already fully kept by its own rule —
	// the scan must not emit a second one.
	if strings.Count(joined, "-keep class kotlin.Metadata { *; }") != 1 {
		t.Errorf("kotlin.Metadata must be kept exactly once;\n got:\n%s", joined)
	}

	// Negative: no reflect jar, no stdlib keeps at all.
	bc2 := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	rules2, err := bc2.gatherProguardRules(&config.Config{CollectRules: false}, jarPath, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	if strings.Contains(strings.Join(rules2, "\n"), "-keep class kotlin.jvm.internal.Intrinsics") {
		t.Errorf("rules must not keep reflect's stdlib classes with no reflect present;\n got:\n%s", strings.Join(rules2, "\n"))
	}
}

// A6-M2: with kotlin-reflect present, non-stdlib @Metadata classes
// get -keep (members alive, not just names), while the stdlib's
// own kotlin/* classes keep -keepnames — -keep on all 994 stdlib
// classes would keep the whole stdlib alive and defeat shrinking.
func TestGatherProguardRulesKeepMembersWhenReflectPresent(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	jarPath := filepath.Join(dir, "merged.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"com/example/Widget.class": minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"kotlin/Result.class":      minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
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
		t.Errorf("non-stdlib @Metadata class must get -keep so its members survive;\n got:\n%s", joined)
	}
	if strings.Contains(joined, "-keepnames class com.example.Widget") {
		t.Errorf("non-stdlib @Metadata class must not get -keepnames (members would be ghosted);\n got:\n%s", joined)
	}
	if !strings.Contains(joined, "-keepnames class kotlin.Result { *; }") {
		t.Errorf("stdlib @Metadata class must keep -keepnames;\n got:\n%s", joined)
	}
	if strings.Contains(joined, "-keep class kotlin.Result") {
		t.Errorf("stdlib @Metadata class must not get -keep (whole stdlib would survive);\n got:\n%s", joined)
	}
	// A6-M2 (ProGuard half): AnnotationDefault must be kept
	// whenever reflect ships, or a @Metadata instance omitting
	// pn throws IncompleteAnnotationException through the proxy.
	if !strings.Contains(joined, "-keepattributes AnnotationDefault") {
		t.Errorf("rules must keep AnnotationDefault when reflect ships;\n got:\n%s", joined)
	}
	if strings.Contains(joined, "-keepnames class com.example.Plain") || strings.Contains(joined, "-keep class com.example.Plain") {
		t.Errorf("plain class must get no Kotlin keep rule;\n got:\n%s", joined)
	}
}

// A6-M2 backstop: a non-stdlib @Metadata class that still carries
// @Metadata after shrinking but lost members must be warned about
// by name — the class-level check alone cannot see ghost members.
func TestWarnGhostMembersNamesLostMembers(t *testing.T) {
	dir := t.TempDir()
	widget := minimalAnnotatedClass(t, []string{"Lkotlin/Metadata;"},
		[][2]string{{"name", "Ljava/lang/String;"}, {"count", "I"}},
		[][2]string{{"getName", "()Ljava/lang/String;"}, {"getCount", "()I"}, {"setCount", "(I)V"}, {"label", "()Ljava/lang/String;"}})
	preJar := filepath.Join(dir, "pre.jar")
	writeDupTestJar(t, preJar, map[string][]byte{
		"com/example/Widget.class": widget,
	})
	reflectJar := makeTestClassJar(t, "kotlin/reflect/jvm/internal/ReflectionFactory.class")
	bc := &BuildCommand{lgr: services.NewLogger(), keepKotlin: true}
	bc.refOnlyJars = []string{reflectJar}
	snap, err := bc.snapshotKotlinBeforeShrink(preJar)
	if err != nil {
		t.Fatalf("snapshotKotlinBeforeShrink: %v", err)
	}
	if snap == nil || len(snap.metadataMembers["com/example/Widget"]) != 6 {
		t.Fatalf("snapshot must record 6 members for Widget, got %+v", snap.metadataMembers)
	}
	// Post-shrink: Widget keeps @Metadata but lost its accessors
	// (the R8 shape) — only <init>-less label() survives.
	postJar := filepath.Join(dir, "post.jar")
	writeDupTestJar(t, postJar, map[string][]byte{
		"com/example/Widget.class": minimalAnnotatedClass(t, []string{"Lkotlin/Metadata;"},
			[][2]string{{"name", "Ljava/lang/String;"}, {"count", "I"}},
			[][2]string{{"label", "()Ljava/lang/String;"}}),
	})
	out := captureStdout(t, func() {
		bc.warnIfShrinkerLostKotlinMetadata(postJar, snap, "R8")
	})
	for _, ghost := range []string{"com/example/Widget.getName", "com/example/Widget.getCount", "com/example/Widget.setCount"} {
		if !strings.Contains(out, ghost) {
			t.Errorf("backstop must name ghost member %s; got:\n%s", ghost, out)
		}
	}
	// Negative: nothing lost, no warning.
	intactJar := filepath.Join(dir, "intact.jar")
	writeDupTestJar(t, intactJar, map[string][]byte{
		"com/example/Widget.class": widget,
	})
	out = captureStdout(t, func() {
		bc.warnIfShrinkerLostKotlinMetadata(intactJar, snap, "R8")
	})
	if strings.Contains(out, "dropped member") {
		t.Errorf("backstop must stay silent when no member is lost; got:\n%s", out)
	}
}

// A6-L1: @Serializable classes get keepnames protection whether
// or not kotlin-reflect ships — the strip exempts them, so the
// shrinker must not rename them and drop the annotation.
func TestGatherProguardRulesSerializableWithoutReflect(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	jarPath := filepath.Join(dir, "merged.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"com/example/Dto.class":   minimalClassWithMetadata(t, "Lkotlinx/serialization/Serializable;", false),
		"com/example/Plain.class": minimalClassWithMetadata(t, "", false),
	})
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, jarPath, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	if !strings.Contains(joined, "-keepnames class com.example.Dto { *; }") {
		t.Errorf("@Serializable class must get keepnames without reflect;\n got:\n%s", joined)
	}
	if strings.Contains(joined, "com.example.Plain") {
		t.Errorf("plain class must get no Kotlin keep rule;\n got:\n%s", joined)
	}
}

// A6-L1 backstop: a @Serializable class that went in with
// @Metadata and comes out without it must be warned about by
// name, reflect or not.
func TestWarnSerializableLostMetadata(t *testing.T) {
	dir := t.TempDir()
	dto := minimalAnnotatedClass(t, []string{"Lkotlinx/serialization/Serializable;", "Lkotlin/Metadata;"},
		nil, nil)
	preJar := filepath.Join(dir, "pre.jar")
	writeDupTestJar(t, preJar, map[string][]byte{
		"com/example/Dto.class": dto,
	})
	bc := &BuildCommand{lgr: services.NewLogger(), keepKotlin: true}
	snap, err := bc.snapshotKotlinBeforeShrink(preJar)
	if err != nil {
		t.Fatalf("snapshotKotlinBeforeShrink: %v", err)
	}
	if snap == nil || snap.serializableMetadata != 1 {
		t.Fatalf("snapshot must record 1 @Serializable class with @Metadata, got %+v", snap)
	}
	postJar := filepath.Join(dir, "post.jar")
	writeDupTestJar(t, postJar, map[string][]byte{
		"com/example/Dto.class": minimalAnnotatedClass(t, []string{"Lkotlinx/serialization/Serializable;"},
			nil, nil),
	})
	out := captureStdout(t, func() {
		bc.warnIfShrinkerLostKotlinMetadata(postJar, snap, "R8")
	})
	if !strings.Contains(out, "com/example/Dto") || !strings.Contains(out, "@Serializable") {
		t.Errorf("backstop must name the @Serializable class that lost @Metadata; got:\n%s", out)
	}
}

// classMemberNames: fields and methods are listed, constructors
// included, and a class that cannot be parsed reports ok=false.
func TestClassMemberNames(t *testing.T) {
	widget := minimalAnnotatedClass(t, []string{"Lkotlin/Metadata;"},
		[][2]string{{"name", "Ljava/lang/String;"}},
		[][2]string{{"getName", "()Ljava/lang/String;"}, {"label", "()Ljava/lang/String;"}})
	members, ok := classMemberNames(widget)
	if !ok {
		t.Fatal("classMemberNames failed on a valid class")
	}
	want := map[string]bool{"name": true, "getName": true, "label": true}
	if len(members) != len(want) {
		t.Fatalf("classMemberNames = %v, want %v", members, want)
	}
	for _, m := range members {
		if !want[m] {
			t.Errorf("unexpected member %q in %v", m, members)
		}
	}
	if _, ok := classMemberNames([]byte("not a class file")); ok {
		t.Error("classMemberNames must fail on malformed input")
	}
	if _, ok := classMemberNames(nil); ok {
		t.Error("classMemberNames must fail on nil input")
	}
}

// classHasAnnotationDefault: the constant pool naming the
// attribute counts, a class that merely mentions the string
// elsewhere does not — the helper only reads the pool.
func TestClassHasAnnotationDefault(t *testing.T) {
	withAttr := minimalClass(t, []string{"AnnotationDefault", "java/lang/Object", "Test"}, []int{2}, 4, 4)
	if !classHasAnnotationDefault(withAttr) {
		t.Error("class whose constant pool names AnnotationDefault not detected")
	}
	withoutAttr := minimalClass(t, []string{"java/lang/Object", "Test"}, []int{1}, 3, 3)
	if classHasAnnotationDefault(withoutAttr) {
		t.Error("class with no AnnotationDefault falsely detected")
	}
	if classHasAnnotationDefault([]byte("not a class file")) {
		t.Error("malformed input falsely detected")
	}
}

// classHasSerializable: only the class-level @Serializable
// annotation counts.
func TestClassHasSerializable(t *testing.T) {
	if !classHasSerializable(minimalClassWithMetadata(t, "Lkotlinx/serialization/Serializable;", false)) {
		t.Error("class with class-level @Serializable not detected")
	}
	if classHasSerializable(minimalClassWithMetadata(t, "Lkotlin/Metadata;", false)) {
		t.Error("class with only @Metadata falsely detected as @Serializable")
	}
	if classHasSerializable(minimalClassWithMetadata(t, "", false)) {
		t.Error("class with no annotations falsely detected as @Serializable")
	}
}
