package resolver

import (
	"fmt"
	"path/filepath"
	"strings"
)

type ArtifactResolver struct {
	repos           []Repository
	localRepo       *LocalRepository
	alreadyResolved map[string]bool
}

func NewArtifactResolver(userRepos []string) *ArtifactResolver {
	local := DefaultLocalRepository()

	var repos []Repository
	for _, repoURL := range userRepos {
		repos = append(repos, NewRemoteRepository(repoURL, "custom", local))
	}

	// Default repos
	defaultRepos := []string{
		"https://repo1.maven.org/maven2",
		"https://dl.google.com/dl/android/maven2",
		"https://repo.maven.apache.org/maven2",
	}
	for _, dRepo := range defaultRepos {
		repos = append(repos, NewRemoteRepository(dRepo, "default", local))
	}

	return &ArtifactResolver{
		repos:           repos,
		localRepo:       local,
		alreadyResolved: make(map[string]bool),
	}
}

func (ar *ArtifactResolver) CloseHttpConn() {
	for _, repo := range ar.repos {
		repo.Close()
	}
}

// ListVersions returns all known versions of an artifact, ascending,
// merged across the configured repositories (custom + defaults). Used
// by `aixfy deps outdated`.
func (ar *ArtifactResolver) ListVersions(groupId, artifactId string) ([]MavenVersion, error) {
	composite := NewCompositeRepository(ar.repos, "outdated")
	return composite.ListVersions(groupId, artifactId)
}

func (ar *ArtifactResolver) resolvePomAndParents(coordinate string) ([]Pom, error) {
	if coordinate == "" {
		return nil, nil
	}

	coord, err := ParseArtifactCoordinate(coordinate)
	if err != nil {
		return nil, err
	}

	var pomFileContent []byte
	// Try local repo first
	res, err := ar.localRepo.FetchPom(coord)
	if err == nil && res != nil {
		pomFileContent = res.Content
	} else {
		// Try remote repos
		for _, repo := range ar.repos {
			res, err = repo.FetchPom(coord)
			if err == nil && res != nil {
				pomFileContent = res.Content
				break
			}
		}
	}

	if len(pomFileContent) == 0 {
		return nil, fmt.Errorf("unable to find POM file for %s in any repository", coordinate)
	}

	pom, err := ParsePom(pomFileContent)
	if err != nil {
		return nil, fmt.Errorf("error parsing POM for %s: %v", coordinate, err)
	}

	if pom.GroupID == "" {
		pom.GroupID = coord.GroupID
	}
	if pom.Version == "" {
		pom.Version = coord.Version
	}

	var parentChain []Pom
	if pom.Parent != nil {
		parentCoord := pom.Parent.GroupID + ":" + pom.Parent.ArtifactID + ":" + pom.Parent.Version
		chain, err := ar.resolvePomAndParents(parentCoord)
		if err != nil {
			// Fail or warn? We propagate the error.
			return nil, err
		}
		parentChain = chain
	}

	// Handle imports (BOMs) in dependencyManagement
	interpolator := NewPomInterpolator()
	var finalMgmt []Dependency
	for _, dep := range pom.DependencyManagement {
		if dep.IsBomImport() {
			// Resolve BOM version first
			resolvedVer, err := ar.resolveCoordVersion(dep.GroupID+":"+dep.ArtifactID+":"+dep.Version, pom, parentChain)
			if err != nil {
				return nil, err
			}
			dep.Version = resolvedVer

			bomChain, err := ar.resolvePomAndParents(dep.GroupID + ":" + dep.ArtifactID + ":" + dep.Version)
			if err == nil && len(bomChain) > 0 {
				effectiveBom := interpolator.Interpolate(&bomChain[0], bomChain[1:], nil, "")
				finalMgmt = append(finalMgmt, effectiveBom.DependencyManagement...)
			}
		} else {
			finalMgmt = append(finalMgmt, dep)
		}
	}
	pom.DependencyManagement = finalMgmt

	return append([]Pom{*pom}, parentChain...), nil
}

