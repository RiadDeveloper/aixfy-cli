package commands

import "testing"

// mergeSkippedClassEntry: only error_prone_annotations' Modifier
// enum — the one class the old bundled R8 3.3.75 NPE-crashed on
// (drop kept as a safety net after the 8.13.25 upgrade — see
// mergeSkippedClassEntry). The rest of that jar (and every other
// jar) merges, because R8 needs the annotation classes a kept
// Guava class references.
func TestMergeSkippedClassEntry(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"com/google/errorprone/annotations/Modifier.class", true},
		{"com/google/errorprone/annotations/CanIgnoreReturnValue.class", false},
		{"com/google/errorprone/annotations/RequiredModifiers.class", false},
		{"com/google/common/base/Preconditions.class", false},
		{"com/google/common/hash/Hashing$Crc32cMethodHandles.class", false},
		{"META-INF/versions/9/com/google/errorprone/annotations/Modifier.class", false},
	}
	for _, c := range cases {
		if got := mergeSkippedClassEntry(c.name); got != c.want {
			t.Errorf("mergeSkippedClassEntry(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIsKotlinStdlibProvided(t *testing.T) {
	// Regression: the Kotlin stdlib must never be filtered out of
	// the merged jar. It sits in the provided set only as a compile
	// classpath — MIT ships no kotlin — so filtering it silently
	// dropped OneSignal's 900 stdlib classes (105 KB) and would
	// crash the extension at runtime with NoClassDefFoundError.
	cases := []struct {
		coord string
		want  bool
	}{
		{"org.jetbrains.kotlin:kotlin-stdlib:2.4.21", true},
		{"org.jetbrains.kotlin:kotlin-stdlib:1.9.24", true},
		{"org.jetbrains.kotlin:kotlin-stdlib-jdk8:1.9.24", true},
		{"org.jetbrains.kotlin:kotlin-stdlib-jdk7:1.9.24", true},
		{"org.jetbrains:annotations:13.0", true},
		{"org.jetbrains.kotlin:kotlin-reflect:2.4.21", false},
		{"org.jetbrains.kotlin:kotlin-compiler-embeddable:2.4.21", false},
		{"com.google.code.gson:gson:2.10.1", false},
		{"annotations.jar", false},
		{"AndroidRuntime.jar", false},
		{"", false},
	}
	for _, c := range cases {
		if got := isKotlinStdlibProvided(c.coord); got != c.want {
			t.Errorf("isKotlinStdlibProvided(%q) = %v, want %v", c.coord, got, c.want)
		}
	}
}
