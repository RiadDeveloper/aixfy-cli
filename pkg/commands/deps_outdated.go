package commands

import (
	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/fatih/color"
)

// ==========================================
// `aixfy deps outdated` (round 6)
// ==========================================
//
// Checks every Maven dependency in aixfy.yml against the configured
// repositories (custom + Maven Central + Google Maven) and reports which
// ones have a newer stable release. With --update it rewrites aixfy.yml
// with the latest versions and syncs, so one command updates everything.

type outdatedEntry struct {
	coord    string // full coordinate as written in aixfy.yml
	group    string
	artifact string
	current  string
	latest   string
	note     string // why it was skipped, if it was
	section  string // aixfy.yml section the coordinate came from
}

// unstableSegmentRe matches one whole version segment (between '.' or
// '-'). The old unanchored regex called e.g. "1.0-devtools" or a
// version containing "dev" anywhere unstable; anchoring to segments
// keeps that to real pre-release markers. Digit affixes are allowed
// around the marker, so a separator-less "1.0alpha1" (one segment,
// "0alpha1") counts as a pre-release too — while "devtools" still
// does not, because the marker must be followed only by digits.
// Single-letter "a1"/"b1" are pre-releases as well: Maven expands a
// lone "a"/"b" followed by a digit to alpha/beta (see
// resolver.NewStringItem), so "1.0-a1" is an alpha, not a stable
// release — but a bare "a"/"b" with no digit is an unknown qualifier
// that Maven sorts AFTER a release, so the digit is required here.
var unstableSegmentRe = regexp.MustCompile(`(?i)^[0-9]*(snapshot|alpha|beta|rc[0-9]*|cr[0-9]*|m[0-9]+|a[0-9]+|b[0-9]+|milestone|preview|dev|nightly)[0-9]*$`)

// isSnapshotVersion reports whether v is a snapshot version, in
// either spelling: "1.0-SNAPSHOT" or "1.0.SNAPSHOT".
func isSnapshotVersion(v string) bool {
	lower := strings.ToLower(v)
	return strings.HasSuffix(lower, "-snapshot") || strings.HasSuffix(lower, ".snapshot")
}

// versionsNote classifies a ListVersions outcome for the outdated
// report: an error means the repository could not be reached, while
// an empty list with no error means the artifact simply is not
// there. The two used to share one note ("could not reach the
// repository"), which blamed the network for a missing artifact.
func versionsNote(versions []resolver.MavenVersion, err error) string {
	if err != nil {
		return "could not reach the repository — not checked"
	}
	if len(versions) == 0 {
		return "not found in the repository — not checked"
	}
	return ""
}

func isStableVersion(v string) bool {
	for _, seg := range strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' || r == '_' }) {
		if unstableSegmentRe.MatchString(seg) {
			return false
		}
	}
	return true
}

// checkOutdated asks the repositories for the newest stable version of
// each coordinate. Coordinates it cannot check (local files, version
// ranges, snapshots) come back with a note instead of a latest version.
func (dc *DepsCommand) checkOutdated(res *resolver.ArtifactResolver, coords []string) []outdatedEntry {
	var out []outdatedEntry
	for _, coord := range coords {
		coord = strings.TrimSpace(coord)
		if coord == "" {
			continue
		}
		entry := outdatedEntry{coord: coord}
		// Local files are not Maven artifacts.
		if services.HasExtFold(coord, ".jar") || services.HasExtFold(coord, ".aar") {
			entry.note = "local file — not checked"
			out = append(out, entry)
			continue
		}
		parsed, err := resolver.ParseArtifactCoordinate(coord)
		if err != nil {
			entry.note = "not a Maven coordinate — not checked"
			out = append(out, entry)
			continue
		}
		// Version ranges resolve dynamically already; there is no
		// single "current" version to compare against.
		if strings.ContainsAny(parsed.Version, "[(),") {
			entry.note = "version range — resolves dynamically, not checked"
			out = append(out, entry)
			continue
		}
		if isSnapshotVersion(parsed.Version) {
			entry.note = "snapshot — not checked"
			out = append(out, entry)
			continue
		}
		entry.group, entry.artifact, entry.current = parsed.GroupID, parsed.ArtifactID, parsed.Version

		versions, err := res.ListVersions(parsed.GroupID, parsed.ArtifactID)
		if note := versionsNote(versions, err); note != "" {
			entry.note = note
			out = append(out, entry)
			continue
		}
		current := resolver.ParseMavenVersion(parsed.Version)
		var latest *resolver.MavenVersion
		for i := range versions {
			v := versions[i]
			if !isStableVersion(v.Original) {
				continue
			}
			if v.LessThan(current) || v.Canonical == current.Canonical {
				continue
			}
			if latest == nil || latest.LessThan(v) {
				c := v
				latest = &c
			}
		}
		if latest != nil {
			entry.latest = latest.Original
		}
		out = append(out, entry)
	}
	return out
}

