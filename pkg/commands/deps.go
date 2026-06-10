package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

type DepsCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
}

func NewDepsCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *DepsCommand {
	return &DepsCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

// RunSync handles downloading and indexing dependencies.
func (dc *DepsCommand) RunSync(onlyDev, onlyProject, force bool) int {
	dc.lgr.StartTask("Initializing dependency synchronization")

	cfg, err := config.LoadConfig(dc.fs.ConfigFile())
	if err != nil && !onlyDev {
		dc.lgr.Warn("Not in an AIXFY project. Only dev-dependencies will be synced.")
		cfg = nil
	}

	// Force clear caches if requested
	if force {
		if !onlyProject {
			dc.lib.Ai2ProvidedDepsBox.Clear()
			dc.lib.BuildLibsBox.Clear()
		}
		if !onlyDev && cfg != nil && dc.lib.ExtensionDepsBox != nil {
			dc.lib.ExtensionDepsBox.Clear()
		}
	}

	ktVer := utils.DefaultKtVersion
	if cfg != nil && cfg.Kotlin.CompilerVersion != "" {
		ktVer = cfg.Kotlin.CompilerVersion
	}

	// Dev coordinates
	ai2RuntimeCoord := "io.github.RiadDeveloper.AIXFY:runtime:" + utils.Ai2RuntimeVersion
	ai2AnnotationCoord := "io.github.RiadDeveloper.AIXFY:annotations:" + utils.Ai2AnnotationVersion

	toolsCoord := []string{
		services.AIXFYApCoord,
		services.R8Coord,
		services.PgCoord,
		services.DesugarCoord,
		services.KotlinGroupId + ":kotlin-compiler-embeddable:" + ktVer,
		services.KotlinGroupId + ":kotlin-annotation-processing-embeddable:" + ktVer,
	}
	toolsCoord = append(toolsCoord, services.ManifMergerAndDeps...)

	// Scan missing files to fetch
	ai2ProvidedToFetch := make(map[resolver.Scope][]string)
	toolsToFetch := make(map[resolver.Scope][]string)

	providedList, _ := dc.lib.ProvidedDependencies(nil)
	buildList, _ := dc.lib.BuildLibArtifacts()

	hasLocalTools := false
	if _, err1 := dc.lib.ProcessorJar(); err1 == nil {
		if _, err2 := dc.lib.DesugarJar(); err2 == nil {
			hasLocalTools = true
		}
	}

	if !hasLocalTools {
		hasRuntime := false
		for _, art := range providedList {
			if art.Coordinate == ai2RuntimeCoord {
				hasRuntime = true
				break
			}
		}
		if !hasRuntime {
			ai2ProvidedToFetch[resolver.ScopeCompile] = append(ai2ProvidedToFetch[resolver.ScopeCompile], ai2RuntimeCoord)
		}

		hasAnnotation := false
		for _, art := range providedList {
			if art.Coordinate == ai2AnnotationCoord {
				hasAnnotation = true
				break
			}
		}
		if !hasAnnotation {
			ai2ProvidedToFetch[resolver.ScopeCompile] = append(ai2ProvidedToFetch[resolver.ScopeCompile], ai2AnnotationCoord)
		}

		for _, coord := range toolsCoord {
			found := false
			for _, art := range buildList {
				if art.Coordinate == coord {
					found = true
					break
				}
			}
			if !found {
				toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], coord)
			}
		}

		// Verify existing cached files on disk
		for _, art := range providedList {
			if _, err := os.Stat(art.ArtifactFile); os.IsNotExist(err) && art.Coordinate != "" {
				if !strings.Contains(art.Coordinate, ":") {
					continue
				}
				ai2ProvidedToFetch[art.Scope] = append(ai2ProvidedToFetch[art.Scope], art.Coordinate)
			}
		}
		for _, art := range buildList {
			if _, err := os.Stat(art.ArtifactFile); os.IsNotExist(err) && art.Coordinate != "" {
				if !strings.Contains(art.Coordinate, ":") {
					continue
				}
				toolsToFetch[art.Scope] = append(toolsToFetch[art.Scope], art.Coordinate)
			}
		}
	}

	dc.lgr.StopTask(true)

	// Fetch dev dependencies
	if !onlyProject && (len(ai2ProvidedToFetch[resolver.ScopeCompile]) > 0 || len(toolsToFetch[resolver.ScopeCompile]) > 0) {
		dc.lgr.StartTask("Syncing dev-dependencies")
		
		var userRepos []string
		if cfg != nil {
			userRepos = cfg.Repositories
		}
		res := resolver.NewArtifactResolver(userRepos)
		defer res.CloseHttpConn()

		if err := dc.syncArtifacts(res, dc.lib.Ai2ProvidedDepsBox, ai2ProvidedToFetch); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to sync provided dev deps: %v", err))
			return 1
		}

		if err := dc.syncArtifacts(res, dc.lib.BuildLibsBox, toolsToFetch); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to sync build tool deps: %v", err))
			return 1
		}

		dc.lgr.StopTask(true)
	} else if !onlyProject {
		dc.lgr.StartTask("Syncing dev-dependencies")
		dc.lgr.StopTask(true)
	}

	// Extract standard AARs
	providedList, _ = dc.lib.ProvidedDependencies(nil)
	var aarFiles []string
	for _, art := range providedList {
		if strings.HasSuffix(art.ArtifactFile, ".aar") {
			aarFiles = append(aarFiles, art.ArtifactFile)
		}
	}
	if len(aarFiles) > 0 {
		dc.lib.ExtractAars(aarFiles)
	}

	if cfg == nil {
		return 0
	}

	// Project Dependencies Sync
	extDeps, _ := dc.lib.ExtensionDependencies(cfg, false, true, true)
	needProjectSync := dc.doProjectDepsNeedSync(cfg, extDeps)

	if force || (!onlyDev && needProjectSync) {
		dc.lgr.StartTask("Syncing project dependencies")

		var extCoords []string
		var extProvidedCoords []string
		for _, dep := range cfg.Dependencies {
			if !strings.HasSuffix(dep, ".jar") && !strings.HasSuffix(dep, ".aar") {
				extCoords = append(extCoords, dep)
			}
		}
		for _, dep := range cfg.ProvidedDependencies {
			if !strings.HasSuffix(dep, ".jar") && !strings.HasSuffix(dep, ".aar") {
				extProvidedCoords = append(extProvidedCoords, dep)
			}
		}

		res := resolver.NewArtifactResolver(cfg.Repositories)
		defer res.CloseHttpConn()

		// Provided first
		providedMap := make(map[resolver.Scope][]string)
		providedMap[resolver.ScopeProvided] = extProvidedCoords
		if err := dc.syncArtifacts(res, dc.lib.ExtensionDepsBox, providedMap); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to sync extension provided deps: %v", err))
			return 1
		}

		// Compile second
		compileMap := make(map[resolver.Scope][]string)
		compileMap[resolver.ScopeCompile] = extCoords
		if err := dc.syncArtifacts(res, dc.lib.ExtensionDepsBox, compileMap); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to sync extension compile deps: %v", err))
			return 1
		}

		dc.lgr.StopTask(true)
	} else if !onlyDev {
		dc.lgr.StartTask("Syncing project dependencies")
		dc.lgr.StopTask(true)
	}

	// Update IDE Configuration
	dc.lgr.StartTask("Adding resolved dependencies to your IDE's lib index")

	extDeps, _ = dc.lib.ExtensionDependencies(cfg, false, true, true)
	var projectAars []string
	for _, art := range extDeps {
		if strings.HasSuffix(art.ArtifactFile, ".aar") {
			projectAars = append(projectAars, art.ArtifactFile)
		}
	}
	if len(projectAars) > 0 {
		if err := dc.lib.ExtractAars(projectAars); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to extract project AARs: %v", err))
			return 1
		}
	}

	providedList, _ = dc.lib.ProvidedDependencies(cfg)
	if err := dc.updateIntellijLibIndex(providedList, extDeps); err != nil {
		dc.lgr.StopTask(false)
		dc.lgr.Err(fmt.Sprintf("Failed to update IntelliJ library files: %v", err))
		return 1
	}

	if err := dc.updateEclipseClasspath(providedList, extDeps); err != nil {
		dc.lgr.StopTask(false)
		dc.lgr.Err(fmt.Sprintf("Failed to update Eclipse classpath: %v", err))
		return 1
	}

	dc.lgr.StopTask(true)
	return 0
}

