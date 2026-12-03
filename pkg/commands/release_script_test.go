package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReleaseShUsesExplicitRepos (C3-L7): release.sh must publish
// through the explicit SOURCE_REPO / MIRROR_REPO variables, never
// through `origin` or a bare `gh` call — a clone whose origin is a
// fork would otherwise split-brain publish (tag + source release
// on the fork, mirror release on the canonical mirror), and the
// ERR-trap rollback deletes releases by --repo on the canonical
// repos, where nothing was created. No live release is published
// here; this guards the script text.
func TestReleaseShUsesExplicitRepos(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	if strings.Contains(text, "git push origin") {
		t.Error("release.sh must not push the tag to `origin` — push it to the explicit source repo URL (C3-L7)")
	}
	if !strings.Contains(text, `git push "https://github.com/$SOURCE_REPO.git" "$VERSION" --force`) {
		t.Error("release.sh must push the tag to the explicit source repo URL (C3-L7)")
	}
	if strings.Contains(text, "git push") && strings.Count(text, "git push") != 2 {
		t.Errorf("release.sh has %d git push calls, want exactly 2 (source + mirror)", strings.Count(text, "git push"))
	}

	// The source `gh release create` (the one before
	// SOURCE_RELEASE_CREATED) must carry --repo "$SOURCE_REPO".
	srcEnd := strings.Index(text, "SOURCE_RELEASE_CREATED=true")
	if srcEnd < 0 {
		t.Fatal("release.sh has no SOURCE_RELEASE_CREATED=true")
	}
	srcCreate := strings.LastIndex(text[:srcEnd], "gh release create")
	if srcCreate < 0 {
		t.Fatal("release.sh has no source gh release create")
	}
	if !strings.Contains(text[srcCreate:srcEnd], `--repo "$SOURCE_REPO"`) {
		t.Error("release.sh source gh release create must pass --repo \"$SOURCE_REPO\" (C3-L7)")
	}
	// The mirror create keeps its explicit --repo "$MIRROR_REPO".
	mirrorEnd := strings.Index(text, "MIRROR_RELEASE_CREATED=true")
	if mirrorEnd < 0 {
		t.Fatal("release.sh has no MIRROR_RELEASE_CREATED=true")
	}
	mirrorCreate := strings.LastIndex(text[:mirrorEnd], "gh release create")
	if mirrorCreate < 0 {
		t.Fatal("release.sh has no mirror gh release create")
	}
	if !strings.Contains(text[mirrorCreate:mirrorEnd], `--repo "$MIRROR_REPO"`) {
		t.Error("release.sh mirror gh release create must keep --repo \"$MIRROR_REPO\"")
	}
	// No bare release view either: the final "Done:" line used to
	// resolve the repo from the cwd remote.
	if strings.Contains(text, `gh release view "$VERSION" --json`) {
		t.Error("release.sh must not view the release without --repo — the Done line must name $SOURCE_REPO (C3-L7)")
	}
	if !strings.Contains(text, `gh release view "$VERSION" --repo "$SOURCE_REPO"`) {
		t.Error("release.sh Done line must view the release on $SOURCE_REPO (C3-L7)")
	}
}