func (ar *ArtifactResolver) resolveCoordVersion(coordinate string, dependentPom *Pom, parentsOfDepPom []Pom) (string, error) {
	coord, err := ParseArtifactCoordinate(coordinate)
	if err != nil {
		return "", err
	}

	version := coord.Version
	if version == "" || version == "null" {
		// Look up in dependencyManagement of dependent POM
		found := false
		for _, m := range dependentPom.DependencyManagement {
			if m.GroupID == coord.GroupID && (m.ArtifactID == coord.ArtifactID || m.ArtifactID == coord.ArtifactID+"-bom") {
				version = m.Version
				found = true
				break
			}
		}

		if !found {
			// Look up in parents
			for _, parent := range parentsOfDepPom {
				for _, m := range parent.DependencyManagement {
					if m.GroupID == coord.GroupID && (m.ArtifactID == coord.ArtifactID || m.ArtifactID == coord.ArtifactID+"-bom") {
						version = m.Version
						found = true
						break
					}
				}
				if found {
					break
				}
			}
		}

		if version == "" {
			return "", fmt.Errorf("could not resolve version for coordinate: %s in dependencyManagement of %s", coordinate, dependentPom.ArtifactID)
		}
	}

	// Version range resolution
	if strings.Contains(version, "[") || strings.Contains(version, "(") {
		vr, err := ParseVersionRange(version)
		if err == nil {
			// Fast path: an exact range like [2.5.1] names one version —
			// no metadata lookup is needed. (AndroidX POMs use this
			// form a lot, e.g. lifecycle-common [2.5.1].)
			if hr, ok := vr.(HardRequirement); ok {
				r := hr.Restr
				if r.LowerBound != nil && r.UpperBound != nil &&
					r.LowerBound.Canonical == r.UpperBound.Canonical &&
					r.LowerInclusive && r.UpperInclusive {
					return r.LowerBound.String(), nil
				}
			}

			// Fetch versions from local cache first, then the remotes.
			// The local cache can be stale or incomplete (a directory
			// scan only sees versions downloaded before), so a miss
			// there must NOT stop us from asking the remotes — otherwise
			// a range like [2.5.1] fails even though the version exists.
			versions, _ := ar.localRepo.ListVersions(coord.GroupID, coord.ArtifactID)
			if best := vr.SelectBest(versions); best != nil {
				return best.String(), nil
			}
			for _, repo := range ar.repos {
				remoteVersions, err := repo.ListVersions(coord.GroupID, coord.ArtifactID)
				if err != nil || len(remoteVersions) == 0 {
					continue
				}
				if best := vr.SelectBest(remoteVersions); best != nil {
					return best.String(), nil
				}
				versions = append(versions, remoteVersions...)
			}
			if best := vr.SelectBest(versions); best != nil {
				return best.String(), nil
			}
		}
		// Fallback: return the range string itself if we couldn't list versions
		return version, nil
	}

	// Property Interpolation
	if strings.HasPrefix(version, "${") && strings.HasSuffix(version, "}") {
		variable := version[2 : len(version)-1]
		if variable == "project.version" || variable == "pom.version" || variable == "version" {
			if dependentPom.Version != "" {
				return dependentPom.Version, nil
			}
		}

		// Look up in properties
		props := make(map[string]string)
		for _, parent := range parentsOfDepPom {
			for k, v := range parent.Properties {
				props[k] = v
			}
		}
		for k, v := range dependentPom.Properties {
			props[k] = v
		}

		if val, exists := props[variable]; exists {
			return val, nil
		}

		return "", fmt.Errorf("could not resolve property variable ${%s} for version in %s", variable, coordinate)
	}

	return version, nil
}

func (ar *ArtifactResolver) ResolveArtifact(coordinate string, scope Scope, exclude []string) ([]Artifact, error) {
	key := coordinate + "@" + string(scope)
	if ar.alreadyResolved[key] {
		return nil, nil
	}
	for _, ex := range exclude {
		ex = strings.TrimSpace(ex)
		// An entry may be a full coordinate ("g:a:v", as in the
		// aixfy.yml template) or just "g:a" (as Gradle writes it):
		// either form excludes every version of that artifact.
		if ex == coordinate || strings.HasPrefix(coordinate, ex+":") {
			return nil, nil
		}
	}

	poms, err := ar.resolvePomAndParents(coordinate)
	if err != nil {
		return nil, err
	}
	if len(poms) == 0 {
		return nil, fmt.Errorf("unable to resolve POM for %s", coordinate)
	}

	pom := &poms[0]
	parentPoms := poms[1:]

	if pom.Parent != nil {
		if pom.Version == "" && len(parentPoms) > 0 {
			pom.Version = parentPoms[0].Version
		}
		if pom.GroupID == "" && len(parentPoms) > 0 {
			pom.GroupID = parentPoms[0].GroupID
		}
	}

	if pom.Version == "" || pom.GroupID == "" {
		return nil, fmt.Errorf("artifact %s:%s:%s does not have a valid groupId or version", pom.GroupID, pom.ArtifactID, pom.Version)
	}

	// Resolve variables in dependencies and filter compile/runtime scopes
	var filteredDeps []Dependency
	for _, dep := range pom.Dependencies {
		if strings.Contains(dep.Version, "+") {
			continue // Ignore versions containing '+'
		}
		if dep.Optional {
			continue // Skip optional
		}

		// Filter scopes
		if scope == ScopeCompile || scope == ScopeRuntime {
			if dep.Scope == ScopeCompileMediated || dep.Scope == ScopeRuntimeMediated {
				filteredDeps = append(filteredDeps, dep)
			}
		}
	}

	var results []Artifact
	var depCoordinates []string

	for _, dep := range filteredDeps {
		// Interpolate groupId if it's ${project.groupId} or similar
		if strings.HasPrefix(dep.GroupID, "${") && strings.HasSuffix(dep.GroupID, "}") {
			variable := dep.GroupID[2 : len(dep.GroupID)-1]
			if variable == "project.groupId" || variable == "pom.groupId" || variable == "groupId" {
				dep.GroupID = pom.GroupID
			}
		}

		resolvedVer, err := ar.resolveCoordVersion(dep.GroupID+":"+dep.ArtifactID+":"+dep.Version, pom, parentPoms)
		if err != nil {
			return nil, err
		}
		dep.Version = resolvedVer

		depCoord := dep.GroupID + ":" + dep.ArtifactID + ":" + dep.Version
		depCoordinates = append(depCoordinates, depCoord)

		// Recursively resolve dependency
		subRes, err := ar.ResolveArtifact(depCoord, Scope(dep.Scope), exclude)
		if err != nil {
			return nil, err
		}
		results = append(results, subRes...)
	}

	coord, _ := ParseArtifactCoordinate(coordinate)
	// If the version was range resolved, update coordinate with resolved version
	if vr, err := ParseVersionRange(coord.Version); err == nil {
		if _, isSoft := vr.(SoftRequirement); !isSoft {
			resolvedVer, err := ar.resolveCoordVersion(coordinate, pom, parentPoms)
			if err == nil {
				coord.Version = resolvedVer
				coordinate = coord.String()
			}
		}
	}

	if pom.Packaging != "pom" {
		pkgExt := packagingToExtension(pom.Packaging)
		artifactFile := filepath.Join(ar.localRepo.RepositoryPath, coord.ArtifactFilePath(pkgExt))
		sourcesFile := filepath.Join(ar.localRepo.RepositoryPath, coord.ArtifactFilePath("jar"))
		// Change the filename extension to -sources.jar for sources
		sourcesFile = strings.TrimSuffix(sourcesFile, ".jar") + "-sources.jar"

		results = append([]Artifact{{
			Coordinate:   coordinate,
			Scope:        scope,
			ArtifactFile: artifactFile,
			SourcesJar:   sourcesFile,
			Dependencies: depCoordinates,
			Packaging:    pkgExt,
		}}, results...)
	}

	ar.alreadyResolved[key] = true
	return results, nil
}

