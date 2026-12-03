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
	// Exactly two publish pushes (source + mirror); the two
	// rollback restore pushes (C5-L8) push a recorded old sha to
	// refs/tags/, not "$VERSION", so they are not counted here.
	if strings.Count(text, `git push "https://github.com/$SOURCE_REPO.git" "$VERSION" --force`) != 1 {
		t.Errorf("release.sh must push the tag to the source repo exactly once, found %d", strings.Count(text, `git push "https://github.com/$SOURCE_REPO.git" "$VERSION" --force`))
	}
	if strings.Count(text, `git push "https://github.com/RiadDeveloper/aixfy-cli.git" "$VERSION" --force`) != 1 {
		t.Errorf("release.sh must push the tag to the mirror repo exactly once, found %d", strings.Count(text, `git push "https://github.com/RiadDeveloper/aixfy-cli.git" "$VERSION" --force`))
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

// TestReleaseShRollbackFetchesOldTag (C6-L5, residual of
// C5-L8): rollback's tag restore pushes the recorded old sha
// from the local clone — but a tag created outside this script
// (e.g. a release created on the mirror through the GitHub web
// UI) points at a commit this clone never fetched, so the
// restore push fails with a missing object and rollback
// reports INCOMPLETE. The script must fetch each pre-existing
// tag's target before anything changes, so the object is local
// when rollback needs it. No live release is published here;
// this guards the script text.
func TestReleaseShRollbackFetchesOldTag(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// The fetch exists for both repos, and only when the tag
	// pre-exists (an empty old sha means the run created the
	// tag, and there is nothing to fetch).
	for _, want := range []string{
		`fetch_old_tag "$SOURCE_REPO" "$SOURCE_TAG_OLD_SHA"`,
		`fetch_old_tag "$MIRROR_REPO" "$MIRROR_TAG_OLD_SHA"`,
		`git fetch "https://github.com/$repo.git" "refs/tags/$VERSION"`,
		`if [ -n "$sha" ]`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release.sh tag-restore fetch (C6-L5) is missing %q", want)
		}
	}
	// The fetch must happen before the first mutation — before
	// any release is created or tag pushed — or it is useless.
	fetch := strings.Index(text, `fetch_old_tag "$SOURCE_REPO"`)
	create := strings.Index(text, "SOURCE_RELEASE_CREATED=true")
	publishPush := strings.Index(text, `git push "https://github.com/$SOURCE_REPO.git" "$VERSION" --force`)
	if fetch < 0 || create < 0 || publishPush < 0 || fetch > create || fetch > publishPush {
		t.Error("release.sh must fetch the pre-run tag targets before the first mutation (C6-L5)")
	}
}

// restore a tag the run re-pointed to its pre-run target —
// "pre-existing → left as-is" was wrong for a tag the run itself
// deleted and re-pushed (in the --replace path) or force-pushed
// over (in the normal path). The old target is recorded with gh
// api before anything changes, and rollback force-pushes that
// sha back; a tag the run created (no pre-run target) is deleted
// instead. No live release is published here; this guards the
// script text.
func TestReleaseShRollbackRestoresMovedTag(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// The pre-run target is recorded for both repos before any
	// mutation (the flag is set next to the other publish state,
	// before the pre-flight checks).
	for _, want := range []string{
		`SOURCE_TAG_OLD_SHA="$(tag_sha "$SOURCE_REPO")"`,
		`MIRROR_TAG_OLD_SHA="$(tag_sha "$MIRROR_REPO")"`,
		`tag_sha() { gh api "repos/$1/git/ref/tags/$VERSION"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release.sh rollback (C5-L8) is missing %q", want)
		}
	}
	// Rollback restores the recorded target on both repos (a
	// force-push of the old sha to refs/tags/), and deletes the
	// tag only when the run created it (no old sha).
	for _, want := range []string{
		`git push "https://github.com/$SOURCE_REPO.git" "$SOURCE_TAG_OLD_SHA:refs/tags/$VERSION" --force`,
		`git push "https://github.com/$MIRROR_REPO.git" "$MIRROR_TAG_OLD_SHA:refs/tags/$VERSION" --force`,
		"restoring tag $VERSION on $SOURCE_REPO to its pre-run target",
		"restoring tag $VERSION on $MIRROR_REPO to its pre-run target",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release.sh rollback (C5-L8) is missing %q", want)
		}
	}
	// The old lie is gone: no branch reports a re-pointed tag as
	// "left as-is", and the pre-existed flag it keyed on is gone.
	// (The phrase survives only in the comments describing the
	// fix itself, not in any rollback message.)
	if strings.Contains(text, "already existed before this run — left as-is") {
		t.Error("release.sh rollback must not leave a re-pointed tag 'as-is' (C5-L8)")
	}
	if strings.Contains(text, "TAG_PREEXISTED") {
		t.Error("release.sh must not key rollback on TAG_PREEXISTED any more — the pre-run target is what rollback restores (C5-L8)")
	}
	// The restore must happen inside rollback_publish (after the
	// release-delete branch, before the --replace note), not
	// somewhere the ERR trap never reaches.
	rbStart := strings.Index(text, "rollback_publish() {")
	restore := strings.Index(text, "$SOURCE_TAG_OLD_SHA:refs/tags/$VERSION")
	replaceNote := strings.Index(text, "SOURCE_RELEASE_DELETED || $MIRROR_RELEASE_DELETED")
	if rbStart < 0 || restore < 0 || restore < rbStart || (replaceNote > 0 && restore > replaceNote) {
		t.Error("release.sh tag restore must live inside rollback_publish (C5-L8)")
	}
}
