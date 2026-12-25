package commands

import (
	"strings"
	"testing"
)

// The Google Maven Central mirror must be the first public
// repository in the generated Gradle resolver script (bundled and
// custom repos come before it, matching the Maven path), so a
// Central 429 does not stall the
// build: Gradle retries a rate-limited repo with long backoffs before
// falling through, which hung the CI AAR repackaging step for 23+
// minutes (30-minute job timeout). Central stays in the list as the
// fallback.
func TestGradleRepositoriesBlockMirrorFirst(t *testing.T) {
	block := gradleRepositoriesBlock(nil, nil, "")
	mirror := "https://maven-central.storage-download.googleapis.com/maven2"
	if !strings.Contains(block, mirror) {
		t.Fatalf("repositories block must contain the Google Central mirror, got:\n%s", block)
	}
	if !strings.HasPrefix(strings.TrimSpace(block), "maven {") || strings.Index(block, mirror) > strings.Index(block, "mavenCentral") {
		t.Fatalf("Google Central mirror must be the first repository, got:\n%s", block)
	}
	if !strings.Contains(block, "mavenCentral {") {
		t.Fatalf("repositories block must still contain mavenCentral() as fallback, got:\n%s", block)
	}
	if !strings.Contains(block, "google()") {
		t.Fatalf("repositories block must still contain google(), got:\n%s", block)
	}
}

func TestGradleRepositoriesBlockCustomReposBeforePublic(t *testing.T) {
	block := gradleRepositoriesBlock([]string{"https://example.com/maven2"}, nil, "")
	if !strings.Contains(block, `maven { url = "https://example.com/maven2" }`) {
		t.Fatalf("custom repo must be in the block, got:\n%s", block)
	}
	mirrorIdx := strings.Index(block, "storage-download.googleapis.com")
	customIdx := strings.Index(block, "example.com")
	if mirrorIdx < 0 || customIdx < 0 || customIdx > mirrorIdx {
		t.Fatalf("custom repos must come before the public mirror (Maven-path order), got:\n%s", block)
	}
	// mavenLocal is last, deliberately: a fallback, never a shadow.
	if localIdx := strings.Index(block, "mavenLocal()"); localIdx < mirrorIdx {
		t.Fatalf("mavenLocal() must come after the public repos, got:\n%s", block)
	}
}

// A repository URL carrying "$" must reach Gradle verbatim: in a
// Groovy double-quoted string an unescaped "$" starts GString
// interpolation, so the URL would resolve wrong (or fail on an
// undefined variable). Go's %q does not escape "$".
func TestGradleRepositoriesBlockDollarEscaped(t *testing.T) {
	block := gradleRepositoriesBlock([]string{"https://example.com/maven-$ver/repo"}, nil, "")
	if !strings.Contains(block, `maven { url = "https://example.com/maven-\$ver/repo" }`) {
		t.Fatalf("repo URL with $ must be escaped for Groovy, got:\n%s", block)
	}
	if strings.Contains(block, "maven-$ver") {
		t.Fatalf("unescaped $ left in block:\n%s", block)
	}
}

// A group-only exclusion ("com.example") must render as a
// group-only exclude rule: Gradle's group key is optional, and the
// Maven path honours the same entry. The old code required two
// parts and silently dropped it, so the Gradle sync shipped the
// excluded group's artifacts.
func TestGradleExcludeRulesGroupOnly(t *testing.T) {
	rules, err := gradleExcludeRules([]string{"com.example"})
	if err != nil {
		t.Fatalf("gradleExcludeRules(group-only) = error %v", err)
	}
	if !strings.Contains(rules, `exclude group: "com.example"`) {
		t.Fatalf("group-only exclusion must render, got:\n%s", rules)
	}
	rules, err = gradleExcludeRules([]string{"com.example:lib", " com.other : other-lib "})
	if err != nil {
		t.Fatalf("gradleExcludeRules(mixed) = error %v", err)
	}
	if !strings.Contains(rules, `exclude group: "com.example", module: "lib"`) {
		t.Fatalf("group+module exclusion must render, got:\n%s", rules)
	}
	if !strings.Contains(rules, `exclude group: "com.other", module: "other-lib"`) {
		t.Fatalf("whitespace around segments must be trimmed, got:\n%s", rules)
	}
	if strings.Count(rules, "exclude") != 2 {
		t.Fatalf("expected exactly 2 rules, got:\n%s", rules)
	}
	// B6-M1/B6-L3: a versioned entry ("g:a:1.0") and an empty
	// entry ("", "  ") no longer render or skip silently — both
	// fail loudly now (see TestCycle6B_GradleExcludeRulesVersionedAndEmpty).
	for _, bad := range []string{"g:a:1.0", "", "  "} {
		if _, err := gradleExcludeRules([]string{bad}); err == nil {
			t.Fatalf("gradleExcludeRules(%q) succeeded, want a loud error", bad)
		}
	}
}

// The bundled runtime trees are local Maven repositories first
// of all, exactly as the Maven path serves them before any
// remote.
func TestGradleRepositoriesBlockBundledFirst(t *testing.T) {
	block := gradleRepositoriesBlock([]string{"https://example.com/maven2"}, []string{"/opt/aixfy/compilers/xtend-runtime", "/opt/aixfy/compilers/kotlin-runtime"}, "")
	bundledIdx := strings.Index(block, "file:///opt/aixfy/compilers/xtend-runtime")
	kotlinIdx := strings.Index(block, "file:///opt/aixfy/compilers/kotlin-runtime")
	customIdx := strings.Index(block, "example.com")
	if bundledIdx < 0 || kotlinIdx < 0 || customIdx < 0 || bundledIdx > customIdx || kotlinIdx > customIdx {
		t.Fatalf("bundled repos must come first as file:// maven repos, got:\n%s", block)
	}
	if got := fileRepoURL(`C:\Users\Riad\.aixfy\compilers\xtend-runtime`); got != "file:///C:/Users/Riad/.aixfy/compilers/xtend-runtime" {
		t.Fatalf("fileRepoURL(windows) = %q", got)
	}
}

// Google-Maven-only groups must be content-excluded from the
// mirror and Central so play-services/androidx files do not
// 404 twice before google() serves them (phone 2026-12-21).
func TestGradleRepositoriesBlockGoogleOnlyGroupsFiltered(t *testing.T) {
	block := gradleRepositoriesBlock(nil, nil, "")
	if got := strings.Count(block, "excludeGroupByRegex"); got != 10 {
		t.Fatalf("want 5 group exclusions on each of mirror+Central, got %d:\n%s", got, block)
	}
	for _, g := range []string{`androidx`, `com\\.google\\.android\\.(gms|ump|material|play)`} {
		if !strings.Contains(block, g) {
			t.Fatalf("missing exclusion %q:\n%s", g, block)
		}
	}
	if !strings.Contains(block, "google()") {
		t.Fatalf("google() must still serve the filtered groups:\n%s", block)
	}
}