// RunOutdated lists dependencies with newer stable versions. With update
// it rewrites aixfy.yml with the latest versions and syncs.
func (dc *DepsCommand) RunOutdated(update bool) int {
	cfg, err := config.LoadConfig(dc.fs.ConfigFile())
	if err != nil {
		dc.lgr.Err(fmt.Sprintf("Failed to load the config file aixfy.yml: %v", err))
		return 1
	}
	// B2-L1/B3-L2: the build lock is only needed for the --update
	// tail (the aixfy.yml rewrite + the inner sync). The listing
	// phase below is read-only — ListVersions does no store writes
	// and the box index it reads is written atomically (temp +
	// rename) — so taking the lock up front held it across
	// minutes of network calls and failed every concurrent build
	// for a read-only report. Without --update this command takes
	// no lock at all; with it, the lock is taken just before the
	// rewrite below, and the inner sync is told it is already
	// held (LockHeld) so it does not take it again.
	res := resolver.NewArtifactResolver(cfg.Repositories)
	wireResolverWarn(res, dc.lgr)
	defer res.CloseHttpConn()

	sections := []struct {
		title  string
		coords []string
	}{
		{"dependencies", cfg.Dependencies},
		{"provided_dependencies", cfg.ProvidedDependencies},
		{"compile_time", cfg.CompileTime},
		{"shared_deps", cfg.SharedDeps},
		// The override section was never checked: an override
		// pinning an old version was never reported as outdated,
		// even though it decides the version that actually ships.
		{"override", cfg.Override},
	}

	var toUpdate []outdatedEntry
	outdatedCount, checkedCount, listedCount := 0, 0, 0
	skippedReasons := make(map[string]int)
	for _, section := range sections {
		if len(section.coords) == 0 {
			continue
		}
		dc.lgr.Log(color.New(color.FgCyan, color.Bold).Sprint(section.title))
		for _, e := range dc.checkOutdated(res, section.coords) {
			listedCount++
			switch {
			case e.note != "":
				skippedReasons[e.note]++
				dc.lgr.Log(fmt.Sprintf("  %s  (%s)", e.coord, e.note))
			case e.latest != "":
				checkedCount++
				outdatedCount++
				dc.lgr.Log(fmt.Sprintf("  %s:%s  %s  →  %s", e.group, e.artifact, e.current, color.GreenString(e.latest)))
				e.section = section.title
				toUpdate = append(toUpdate, e)
			default:
				checkedCount++
				dc.lgr.Log(fmt.Sprintf("  %s:%s  %s  (up to date)", e.group, e.artifact, e.current))
			}
		}
	}

	if listedCount == 0 {
		dc.lgr.Log("No Maven dependencies to check.")
		return 0
	}
	if checkedCount == 0 {
		// Dependencies exist but every one was skipped (local
		// file, range, snapshot, unreachable repo) — say so
		// instead of claiming there was nothing to check.
		var reasons []string
		for note, n := range skippedReasons {
			reasons = append(reasons, fmt.Sprintf("%s (%d)", note, n))
		}
		sort.Strings(reasons)
		dc.lgr.Log(fmt.Sprintf("%d dependencies present, all skipped: %s.", listedCount, strings.Join(reasons, ", ")))
		return 0
	}
	if outdatedCount == 0 {
		dc.lgr.Info("All dependencies are up to date.")
		return 0
	}
	dc.lgr.Log(fmt.Sprintf("%d of %d dependencies have a newer version.", outdatedCount, checkedCount))

	if !update {
		dc.lgr.Log("Run `aixfy deps outdated --update` to update them.")
		return 0
	}

	// B3-L2: take the build lock here, just before the rewrite —
	// the rewrite and the sync below race a concurrent build at
	// the file level, while the listing phase above needed no
	// exclusion at all.
	unlock, err := acquireBuildLock(dc.fs)
	if err != nil {
		dc.lgr.Err(err.Error())
		return 1
	}
	defer unlock()

	// Rewrite aixfy.yml in place, one list item at a time: replace the
	// old coordinate only on the line inside its own section
	// (dependencies: / provided_dependencies:) that actually lists
	// it. A whole-file ReplaceAll also rewrote comments mentioning
	// the coordinate and could update the same coordinate twice.
	raw, err := os.ReadFile(dc.fs.ConfigFile())
	if err != nil {
		dc.lgr.Err(fmt.Sprintf("Could not read aixfy.yml: %v", err))
		return 1
	}
	lines := strings.Split(string(raw), "\n")
	for _, e := range toUpdate {
		parsed, err := resolver.ParseArtifactCoordinate(e.coord)
		if err != nil {
			continue
		}
		newCoord := updatedCoordinate(parsed, e.latest)
		if !updateCoordLine(lines, e.section, e.coord, newCoord) {
			dc.lgr.Warn(fmt.Sprintf("Could not find %s in aixfy.yml — skipped.", e.coord))
			continue
		}
		dc.lgr.Log(fmt.Sprintf("Updated %s:%s to %s.", e.group, e.artifact, e.latest))
	}
	// B3-L3: write through replaceFileAtomic (temp + rename +
	// fsync), not truncate-in-place WriteFile — a crash mid-write
	// used to leave a torn aixfy.yml that no longer parses, and
	// the FIMP-8 restore below only covers a sync failure after
	// a successful write. The atomic write also preserves the
	// file's existing mode instead of forcing 0644.
	if err := replaceFileAtomic(dc.fs.ConfigFile(), []byte(strings.Join(lines, "\n"))); err != nil {
		dc.lgr.Err(fmt.Sprintf("Could not write aixfy.yml: %v", err))
		return 1
	}

	// Download the new versions. If the sync fails, the yml must
	// not be left listing versions the cache does not hold (FIMP-8):
	// restore the original bytes, so the next sync starts from the
	// versions that actually resolved. The user re-runs --update
	// once the sync works. The sync runs under the lock this
	// command already holds (B2-L1: LockHeld).
	if rc := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{LockHeld: true}); rc != 0 {
		if err := replaceFileAtomic(dc.fs.ConfigFile(), raw); err != nil {
			dc.lgr.Err(fmt.Sprintf("Sync failed and aixfy.yml could not be restored to its previous dependency versions: %v — re-run `aixfy deps outdated --update` after fixing the sync", err))
		} else {
			dc.lgr.Warn("Sync failed — aixfy.yml was restored to its previous dependency versions.")
		}
		return rc
	}
	return 0
}

