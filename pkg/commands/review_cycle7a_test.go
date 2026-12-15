package commands

// Review loop 2026-12-04, cycle 7, area A — targeted tests for
// A7-L1, A7-L2 and A7-L4. Each test FAILS on the unfixed code and
// PASSES after the fix (verified with the patch round-trip: apply
// fix, test passes; revert the fix only, test fails; re-apply,
// test passes). A7-L3 is tested in pkg/manifest
// (review_cycle7a_test.go); A7-L1/A7-L2 are additionally proven
// live with JVM runs against the shipped jars (see the fix
// report).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// A7-L1: the shrinker rules must keep the
// kotlinx.serialization.Serializable annotation type itself, not
// just the annotated classes' names — R8 strips the annotation
// off a class when nothing keeps the type, and the post-shrink
// strip then drops the @Metadata the keepnames protected. The
// rule is emitted whenever any @Serializable class is present,
// even when every such class is already covered by the reflect
// -keep rules (those keep the classes, not the annotation type).
func TestGatherProguardRulesSerializableKeepsAnnotationType(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	jarPath := filepath.Join(dir, "merged.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"com/example/Dto.class": minimalAnnotatedClass(t, []string{"Lkotlinx/serialization/Serializable;", "Lkotlin/Metadata;"}, nil, nil),
	})
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, jarPath, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	if strings.Count(joined, "-keep class kotlinx.serialization.Serializable { *; }") != 1 {
		t.Errorf("rules must keep the kotlinx.serialization.Serializable annotation type exactly once;\n got:\n%s", joined)
	}
	if !strings.Contains(joined, "-keepnames class com.example.Dto { *; }") {
		t.Errorf("rules must still keepnames the @Serializable class;\n got:\n%s", joined)
	}

	// Negative: no @Serializable class, no annotation-type rule.
	plainJar := filepath.Join(dir, "plain.jar")
	writeDupTestJar(t, plainJar, map[string][]byte{
		"com/example/Plain.class": minimalClassWithMetadata(t, "", false),
	})
	rules2, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, plainJar, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	if strings.Contains(strings.Join(rules2, "\n"), "kotlinx.serialization.Serializable") {
		t.Errorf("rules must not mention the Serializable type with no @Serializable class;\n got:\n%s", strings.Join(rules2, "\n"))
	}
}

// A7-L1 backstop: a @Serializable class that lost its @Metadata
// must be warned about by name even when it ALSO lost the
// @Serializable marker annotation itself in the shrinker output
// — the old post-shrink re-scan could not see such a class at
// all, so the loss was fully silent. The post jar here carries
// neither annotation (the R8 failure mode).
func TestWarnSerializableLostMetadataWhenMarkerStripped(t *testing.T) {
	dir := t.TempDir()
	dto := minimalAnnotatedClass(t, []string{"Lkotlinx/serialization/Serializable;", "Lkotlin/Metadata;"}, nil, nil)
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
		"com/example/Dto.class": minimalAnnotatedClass(t, []string{}, nil, nil),
	})
	out := captureStdout(t, func() {
		bc.warnIfShrinkerLostKotlinMetadata(postJar, snap, "R8")
	})
	if !strings.Contains(out, "com/example/Dto") || !strings.Contains(out, "@Serializable") {
		t.Errorf("backstop must name the @Serializable class that lost @Metadata even after losing the marker; got:\n%s", out)
	}
	if !strings.Contains(out, "also lost the @Serializable annotation") {
		t.Errorf("backstop must say the class also lost its @Serializable marker; got:\n%s", out)
	}
}

// A7-L1 backstop, negative: a @Serializable class the shrinker
// removed entirely is legitimate tree-shaking, not metadata loss
// — the backstop must stay silent for it, or every build that
// ships an unreferenced @Serializable library class would warn.
func TestWarnSerializableRemovedClassStaysSilent(t *testing.T) {
	dir := t.TempDir()
	dto := minimalAnnotatedClass(t, []string{"Lkotlinx/serialization/Serializable;", "Lkotlin/Metadata;"}, nil, nil)
	preJar := filepath.Join(dir, "pre.jar")
	writeDupTestJar(t, preJar, map[string][]byte{
		"com/example/Dto.class": dto,
	})
	bc := &BuildCommand{lgr: services.NewLogger(), keepKotlin: true}
	snap, err := bc.snapshotKotlinBeforeShrink(preJar)
	if err != nil {
		t.Fatalf("snapshotKotlinBeforeShrink: %v", err)
	}
	postJar := filepath.Join(dir, "post.jar")
	writeDupTestJar(t, postJar, map[string][]byte{
		"com/example/Other.class": minimalAnnotatedClass(t, []string{}, nil, nil),
	})
	out := captureStdout(t, func() {
		bc.warnIfShrinkerLostKotlinMetadata(postJar, snap, "R8")
	})
	if strings.Contains(out, "com/example/Dto") {
		t.Errorf("backstop must stay silent when the @Serializable class was removed entirely; got:\n%s", out)
	}
}

