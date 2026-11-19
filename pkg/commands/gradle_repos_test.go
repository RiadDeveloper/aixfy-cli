package commands

import (
	"strings"
	"testing"
)

// The Google Maven Central mirror must be the first repository in the
// generated Gradle resolver script, so a Central 429 does not stall the
// build: Gradle retries a rate-limited repo with long backoffs before
// falling through, which hung the CI AAR repackaging step for 23+
// minutes (30-minute job timeout). Central stays in the list as the
// fallback.
func TestGradleRepositoriesBlockMirrorFirst(t *testing.T) {
	block := gradleRepositoriesBlock(nil)
	mirror := `maven { url = "https://maven-central.storage-download.googleapis.com/maven2" }`
	if !strings.Contains(block, mirror) {
		t.Fatalf("repositories block must contain the Google Central mirror, got:\n%s", block)
	}
	if !strings.HasPrefix(strings.TrimSpace(block), mirror) {
		t.Fatalf("Google Central mirror must be the first repository, got:\n%s", block)
	}
	if !strings.Contains(block, "mavenCentral()") {
		t.Fatalf("repositories block must still contain mavenCentral() as fallback, got:\n%s", block)
	}
	if !strings.Contains(block, "google()") {
		t.Fatalf("repositories block must still contain google(), got:\n%s", block)
	}
}

func TestGradleRepositoriesBlockCustomReposLast(t *testing.T) {
	block := gradleRepositoriesBlock([]string{"https://example.com/maven2"})
	if !strings.Contains(block, `maven { url = "https://example.com/maven2" }`) {
		t.Fatalf("custom repo must be in the block, got:\n%s", block)
	}
	mirrorIdx := strings.Index(block, "storage-download.googleapis.com")
	customIdx := strings.Index(block, "example.com")
	if mirrorIdx < 0 || customIdx < 0 || mirrorIdx > customIdx {
		t.Fatalf("mirror must come before custom repos, got:\n%s", block)
	}
}