func (dc *DepsCommand) syncArtifacts(res *resolver.ArtifactResolver, cacheBox *resolver.CacheBox, coords map[resolver.Scope][]string) error {
	for sc, cList := range coords {
		for _, coord := range cList {
			resolved, err := res.ResolveArtifact(coord, sc, nil)
			if err != nil {
				return err
			}

			// Download and Cache
			toPut := make(map[string]resolver.Artifact)
			for _, art := range resolved {
				cachedPath, err := res.DownloadArtifact(art)
				if err != nil {
					return err
				}
				art.ArtifactFile = cachedPath

				// Download sources as well
				res.DownloadSourcesJar(art)

				toPut[art.Coordinate] = art
			}

			if err := cacheBox.PutAll(toPut); err != nil {
				return err
			}
		}
	}
	return nil
}

func (dc *DepsCommand) doProjectDepsNeedSync(cfg *config.Config, projectDeps []resolver.Artifact) bool {
	if cfg == nil {
		return false
	}

	// Check if any remote dependency in config is missing from ExtensionDepsBox cache
	if dc.lib.ExtensionDepsBox != nil {
		for _, coord := range cfg.Dependencies {
			if strings.HasSuffix(coord, ".jar") || strings.HasSuffix(coord, ".aar") {
				continue
			}
			art, err := dc.lib.ExtensionDepsBox.Get(coord)
			if err != nil || art == nil {
				return true // missing from cache!
			}
		}
		for _, coord := range cfg.ProvidedDependencies {
			if strings.HasSuffix(coord, ".jar") || strings.HasSuffix(coord, ".aar") {
				continue
			}
			art, err := dc.lib.ExtensionDepsBox.Get(coord)
			if err != nil || art == nil {
				return true // missing from cache!
			}
		}
	} else {
		hasRemote := false
		for _, coord := range cfg.Dependencies {
			if !strings.HasSuffix(coord, ".jar") && !strings.HasSuffix(coord, ".aar") {
				hasRemote = true
				break
			}
		}
		for _, coord := range cfg.ProvidedDependencies {
			if !strings.HasSuffix(coord, ".jar") && !strings.HasSuffix(coord, ".aar") {
				hasRemote = true
				break
			}
		}
		if hasRemote {
			return true
		}
	}

	// Simple check: check if any required dependency file is missing on disk
	for _, art := range projectDeps {
		if !strings.HasSuffix(art.ArtifactFile, ".pom") {
			if _, err := os.Stat(art.ArtifactFile); os.IsNotExist(err) {
				return true
			}
		}
	}
	return false
}

