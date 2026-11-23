package resolver

import "sort"

// Conflict resolution for the built-in Maven resolver.
//
// The resolver used to return every version of an artifact that any
// branch of the dependency tree declared: its only dedup
// (alreadyResolved) is keyed by the FULL coordinate, version included,
// so kotlinx-coroutines 1.6.4 and 1.7.3 — or six versions of
// androidx.core — all survived into the build. The App Inventor build
// server then dedupes AARs by manifest package, first-wins, in hash
// order, so which version's resources reached the app was a lottery;
// an older winner drops resources newer dependents need and AAPT fails
// ("Error running AAPT"). DeduplicateVersions collapses each
// groupId:artifactId:type[:classifier] to a single version before anything
// is downloaded or stored, so the .aix ships exactly one version per
// artifact.
//
// Rule: highest version wins. That matches Gradle's default conflict
// resolution (the reference good build is Gradle-resolved) and this
// resolver's own range semantics (resolveRangeVersion picks the newest
// in-range version). Maven's nearest-wins rule would need depth
// tracking the resolver does not have — ResolveArtifact carries no
// depth — and would disagree with the range behaviour. A direct
// dependency's version is a candidate like any other: if a transitive
// branch declares a higher version, the higher version wins, and
// callers that look a direct dependency up by exact coordinate must
// fall back to the winner (see findArtifactByCoordOrKey in
// pkg/services).
//
// Exact version ranges ([2.5.1]) are constraints, not candidates —
// but by the time artifacts reach this function their versions are
// already concrete (resolveCoordVersion resolved the range), so the
// range information is gone and cannot be honoured here. A branch
// that pins [2.5.1] and another that wants 2.6.0 resolves to 2.6.0.
// That matches what the resolver did before (it shipped both); it is
// strictly less wrong than shipping two versions.

// DeduplicateVersions collapses a resolved artifact list to one
// version per groupId:artifactId:type[:classifier] (the ConflictKey),
// keeping the highest version and its transitive closure, and
// rewriting dependency edges to point at the winning versions.
//
// roots are the top-level coordinates the resolution started from
// (the direct dependencies). The kept set is the transitive closure
// of the roots' winning versions — a winning version that nothing in
// the kept graph references is dropped, so a loser cannot smuggle its
// exclusive transitive dependencies into the build. When roots is
// empty the closure starts from every winner instead (keeps orphan
// winners; strictly weaker, but never drops a root).
//
// A pom-packaged root (e.g. a Kotlin-multiplatform aggregator) has
// no jar of its own: the resolver synthesizes a marker artifact for
// it (Packaging "pom", Dependencies = its transitives), and the
// marker IS the winner under the root's conflict key, so it seeds
// the closure exactly like a jar root (C1).
//
// A relocated root is the same shape: the artifact lives under its
// effective (relocated) coordinates, so the resolver synthesizes a
// marker artifact under the requested coordinates (Packaging "pom",
// Dependencies = [effective coordinate]), and the marker IS the
// winner under the root's conflict key, so it seeds the closure
// exactly like a jar root (relocation seed-miss fix).
//
// Artifacts whose coordinates do not parse are kept untouched under
// their raw coordinate, so an unparseable entry is never dropped.
// The input slice is not modified; the returned artifacts are copies
// with rewritten Dependencies.
func DeduplicateVersions(arts []Artifact, roots []string) []Artifact {
	// Sort a copy by coordinate first: callers pass map iteration
	// order (random in Go), and the first-seen tie-breaks below must
	// not depend on it. The winner is picked by version comparison,
	// so sorting never changes which version wins.
	sorted := append([]Artifact(nil), arts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Coordinate < sorted[j].Coordinate })
	arts = sorted

	// Group by conflict key, keeping first-seen order of keys.
	type group struct {
		key  string
		arts []Artifact
	}
	var groups []*group
	byKey := make(map[string]*group)
	for _, art := range arts {
		key := conflictKeyOf(art.Coordinate)
		g, ok := byKey[key]
		if !ok {
			g = &group{key: key}
			byKey[key] = g
			groups = append(groups, g)
		}
		g.arts = append(g.arts, art)
	}
	if len(groups) == 0 {
		return nil
	}

	// Winner per key: highest version; on a tie prefer a
	// compile/runtime scope over provided/test (the winner must stay
	// on the compile classpath), then first seen.
	winner := make(map[string]Artifact)
	winnerCoord := make(map[string]string)
	for _, g := range groups {
		w := pickWinner(g.arts)
		winner[g.key] = w
		winnerCoord[g.key] = w.Coordinate
	}

	// Seeds: the winning version of each root's key. With no roots,
	// seed from every winner.
	var seeds []Artifact
	seenSeed := make(map[string]bool)
	addSeed := func(art Artifact) {
		if !seenSeed[art.Coordinate] {
			seenSeed[art.Coordinate] = true
			seeds = append(seeds, art)
		}
	}
	if len(roots) == 0 {
		for _, g := range groups {
			addSeed(winner[g.key])
		}
	} else {
		for _, root := range roots {
			if w, ok := winner[conflictKeyOf(root)]; ok {
				addSeed(w)
			}
		}
	}

	// BFS closure over rewritten edges.
	kept := make(map[string]Artifact)
	var order []string
	queue := append([]Artifact(nil), seeds...)
	for len(queue) > 0 {
		art := queue[0]
		queue = queue[1:]
		if _, done := kept[art.Coordinate]; done {
			continue
		}
		cp := art
		cp.Dependencies = rewriteDeps(art.Dependencies, winnerCoord)
		kept[art.Coordinate] = cp
		order = append(order, art.Coordinate)
		for _, depCoord := range cp.Dependencies {
			w, ok := winner[conflictKeyOf(depCoord)]
			if !ok {
				continue // edge to an artifact that is not in the input
			}
			if _, done := kept[w.Coordinate]; !done {
				queue = append(queue, w)
			}
		}
	}

	out := make([]Artifact, 0, len(order))
	for _, coord := range order {
		out = append(out, kept[coord])
	}
	return out
}