func (ar *ArtifactResolver) DownloadArtifact(art Artifact) (string, error) {
	coord, err := ParseArtifactCoordinate(art.Coordinate)
	if err != nil {
		return "", err
	}

	path, err := ar.resolveSnapshotPath(coord, art.Packaging)
	if err != nil {
		path = coord.ArtifactFilePath(art.Packaging)
	}

	// Fetch file (cached internally)
	res, err := ar.localRepo.FetchRaw(path)
	if err == nil && res != nil {
		return res.CachedFile, nil
	}

	var lastErr error
	for _, repo := range ar.repos {
		res, err = repo.FetchArtifact(coord, art.Packaging)
		if err == nil && res != nil {
			return res.CachedFile, nil
		}
		if err != nil {
			lastErr = err
		}
	}

	if lastErr != nil {
		return "", fmt.Errorf("unable to find artifact file for %s in any repository: %v", art.Coordinate, lastErr)
	}
	return "", fmt.Errorf("unable to find artifact file for %s in any repository", art.Coordinate)
}

func (ar *ArtifactResolver) DownloadSourcesJar(art Artifact) (string, error) {
	coord, err := ParseArtifactCoordinate(art.Coordinate)
	if err != nil {
		return "", err
	}

	path := coord.ArtifactFilePath("jar")
	// Replace suffix with -sources.jar
	sourcesPath := strings.TrimSuffix(path, ".jar") + "-sources.jar"

	res, err := ar.localRepo.FetchRaw(sourcesPath)
	if err == nil && res != nil {
		return res.CachedFile, nil
	}

	for _, repo := range ar.repos {
		res, err = repo.FetchRaw(sourcesPath)
		if err == nil && res != nil {
			// Save in local cache
			cachedFile, err := ar.localRepo.Save(sourcesPath, res.Content)
			if err == nil {
				return cachedFile, nil
			}
		}
	}
	return "", fmt.Errorf("sources jar not found for %s", art.Coordinate)
}

func (ar *ArtifactResolver) resolveSnapshotPath(coord ArtifactCoordinate, extension string) (string, error) {
	if !coord.IsSnapshot() {
		if extension == "pom" {
			return coord.PomPath(), nil
		}
		return coord.ArtifactFilePath(extension), nil
	}

	// Iterate repos
	for _, repo := range ar.repos {
		if rRepo, ok := repo.(*RemoteRepository); ok {
			p, err := rRepo.resolveSnapshotPath(coord, extension)
			if err == nil {
				return p, nil
			}
		}
	}

	if extension == "pom" {
		return coord.PomPath(), nil
	}
	return coord.ArtifactFilePath(extension), nil
}

func packagingToExtension(pkg string) string {
	switch pkg {
	case "bundle", "eclipse-plugin", "maven-plugin", "ejb", "ejb-client", "test-jar", "java-source", "javadoc":
		return "jar"
	default:
		return pkg
	}
}