func (dc *DepsCommand) updateEclipseClasspath(provided []resolver.Artifact, extension []resolver.Artifact) error {
	dotClasspathFile := filepath.Join(dc.fs.Cwd, ".classpath")
	if _, err := os.Stat(dotClasspathFile); os.IsNotExist(err) {
		return nil // Not an eclipse project
	}

	var classes []string
	var sources []string

	for _, art := range provided {
		jar, err := art.ClassesJar()
		if err == nil {
			classes = append(classes, jar)
			if art.SourcesJar != "" {
				sources = append(sources, art.SourcesJar)
			}
		}
	}

	for _, art := range extension {
		jar, err := art.ClassesJar()
		if err == nil {
			classes = append(classes, jar)
			if art.SourcesJar != "" {
				sources = append(sources, art.SourcesJar)
			}
		}
	}

	content := dotClasspath(classes, sources)
	return os.WriteFile(dotClasspathFile, []byte(content), 0644)
}

func (dc *DepsCommand) updateIntellijLibIndex(provided []resolver.Artifact, extension []resolver.Artifact) error {
	ideaDir := filepath.Join(dc.fs.Cwd, ".idea")
	if _, err := os.Stat(ideaDir); os.IsNotExist(err) {
		return nil // Not an IntelliJ project
	}

	// Create provided-deps.xml
	var providedJars []string
	var providedSources []string
	for _, art := range provided {
		jar, err := art.ClassesJar()
		if err == nil {
			providedJars = append(providedJars, jar)
			if art.SourcesJar != "" {
				providedSources = append(providedSources, art.SourcesJar)
			}
		}
	}

	libsDir := filepath.Join(ideaDir, "libraries")
	os.MkdirAll(libsDir, 0755)

	provFile := filepath.Join(libsDir, "provided-deps.xml")
	os.WriteFile(provFile, []byte(ijProvidedDepsXml(providedJars, providedSources)), 0644)

	libNames := []string{"deps", "provided-deps"}

	// Create XML for each project dependency
	for _, lib := range extension {
		cleanName := strings.NewReplacer(":", "_", ".", "_").Replace(lib.Coordinate)
		xmlFile := filepath.Join(libsDir, cleanName+".xml")

		cJar, err := lib.ClassesJar()
		if err != nil {
			continue
		}

		sourcesPart := ""
		if lib.SourcesJar != "" {
			sourcesPart = `<root url="jar://` + lib.SourcesJar + `!/" />`
		}

		content := `<component name="libraryTable">
  <library name="` + lib.Coordinate + `">
    <CLASSES>
      <root url="jar://` + cJar + `!/" />
    </CLASSES>
    <SOURCES>
      ` + sourcesPart + `
    </SOURCES>
    <JAVADOC />
  </library>
</component>
`
		os.WriteFile(xmlFile, []byte(content), 0644)
		libNames = append(libNames, lib.Coordinate)
	}

	// Update .iml file
	files, err := os.ReadDir(ideaDir)
	if err != nil {
		return err
	}

	var imlFile string
	for _, f := range files {
		if filepath.Ext(f.Name()) == ".iml" {
			imlFile = filepath.Join(ideaDir, f.Name())
			break
		}
	}

	if imlFile != "" {
		return os.WriteFile(imlFile, []byte(ijImlXml(libNames)), 0644)
	}

	return nil
}