// pickWinner returns the artifact with the highest version; on equal
// versions it prefers compile/runtime scope over provided/test, then
// the first one seen.
func pickWinner(arts []Artifact) Artifact {
	w := arts[0]
	wVer := versionOf(w.Coordinate)
	for _, art := range arts[1:] {
		v := versionOf(art.Coordinate)
		if v.GreaterThan(wVer) ||
			(v.Equal(wVer) && scopeRank(art.Scope) > scopeRank(w.Scope)) {
			w, wVer = art, v
		}
	}
	return w
}

// scopeRank orders scopes for the tie-break: the winner must stay on
// the compile classpath, so compile/runtime outrank provided/test.
func scopeRank(s Scope) int {
	switch s {
	case ScopeCompile, ScopeRuntime:
		return 2
	case ScopeProvided:
		return 1
	default:
		return 0
	}
}

// versionOf parses the version out of a coordinate; an unparseable
// coordinate yields the zero version, which only ever wins when it is
// the sole candidate for its key.
func versionOf(coordinate string) MavenVersion {
	coord, err := ParseArtifactCoordinate(coordinate)
	if err != nil {
		return MavenVersion{}
	}
	return ParseMavenVersion(coord.Version)
}

// conflictKeyOf returns the ConflictKey (group:artifact:type[:classifier])
// of a coordinate, or the raw coordinate when it does not parse.
func conflictKeyOf(coordinate string) string {
	coord, err := ParseArtifactCoordinate(coordinate)
	if err != nil {
		return coordinate
	}
	return coord.ConflictKey()
}

// rewriteDeps rewrites each dependency edge to the winning coordinate
// of its conflict key. Edges whose key has no winner (the target is
// not in the resolved set) are left untouched.
func rewriteDeps(deps []string, winnerCoord map[string]string) []string {
	if len(deps) == 0 {
		return deps
	}
	out := make([]string, len(deps))
	for i, dep := range deps {
		if w, ok := winnerCoord[conflictKeyOf(dep)]; ok {
			out[i] = w
		} else {
			out[i] = dep
		}
	}
	return out
}