// A7-L2: the A6-M3 scan must only emit -keep rules for classes
// that are actually in the program jar. The reflect jar's
// constant pools reference kotlin/text/StringsKt, but the program
// jar here does not contain it — its rule must not be emitted —
// while kotlin/jvm/internal/Intrinsics, which the program jar
// does contain, still gets its rule.
func TestGatherProguardRulesReflectKeepsOnlyProgramJarClasses(t *testing.T) {
	dir := t.TempDir()
	refsBytes, err := os.ReadFile("testdata/kotlin_refs.class")
	if err != nil {
		t.Fatal(err)
	}
	reflectJar := filepath.Join(dir, "reflect.jar")
	writeDupTestJar(t, reflectJar, map[string][]byte{
		"kotlin/reflect/jvm/internal/Probe.class": refsBytes,
	})
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	jarPath := filepath.Join(dir, "merged.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"com/example/Widget.class":             minimalClassWithMetadata(t, "Lkotlin/Metadata;", false),
		"kotlin/jvm/internal/Intrinsics.class": {},
	})
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc.refOnlyJars = []string{reflectJar}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, jarPath, nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	if !strings.Contains(joined, "-keep class kotlin.jvm.internal.Intrinsics { *; }") {
		t.Errorf("rules must -keep a referenced class that IS in the program jar;\n got:\n%s", joined)
	}
	if strings.Contains(joined, "kotlin.text.StringsKt") {
		t.Errorf("rules must not -keep a referenced class that is NOT in the program jar;\n got:\n%s", joined)
	}
}

// A7-L4: the stale-module drop warnings must no longer describe a
// failure that cannot happen. kotlin-reflect never opens a
// .kotlin_module file, so the warnings must name the readers that
// actually use them (the Kotlin compiler / IDE) instead of
// claiming reflect would resolve declarations to missing classes.
func TestDropStaleKotlinModulesWarningNamesCompilerNotReflect(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "in.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"META-INF/lib.kotlin_module": []byte("\x00\x00header com.example.lib tail"),
	})
	var warnings []string
	if _, err := dropStaleKotlinModulesAfterShrink(jarPath, map[string]bool{"com/example/lib/Foo": true}, "R8", func(msg string) { warnings = append(warnings, msg) }); err != nil {
		t.Fatalf("dropStaleKotlinModulesAfterShrink: %v", err)
	}
	if len(warnings) != 1 {
		t.Fatalf("expected 1 warning, got %v", warnings)
	}
	if strings.Contains(warnings[0], "kotlin-reflect") {
		t.Errorf("stale-module warning must not blame kotlin-reflect; got:\n%s", warnings[0])
	}
	if !strings.Contains(warnings[0], "Kotlin compiler or IDE") {
		t.Errorf("stale-module warning must name the Kotlin compiler/IDE as the reader; got:\n%s", warnings[0])
	}
	// Same for the relocation variant.
	relocJar := filepath.Join(dir, "reloc.jar")
	writeDupTestJar(t, relocJar, map[string][]byte{
		"META-INF/lib.kotlin_module": []byte("\x00\x00header com.example.lib tail"),
	})
	var relocWarnings []string
	if _, err := dropStaleKotlinModules(relocJar, map[string]bool{"com/example/lib/Foo": true}, func(msg string) { relocWarnings = append(relocWarnings, msg) }); err != nil {
		t.Fatalf("dropStaleKotlinModules: %v", err)
	}
	if len(relocWarnings) != 1 || strings.Contains(relocWarnings[0], "kotlin-reflect") || !strings.Contains(relocWarnings[0], "Kotlin compiler or IDE") {
		t.Errorf("relocation stale-module warning must name the Kotlin compiler/IDE, never kotlin-reflect; got %v", relocWarnings)
	}
}
