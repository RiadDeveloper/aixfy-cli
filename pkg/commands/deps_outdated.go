package commands

import (
	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"fmt"
	"os"
	"regexp"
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
}

var unstableVersionRe = regexp.MustCompile(`(?i)snapshot|alpha|beta|rc|milestone|preview|dev|nightly|-m[0-9]`)

func isStableVersion(v string) bool {
	return !unstableVersionRe.MatchString(v)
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
		if strings.HasSuffix(strings.ToLower(parsed.Version), "-snapshot") {
			entry.note = "snapshot — not checked"
			out = append(out, entry)
			continue
		}
		entry.group, entry.artifact, entry.current = parsed.GroupID, parsed.ArtifactID, parsed.Version

		versions, err := res.ListVersions(parsed.GroupID, parsed.ArtifactID)
		if err != nil || len(versions) == 0 {
			entry.note = "could not reach the repository — not checked"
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
		dc.lgr.Err("Failed to load the config file aixfy.yml")
		return 1
	}

	res := resolver.NewArtifactResolver(cfg.Repositories)
	defer res.CloseHttpConn()

	sections := []struct {
		title  string
		coords []string
	}{
		{"dependencies", cfg.Dependencies},
		{"provided_dependencies", cfg.ProvidedDependencies},
	}

	var toUpdate []outdatedEntry
	outdatedCount, checkedCount := 0, 0
	for _, section := range sections {
		if len(section.coords) == 0 {
			continue
		}
		dc.lgr.Log(color.New(color.FgCyan, color.Bold).Sprint(section.title))
		for _, e := range dc.checkOutdated(res, section.coords) {
			switch {
			case e.note != "":
				dc.lgr.Log(fmt.Sprintf("  %s  (%s)", e.coord, e.note))
			case e.latest != "":
				checkedCount++
				outdatedCount++
				dc.lgr.Log(fmt.Sprintf("  %s:%s  %s  →  %s", e.group, e.artifact, e.current, color.GreenString(e.latest)))
				toUpdate = append(toUpdate, e)
			default:
				checkedCount++
				dc.lgr.Log(fmt.Sprintf("  %s:%s  %s  (up to date)", e.group, e.artifact, e.current))
			}
		}
	}

	if checkedCount == 0 {
		dc.lgr.Log("No Maven dependencies to check.")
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

	// Rewrite aixfy.yml in place: replace the exact old coordinate with
	// the new one, preserving the rest of the file (comments, layout).
	raw, err := os.ReadFile(dc.fs.ConfigFile())
	if err != nil {
		dc.lgr.Err(fmt.Sprintf("Could not read aixfy.yml: %v", err))
		return 1
	}
	content := string(raw)
	for _, e := range toUpdate {
		parsed, err := resolver.ParseArtifactCoordinate(e.coord)
		if err != nil {
			continue
		}
		newCoord := parsed.GroupID + ":" + parsed.ArtifactID
		if parsed.Packaging != "" && parsed.Packaging != "jar" {
			newCoord += ":" + parsed.Packaging
		}
		if parsed.Classifier != "" {
			newCoord += ":" + parsed.Classifier
		}
		newCoord += ":" + e.latest
		if !strings.Contains(content, e.coord) {
			dc.lgr.Warn(fmt.Sprintf("Could not find %s in aixfy.yml — skipped.", e.coord))
			continue
		}
		content = strings.ReplaceAll(content, e.coord, newCoord)
		dc.lgr.Log(fmt.Sprintf("Updated %s:%s to %s.", e.group, e.artifact, e.latest))
	}
	if err := os.WriteFile(dc.fs.ConfigFile(), []byte(content), 0644); err != nil {
		dc.lgr.Err(fmt.Sprintf("Could not write aixfy.yml: %v", err))
		return 1
	}

	// Download the new versions.
	return dc.RunSync(false, false, false, false, false)
}
