package resolver

import (
	"sort"
	"strings"
)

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
// compileRoots is the subset of roots declared under `dependencies:`
// / `shared_deps:` (never `provided_dependencies:` / `compile_time:`).
// FP1-1: a library reachable from a compile root over the kept
// (winner-rewritten) edges must not end up stored as provided — the
// compile closure needs it at runtime, and the merge loop only ships
// compile/runtime scope. The winner keeps the highest version either
// way; only the scope of kept artifacts below compile scope is
// re-derived to compile. A winner that is itself compile or runtime
// scoped is untouched, and a provided-only library (no compile root
// reaches it) stays provided.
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
func DeduplicateVersions(arts []Artifact, roots []string, compileRoots []string) []Artifact {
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
			for _, w := range winnerFor(winner, root) {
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
			for _, w := range winnerFor(winner, depCoord) {
				if _, done := kept[w.Coordinate]; !done {
					queue = append(queue, w)
				}
			}
		}
	}

	// FP1-1: re-derive scope from reachability over the kept graph.
	// A kept artifact reachable from a compile root is needed at
	// runtime, even when the winning version arrived as provided
	// (a direct provided root — or an `override:` — at a higher
	// version than the compile closure's copy). Promote only
	// below-compile scope to compile: a compile/runtime winner is
	// untouched, so the javac classpath (compile+provided) never
	// loses an entry and a runtime winner never gains one. The
	// walk follows the rewritten edges, so a loser version's
	// compile scope can never promote a winner the kept graph only
	// reaches from provided roots.
	if len(compileRoots) > 0 {
		promoted := make(map[string]bool)
		var promoQueue []Artifact
		for _, root := range compileRoots {
			for _, w := range winnerFor(winner, root) {
				if _, ok := kept[w.Coordinate]; ok && !promoted[w.Coordinate] {
					promoted[w.Coordinate] = true
					promoQueue = append(promoQueue, w)
				}
			}
		}
		for len(promoQueue) > 0 {
			art := promoQueue[0]
			promoQueue = promoQueue[1:]
			cp, ok := kept[art.Coordinate]
			if !ok {
				continue
			}
			if scopeRank(cp.Scope) < scopeRank(ScopeCompile) {
				cp.Scope = ScopeCompile
				kept[art.Coordinate] = cp
			}
			for _, depCoord := range cp.Dependencies {
				for _, w := range winnerFor(winner, depCoord) {
					if _, ok := kept[w.Coordinate]; ok && !promoted[w.Coordinate] {
						promoted[w.Coordinate] = true
						promoQueue = append(promoQueue, w)
					}
				}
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

// winnerFor resolves a coordinate to its winning artifact: first
// by exact conflict key (group:artifact:type[:classifier]), then —
// only for a root/edge spelled WITHOUT packaging (bare g:a:v, the
// aixfy.yml form) — by the group:artifact:version triple. A bare
// coordinate parses with packaging "jar", so its conflict key is
// g:a:jar; when the resolved artifact is an AAR the winner lives
// under g:a:aar instead, the seed lookup missed, the BFS started
// from nothing, and DeduplicateVersions returned an empty list —
// every dependency silently dropped (J12 AarRes, Phase 4: a Maven
// build with two AAR roots shipped a 4 KB .aix with "libraries":
// [] and exit 0). The packaging is read from the POM, so a bare
// root means "whatever packaging the module declares". An
// explicitly-packaged coordinate (4/5-part) never takes the triple
// fallback: jar and aar variants of the same g:a:v are distinct
// artifacts and must not be substituted for each other.
func winnerFor(winner map[string]Artifact, coord string) []Artifact {
	if w, ok := winner[conflictKeyOf(coord)]; ok {
		return []Artifact{w}
	}
	if len(splitCoord(coord)) != 3 {
		return nil
	}
	triple := tripleOf(coord)
	var out []Artifact
	for _, w := range winner {
		if tripleOf(w.Coordinate) == triple {
			out = append(out, w)
		}
	}
	// The winner map iterates in random order: when several
	// non-jar winners share one triple (an aar plus a classified
	// aar, or an aar plus a pom marker), the returned order (and
	// with it the BFS queue order in DeduplicateVersions) changed
	// on every run. Sort so the result is deterministic.
	sort.Slice(out, func(i, j int) bool { return out[i].Coordinate < out[j].Coordinate })
	return out
}

// splitCoord splits a coordinate on ":". This is only a part-count
// check for the bare-coordinate test above, so a plain split is
// enough; a placeholder containing ":" would only ever suppress
// the fallback, never mis-apply it.
func splitCoord(coord string) []string {
	return strings.Split(coord, ":")
}

// tripleOf returns the group:artifact:version triple of a
// coordinate (packaging-agnostic), or the raw coordinate when it
// does not parse.
func tripleOf(coordinate string) string {
	coord, err := ParseArtifactCoordinate(coordinate)
	if err != nil {
		return coordinate
	}
	return coord.GroupID + ":" + coord.ArtifactID + ":" + coord.Version
}

// rewriteDeps rewrites each dependency edge to the winning coordinate
// of its conflict key. Edges whose key has no winner (the target is
// not in the resolved set) are left untouched — except a bare g:a:v
// edge, which takes the same packaging-agnostic triple fallback as
// winnerFor (see there): a 3-part edge naming an AAR module must
// rewrite to the aar winner, not stay pointing at a coordinate no
// winner carries.
func rewriteDeps(deps []string, winnerCoord map[string]string) []string {
	if len(deps) == 0 {
		return deps
	}
	out := make([]string, len(deps))
	for i, dep := range deps {
		if w, ok := winnerCoord[conflictKeyOf(dep)]; ok {
			out[i] = w
			continue
		}
		rewritten := false
		if len(strings.Split(dep, ":")) == 3 {
			triple := tripleOf(dep)
			var matches []string
			for _, w := range winnerCoord {
				if tripleOf(w) == triple {
					matches = append(matches, w)
				}
			}
			// The winner map iterates in random order: with several
			// non-jar winners under one triple (an aar plus a
			// classified aar, or an aar plus a pom marker) the
			// edge rewrote to whichever one the iteration visited
			// first. Sort and take the first — "aar" sorts before
			// "pom" and before a classified variant, so a bare
			// edge follows the module's AAR packaging, which is
			// what Maven resolves a bare coordinate to. (A jar
			// winner never reaches this loop: the exact-key
			// lookup above matches a bare coordinate's jar key
			// first.)
			if len(matches) > 0 {
				sort.Strings(matches)
				out[i] = matches[0]
				rewritten = true
			}
		}
		if !rewritten {
			out[i] = dep
		}
	}
	return out
}