// Tree connectors
const (
	ConnectorSibling     = "├─"
	ConnectorLastSibling = "└─"
	ConnectorChildDeps   = "┬"
	ConnectorHorizontal  = "─"
	ConnectorVertical    = "│"
	ConnectorEmpty       = " "
)

// RunTree displays the dependency hierarchy.
func (dc *DepsCommand) RunTree() int {
	cfg, err := config.LoadConfig(dc.fs.ConfigFile())
	if err != nil {
		dc.lgr.Err("Failed to load the config file aixfy.yml")
		return 1
	}

	// Print root directory name
	dc.lgr.Log(color.New(color.FgCyan, color.Bold).Sprint(filepath.Base(dc.fs.Cwd)))

	// Print local deps
	var directLocal []string
	var providedLocal []string
	for _, dep := range cfg.Dependencies {
		if strings.HasSuffix(dep, ".jar") || strings.HasSuffix(dep, ".aar") {
			directLocal = append(directLocal, dep)
		}
	}
	for _, dep := range cfg.ProvidedDependencies {
		if strings.HasSuffix(dep, ".jar") || strings.HasSuffix(dep, ".aar") {
			providedLocal = append(providedLocal, dep)
		}
	}

	remoteExtDepIndex, _ := dc.lib.ExtensionDependencies(cfg, false, true, false)
	noRemoteDeps := len(remoteExtDepIndex) == 0

	localGraph := dc.buildLocalDepGraph(directLocal, false, noRemoteDeps && len(providedLocal) == 0)
	if localGraph != "" {
		dc.lgr.Log(localGraph)
	}

	localProvGraph := dc.buildLocalDepGraph(providedLocal, true, noRemoteDeps)
	if localProvGraph != "" {
		dc.lgr.Log(localProvGraph)
	}

	// Print remote deps
	var requiredRemote []resolver.Artifact
	for _, art := range remoteExtDepIndex {
		isDirect := false
		for _, dep := range cfg.Dependencies {
			if dep == art.Coordinate {
				isDirect = true
				break
			}
		}
		for _, dep := range cfg.ProvidedDependencies {
			if dep == art.Coordinate {
				isDirect = true
				break
			}
		}
		if isDirect {
			requiredRemote = append(requiredRemote, art)
		}
	}

	alreadyPrinted := make(map[string]bool)

	for i, dep := range requiredRemote {
		isLast := i == len(requiredRemote)-1
		tree := dc.buildRemoteDepsGraph(dep, remoteExtDepIndex, isLast, "", alreadyPrinted)
		dc.lgr.Log(strings.TrimRight(tree, "\n"))
	}

	return 0
}