// updatedCoordinate rebuilds a parsed coordinate with a new version,
// keeping the packaging and classifier segments so the result
// re-parses to the same artifact. The packaging segment must stay
// whenever a classifier is present — even when it is "jar": dropping
// it turns "g:a:jar:tests:1.0" into "g:a:tests:2.0", which re-parses
// with "tests" as the packaging instead of the classifier.
func updatedCoordinate(parsed resolver.ArtifactCoordinate, latest string) string {
	newCoord := parsed.GroupID + ":" + parsed.ArtifactID
	if parsed.Packaging != "" && (parsed.Packaging != "jar" || parsed.Classifier != "") {
		newCoord += ":" + parsed.Packaging
	}
	if parsed.Classifier != "" {
		newCoord += ":" + parsed.Classifier
	}
	newCoord += ":" + latest
	return newCoord
}

// updateCoordLine replaces oldCoord with newCoord on every
// list-item line that carries it inside the given top-level section
// (a "- ..." line, quoted or not, or a flow-style "[...]" list),
// and reports whether it replaced anything. Comment lines are never
// touched, lines in other sections are never touched, and oldCoord
// must match as a whole token: a line holding "com.example:foo:1.0.0.1"
// is not a match for "com.example:foo:1.0.0" (replacing there used to
// corrupt the version into "com.example:foo:2.0.0.1"). B7-L5: every
// occurrence is rewritten, not just the first — a duplicated
// coordinate (copy-paste) used to come back half-updated, and the
// next `deps outdated` run re-reported it as still outdated.
func updateCoordLine(lines []string, section, oldCoord, newCoord string) bool {
	// Replacing a coordinate with itself would loop forever in
	// the per-line replace loop below (replaceCoordToken keeps
	// finding the same whole token); the caller only updates to a
	// newer version, but refuse the no-op outright.
	if oldCoord == newCoord {
		return false
	}
	replaced := false
	replaceAll := func(line *string) {
		for replaceCoordToken(line, oldCoord, newCoord) {
			replaced = true
		}
	}
	currentSection := ""
	inFlowList := false
	for i, line := range lines {
		// A top-level "name:" line (no leading whitespace) opens a
		// new section; indented keys belong to the current one.
		if len(line) > 0 && line[0] != ' ' && line[0] != '\t' && line[0] != '#' {
			if idx := strings.Index(line, ":"); idx > 0 {
				name := strings.TrimSpace(line[:idx])
				rest := strings.TrimSpace(line[idx+1:])
				if rest == "" || strings.HasPrefix(rest, "#") {
					currentSection = name
					inFlowList = false
				} else if name == section && strings.HasPrefix(rest, "[") {
					// Flow-style list on the section's own line:
					// `dependencies: [com.example:foo:1.0, ...]`.
					// It used to be skipped with a warning.
					currentSection = name
					inFlowList = !strings.Contains(rest, "]")
					replaceAll(&lines[i])
					continue
				} else {
					inFlowList = false
				}
			}
		}
		// Continuation lines of a multi-line flow list belong to
		// the section until the closing bracket.
		trimmed := strings.TrimSpace(line)
		if inFlowList && currentSection == section {
			replaceAll(&lines[i])
			if strings.Contains(line, "]") {
				inFlowList = false
			}
			continue
		}
		// A flow list whose "[" opens on its own line under the
		// section header ("dependencies:\n  [a, b]") — the "["
		// line is not a "- " list item, so without this it was
		// skipped and the update warned "could not find" instead.
		if currentSection == section && strings.HasPrefix(trimmed, "[") {
			inFlowList = !strings.Contains(line, "]")
			replaceAll(&lines[i])
			continue
		}
		if strings.HasPrefix(trimmed, "#") || !strings.HasPrefix(trimmed, "-") {
			continue
		}
		if currentSection != section {
			continue
		}
		// Find a whole-token occurrence of oldCoord on this line.
		replaceAll(&lines[i])
	}
	return replaced
}

// replaceCoordToken replaces oldCoord with newCoord in *line when it
// occurs as a whole token, and reports whether it replaced anything.
func replaceCoordToken(line *string, oldCoord, newCoord string) bool {
	// Characters that mean the matched text is part of a longer
	// token (a longer version, a longer coordinate, a longer name).
	isTokenChar := func(b byte) bool {
		return b == '.' || b == '-' || b == '_' || b == ':' ||
			(b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
	}
	s := *line
	for start := 0; start < len(s); {
		idx := strings.Index(s[start:], oldCoord)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(oldCoord)
		beforeOK := pos == 0 || !isTokenChar(s[pos-1])
		afterOK := end >= len(s) || !isTokenChar(s[end])
		if beforeOK && afterOK {
			*line = s[:pos] + newCoord + s[end:]
			return true
		}
		start = pos + 1
	}
	return false
}