func (dc *DepsCommand) buildLocalDepGraph(deps []string, isProvided bool, isLastSection bool) string {
	var sb strings.Builder
	for i, dep := range deps {
		isLast := i == len(deps)-1 && isLastSection
		connector := ConnectorSibling
		if isLast {
			connector = ConnectorLastSibling
		}
		scope := "compile"
		if isProvided {
			scope = "provided"
		}
		fmt.Fprintf(&sb, "%s── %s %s\n", connector, color.BlueString(dep), color.New(color.FgHiBlack).Sprintf("(%s, local)", scope))
	}
	return sb.String()
}

func (dc *DepsCommand) buildRemoteDepsGraph(
	art resolver.Artifact,
	index []resolver.Artifact,
	isLast bool,
	prefix string,
	alreadyPrinted map[string]bool,
) string {
	connector := prefix
	if isLast {
		connector += ConnectorLastSibling
	} else {
		connector += ConnectorSibling
	}
	connector += ConnectorHorizontal

	hasDeps := len(art.Dependencies) > 0
	printKey := art.Coordinate + "@" + string(art.Scope)
	isPrinted := alreadyPrinted[printKey]

	if hasDeps && !isPrinted {
		connector += ConnectorChildDeps
	} else {
		connector += ConnectorHorizontal
	}
	connector += ConnectorEmpty

	var label string
	if art.Scope == resolver.ScopeRuntime {
		label = color.GreenString(art.GroupId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.GreenString(art.ArtifactId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.GreenString(art.VersionStr()) + color.New(color.FgHiBlack).Sprint(" (runtime)")
	} else if art.Scope == resolver.ScopeCompile {
		label = color.BlueString(art.GroupId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.BlueString(art.ArtifactId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.BlueString(art.VersionStr()) + color.New(color.FgHiBlack).Sprint(" (compile)")
	} else {
		label = color.MagentaString(art.GroupId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.MagentaString(art.ArtifactId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.MagentaString(art.VersionStr()) + color.New(color.FgHiBlack).Sprint(" (provided)")
	}

	connector += label

	if isPrinted && hasDeps {
		connector = color.New(color.Italic).Sprint(connector) + " " + color.New(color.Italic, color.FgHiBlack).Sprint("*")
	}
	connector += "\n"

	if isPrinted {
		return connector
	}

	alreadyPrinted[printKey] = true

	for i, childCoord := range art.Dependencies {
		childIsLast := i == len(art.Dependencies)-1
		
		newPrefix := prefix
		if isLast {
			newPrefix += ConnectorEmpty + "  "
		} else {
			newPrefix += ConnectorVertical + "  "
		}

		// Find child artifact in index
		var childArt *resolver.Artifact
		for idx := range index {
			if index[idx].Coordinate == childCoord {
				childArt = &index[idx]
				break
			}
		}

		if childArt != nil {
			connector += dc.buildRemoteDepsGraph(*childArt, index, childIsLast, newPrefix, alreadyPrinted)
		}
	}

	return connector
}
