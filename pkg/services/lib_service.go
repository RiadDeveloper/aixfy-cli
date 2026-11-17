package services

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

const (
	AIXFYApCoord = "io.github.aixfy:processor:" + utils.AnnotationProcVersion
	R8Coord      = "com.android.tools:r8:8.2.42"
	PgCoord      = "com.guardsquare:proguard-base:7.2.2"
	DesugarCoord = "io.github.RiadDeveloper:desugar:1.0.0"

	// AixfyC — our custom Kotlin compiler driver.
	// Update AixfycVersion to ship a new driver build.
	// Update KotlinEngineVersion to change the underlying Kotlin compiler engine.
	// Both versions are fully independent of each other.
	AixfycVersion       = "1.0.0"
	KotlinEngineVersion = "1.9.24"
)

const KotlinGroupId = "org.jetbrains.kotlin"

type LibService struct {
	fs                 *FileService
	lgr                *Logger
	Ai2ProvidedDepsBox *resolver.CacheBox
	BuildLibsBox       *resolver.CacheBox
	ExtensionDepsBox   *resolver.CacheBox
}

func NewLibService(fs *FileService, lgr *Logger) (*LibService, error) {
	cacheDir := filepath.Join(fs.AIXFYHomeDir, "cache")
	if localCache, ok := fs.ResolveLibPath("cache"); ok {
		cacheDir = localCache
	}

	providedBox, err := resolver.OpenCacheBox(cacheDir, utils.ProvidedDepsBoxName)
	if err != nil {
		return nil, err
	}

	buildLibsBox, err := resolver.OpenCacheBox(cacheDir, utils.BuildLibsBoxName)
	if err != nil {
		return nil, err
	}

	var extBox *resolver.CacheBox
	configFile := fs.ConfigFile()
	if _, err := os.Stat(configFile); err == nil {
		extBox, err = resolver.OpenCacheBox(fs.DotAIXFYDir(), utils.ExtensionDepsBoxName)
		if err != nil {
			return nil, err
		}
	}

	return &LibService{
		fs:                 fs,
		lgr:                lgr,
		Ai2ProvidedDepsBox: providedBox,
		BuildLibsBox:       buildLibsBox,
		ExtensionDepsBox:   extBox,
	}, nil
}

func (ls *LibService) AndroidJarPath() (string, error) {
	// 1. Try to find the exact SDK version folder (e.g. android/android-33/android.jar)
	exactPath := filepath.Join("android", "android-"+utils.AndroidPlatformSdkVersion, "android.jar")
	if path, err := ls.fs.ResolveFilePath(exactPath); err == nil {
		return path, nil
	}

	// 2. Try any folder under android/ (e.g. android/android-35/android.jar)
	parentDir, err := ls.fs.ResolveFilePath("android")
	if err == nil {
		entries, err := os.ReadDir(parentDir)
		if err == nil {
			for _, entry := range entries {
				if entry.IsDir() && strings.HasPrefix(entry.Name(), "android-") {
					candidate := filepath.Join(parentDir, entry.Name(), "android.jar")
					if _, err := os.Stat(candidate); err == nil {
						return candidate, nil
					}
				}
			}
		}
	}

	// 3. Fallback: check legacy path libs/android-33.jar
	if path, err := ls.fs.ResolveFilePath("libs", "android-"+utils.AndroidPlatformSdkVersion+".jar"); err == nil {
		return path, nil
	}

	// 4. Fallback: check appinventor/android-33.jar (or libs/)
	if path, err := ls.fs.ResolveFilePath("appinventor", "android-"+utils.AndroidPlatformSdkVersion+".jar"); err == nil {
		return path, nil
	}

	return "", fmt.Errorf("unable to locate android.jar (tried SDK %s)", utils.AndroidPlatformSdkVersion)
}

func (ls *LibService) ProvidedDependencies(cfg *config.Config) ([]resolver.Artifact, error) {
	var local []resolver.Artifact

	// Determine the appinventor libraries folder
	appinventorDir, err := ls.fs.ResolveFilePath("appinventor")
	if err != nil {
		// Fallback to legacy "libs" directory
		appinventorDir, _ = ls.fs.ResolveFilePath("libs")
	}

	var appinventorFiles []string
	if appinventorDir != "" {
		entries, err := os.ReadDir(appinventorDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					ext := strings.ToLower(filepath.Ext(entry.Name()))
					if (ext == ".jar" || ext == ".aar") && !strings.HasPrefix(entry.Name(), "android-") {
						appinventorFiles = append(appinventorFiles, entry.Name())
					}
				}
			}
		}
	}

	for _, f := range appinventorFiles {
		ext := strings.TrimPrefix(filepath.Ext(f), ".")
		local = append(local, resolver.Artifact{
			Coordinate:   f,
			Scope:        resolver.ScopeProvided,
			ArtifactFile: filepath.Join(appinventorDir, f),
			Packaging:    ext,
			Dependencies: []string{},
		})
	}

	// Resolve the Android.jar file
	androidJar, err := ls.AndroidJarPath()
	if err == nil && androidJar != "" {
		local = append(local, resolver.Artifact{
			Coordinate:   filepath.Base(androidJar),
			Scope:        resolver.ScopeProvided,
			ArtifactFile: androidJar,
			Packaging:    "jar",
			Dependencies: []string{},
		})
	}

	// Fetch cached provided deps
	var cached []resolver.Artifact
	for _, key := range ls.Ai2ProvidedDepsBox.Keys() {
		art, err := ls.Ai2ProvidedDepsBox.Get(key)
		if err == nil && art != nil {
			ls.adjustArtifactPaths(art)
			cached = append(cached, *art)
		}
	}

	if cfg == nil {
		return append(cached, local...), nil
	}

	// Fetch extension remote provided dependencies
	var extProvided []resolver.Artifact
	if ls.ExtensionDepsBox != nil {
		for _, depCoord := range cfg.ProvidedDependencies {
			if strings.HasSuffix(depCoord, ".jar") || strings.HasSuffix(depCoord, ".aar") {
				continue // handled as local jar/aar
			}
			art, err := ls.ExtensionDepsBox.Get(depCoord)
			if err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				extProvided = append(extProvided, *art)
			}
		}
		for _, depCoord := range cfg.CompileTime {
			if strings.HasSuffix(depCoord, ".jar") || strings.HasSuffix(depCoord, ".aar") {
				continue // handled as local jar/aar
			}
			art, err := ls.ExtensionDepsBox.Get(depCoord)
			if err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				extProvided = append(extProvided, *art)
			}
		}
	}

	// Local provided deps in cfg
	for _, dep := range cfg.ProvidedDependencies {
		if strings.HasSuffix(dep, ".jar") || strings.HasSuffix(dep, ".aar") {
			ext := strings.TrimPrefix(filepath.Ext(dep), ".")
			extProvided = append(extProvided, resolver.Artifact{
				Coordinate:   dep,
				Scope:        resolver.ScopeProvided,
				ArtifactFile: filepath.Join(ls.fs.LocalDepsDir(), dep),
				Packaging:    ext,
				Dependencies: []string{},
			})
		}
	}
	for _, dep := range cfg.CompileTime {
		if strings.HasSuffix(dep, ".jar") || strings.HasSuffix(dep, ".aar") {
			ext := strings.TrimPrefix(filepath.Ext(dep), ".")
			extProvided = append(extProvided, resolver.Artifact{
				Coordinate:   dep,
				Scope:        resolver.ScopeProvided,
				ArtifactFile: filepath.Join(ls.fs.LocalDepsDir(), dep),
				Packaging:    ext,
				Dependencies: []string{},
			})
		}
	}

	return append(append(cached, extProvided...), local...), nil
}

func (ls *LibService) ExtensionDependencies(
	cfg *config.Config,
	includeAi2ProvidedDeps bool,
	includeProjectProvidedDeps bool,
	includeLocal bool,
) ([]resolver.Artifact, error) {
	var results []resolver.Artifact

	// Load all cached deps
	var allExtRemote []resolver.Artifact
	if ls.ExtensionDepsBox != nil {
		for _, key := range ls.ExtensionDepsBox.Keys() {
			art, err := ls.ExtensionDepsBox.Get(key)
			if err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				allExtRemote = append(allExtRemote, *art)
			}
		}
	}

	requiredMap := make(map[string]resolver.Artifact)
	requiredProvidedMap := make(map[string]resolver.Artifact)

	if cfg != nil && cfg.Resolver == "gradle" {
		for _, art := range allExtRemote {
			if art.Scope == resolver.ScopeProvided {
				requiredProvidedMap[art.Coordinate] = art
			} else {
				requiredMap[art.Coordinate] = art
			}
		}
	} else {
		// Direct dependencies
		var direct []resolver.Artifact
		for _, coord := range cfg.Dependencies {
			if strings.HasSuffix(coord, ".jar") || strings.HasSuffix(coord, ".aar") {
				continue // skip local
			}
			for _, art := range allExtRemote {
				if art.Coordinate == coord {
					direct = append(direct, art)
					break
				}
			}
		}
		ls.collectRequiredDeps(allExtRemote, direct, requiredMap)

		// Direct project provided dependencies
		var directProvided []resolver.Artifact
		for _, coord := range cfg.ProvidedDependencies {
			if strings.HasSuffix(coord, ".jar") || strings.HasSuffix(coord, ".aar") {
				continue
			}
			for _, art := range allExtRemote {
				if art.Coordinate == coord {
					directProvided = append(directProvided, art)
					break
				}
			}
		}
		for _, coord := range cfg.CompileTime {
			if strings.HasSuffix(coord, ".jar") || strings.HasSuffix(coord, ".aar") {
				continue
			}
			for _, art := range allExtRemote {
				if art.Coordinate == coord {
					directProvided = append(directProvided, art)
					break
				}
			}
		}
		ls.collectRequiredDeps(allExtRemote, directProvided, requiredProvidedMap)
	}

	var required []resolver.Artifact
	for _, art := range requiredMap {
		required = append(required, art)
	}

	var requiredProjectProvided []resolver.Artifact
	for _, art := range requiredProvidedMap {
		requiredProjectProvided = append(requiredProjectProvided, art)
	}

	// Local JARs/AARs
	var local []resolver.Artifact
	var localAars []string
	if includeLocal {
		for _, dep := range cfg.Dependencies {
			if strings.HasSuffix(dep, ".jar") || strings.HasSuffix(dep, ".aar") {
				ext := strings.TrimPrefix(filepath.Ext(dep), ".")
				localPath := filepath.Join(ls.fs.LocalDepsDir(), dep)
				local = append(local, resolver.Artifact{
					Coordinate:   dep,
					Scope:        resolver.ScopeCompile,
					ArtifactFile: localPath,
					Packaging:    ext,
					Dependencies: []string{},
				})

				if ext == "aar" {
					localAars = append(localAars, localPath)
				}
			}
		}

		// Extract local AARs
		if len(localAars) > 0 {
			if err := ls.ExtractAars(localAars); err != nil {
				return nil, err
			}
		}
	}

	results = append(results, required...)
	if includeLocal {
		results = append(results, local...)
	}
	if includeAi2ProvidedDeps {
		ai2Prov, err := ls.ProvidedDependencies(cfg)
		if err == nil {
			results = append(results, ai2Prov...)
		}
	}
	if includeProjectProvidedDeps {
		results = append(results, requiredProjectProvided...)
	}

	// The required maps above iterate in Go's random map order, so
	// the result order changed on every run — and with it the merge
	// order, AndroidRuntime.jar, the DEX output and the libraries
	// list, breaking reproducible builds on any project with more
	// than a couple of dependencies. Sort by coordinate (then file)
	// so every caller sees the same order every time.
	sort.Slice(results, func(i, j int) bool {
		if results[i].Coordinate != results[j].Coordinate {
			return results[i].Coordinate < results[j].Coordinate
		}
		return results[i].ArtifactFile < results[j].ArtifactFile
	})

	return results, nil
}

func (ls *LibService) collectRequiredDeps(
	all []resolver.Artifact,
	direct []resolver.Artifact,
	collected map[string]resolver.Artifact,
) {
	for _, art := range direct {
		if _, exists := collected[art.Coordinate]; exists {
			continue
		}
		collected[art.Coordinate] = art

		var childDeps []resolver.Artifact
		for _, childCoord := range art.Dependencies {
			for _, item := range all {
				if item.Coordinate == childCoord {
					childDeps = append(childDeps, item)
					break
				}
			}
		}
		ls.collectRequiredDeps(all, childDeps, collected)
	}
}

func (ls *LibService) ExtractAars(aars []string) error {
	for _, aar := range aars {
		var dest string
		// Local AARs extracted under .AIXFY/build/extracted-aars/<aar_name>
		// Remote AARs extracted in their own path directory
		if strings.HasPrefix(aar, ls.fs.LocalDepsDir()) {
			name := strings.TrimSuffix(filepath.Base(aar), filepath.Ext(aar))
			dest = filepath.Join(ls.fs.BuildAarsDir(), name)
		} else {
			name := strings.TrimSuffix(filepath.Base(aar), filepath.Ext(aar))
			dest = filepath.Join(filepath.Dir(aar), name)
		}

		if _, err := os.Stat(dest); os.IsNotExist(err) {
			if err := utils.Unzip(aar, dest); err != nil {
				return err
			}
		}
	}
	return nil
}

func (ls *LibService) BuildLibArtifacts() ([]resolver.Artifact, error) {
	var res []resolver.Artifact
	for _, key := range ls.BuildLibsBox.Keys() {
		art, err := ls.BuildLibsBox.Get(key)
		if err == nil && art != nil {
			ls.adjustArtifactPaths(art)
			res = append(res, *art)
		}
	}
	return res, nil
}

func (ls *LibService) findArtifact(box *resolver.CacheBox, coord string) (*resolver.Artifact, error) {
	art, err := box.Get(coord)
	if err != nil || art == nil {
		ls.lgr.Err(fmt.Sprintf("Unable to find a required library in cache: %s", coord))
		ls.lgr.Log("Try running `aixfy sync`", color.GreenString("help  "))
		return nil, fmt.Errorf("missing library in cache: %s", coord)
	}
	ls.adjustArtifactPaths(art)
	return art, nil
}

func (ls *LibService) ProcessorJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "aixfy-processor.jar"); err == nil {
		return path, nil
	}
	art, err := ls.findArtifact(ls.BuildLibsBox, AIXFYApCoord)
	if err != nil {
		return "", err
	}
	return art.ClassesJar()
}

func (ls *LibService) R8Jar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "d8.jar"); err == nil {
		return path, nil
	}
	if path, err := ls.fs.ResolveFilePath("tools", "r8.jar"); err == nil {
		return path, nil
	}
	art, err := ls.findArtifact(ls.BuildLibsBox, R8Coord)
	if err != nil {
		return "", err
	}
	return art.ClassesJar()
}

func (ls *LibService) JetifierJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "jetifier.jar"); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("jetifier library is absent")
}

// AixfycJar returns the path to our custom AixfyC Kotlin compiler driver JAR (kotlin-compiler-<version>.jar).
//
// AixfyC is the Kotlin compiler driver built and owned by the Aixfy project.
// It is now a fat JAR containing the entire Kotlin compiler engine.
// Source lives at:  aixfy-kotlin-compiler/src/...
// Output lives at:  lib/kotlin-compiler/kotlin-compiler-<version>.jar
func (ls *LibService) AixfycJar() (string, error) {
	// Primary: versioned path lib/kotlin-compiler/kotlin-compiler-<version>.jar
	if path, err := ls.fs.ResolveFilePath("kotlin-compiler", "kotlin-compiler-"+KotlinEngineVersion+".jar"); err == nil {
		return path, nil
	}
	// Fallback: unversioned lib/kotlin-compiler/kotlin-compiler.jar
	if path, err := ls.fs.ResolveFilePath("kotlin-compiler", "kotlin-compiler.jar"); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("kotlin-compiler-%s.jar not found (expected at lib/kotlin-compiler/)", KotlinEngineVersion)
}

func (ls *LibService) PgJars() ([]string, error) {
	if dir, err := ls.fs.ResolveFilePath("proguard"); err == nil {
		var jars []string
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jar") {
					jars = append(jars, filepath.Join(dir, entry.Name()))
				}
			}
		}
		if len(jars) > 0 {
			return jars, nil
		}
	}
	if path, err := ls.fs.ResolveFilePath("tools", "proguard.jar"); err == nil {
		return []string{path}, nil
	}

	art, err := ls.findArtifact(ls.BuildLibsBox, PgCoord)
	if err != nil {
		return nil, err
	}
	all, _ := ls.BuildLibArtifacts()
	idx := ls.buildClasspathIndex(all)
	return art.ClasspathJars(idx), nil
}

func (ls *LibService) DesugarJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "aixfy-desugar.jar"); err == nil {
		return path, nil
	}
	art, err := ls.findArtifact(ls.BuildLibsBox, DesugarCoord)
	if err != nil {
		return "", err
	}
	return art.ClassesJar()
}

func (ls *LibService) RelocatorJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "aixfy-relocator.jar"); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("aixfy-relocator.jar not found (expected at lib/tools/)")
}

func (ls *LibService) HasLocalKotlin(ktVersion string) bool {
	if jar, err := ls.AixfycJar(); err == nil && jar != "" {
		return true
	}
	_, err := ls.getKotlinLibDir(ktVersion)
	return err == nil
}

func (ls *LibService) getKotlinLibDir(ktVersion string) (string, error) {
	exactPath := filepath.Join("compilers", "kotlinc", ktVersion, "lib")
	if dir, err := ls.fs.ResolveFilePath(exactPath); err == nil {
		return dir, nil
	}

	if dir, err := ls.fs.ResolveFilePath("compilers", "kotlinc", "lib"); err == nil {
		return dir, nil
	}

	parentDir, err := ls.fs.ResolveFilePath("compilers", "kotlinc")
	if err == nil {
		entries, err := os.ReadDir(parentDir)
		if err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					candidate := filepath.Join(parentDir, entry.Name(), "lib")
					if _, err := os.Stat(candidate); err == nil {
						return candidate, nil
					}
				}
			}
		}
	}

	return "", fmt.Errorf("unable to locate Kotlin compiler libraries")
}

func (ls *LibService) KotlinRuntimeJars(ktVersion string) ([]string, error) {
	var jars []string
	if libDir, err := ls.getKotlinLibDir(ktVersion); err == nil {
		stdlib := filepath.Join(libDir, "kotlin-stdlib.jar")
		annotations := filepath.Join(libDir, "annotations-13.0.jar")
		if _, err := os.Stat(stdlib); err == nil {
			jars = append(jars, stdlib)
		}
		if _, err := os.Stat(annotations); err == nil {
			jars = append(jars, annotations)
		}
		if len(jars) > 0 {
			return jars, nil
		}
	}

	// Fallback to checking caches
	coord := "org.jetbrains.kotlin:kotlin-stdlib:" + ktVersion
	if art, err := ls.BuildLibsBox.Get(coord); err == nil && art != nil {
		ls.adjustArtifactPaths(art)
		if cJar, err := art.ClassesJar(); err == nil && cJar != "" {
			jars = append(jars, cJar)
			return jars, nil
		}
	}
	if ls.ExtensionDepsBox != nil {
		if art, err := ls.ExtensionDepsBox.Get(coord); err == nil && art != nil {
			ls.adjustArtifactPaths(art)
			if cJar, err := art.ClassesJar(); err == nil && cJar != "" {
				jars = append(jars, cJar)
				return jars, nil
			}
		}
	}

	return nil, fmt.Errorf("unable to locate Kotlin runtime libraries")
}

func (ls *LibService) KotlincJars(ktVersion string) ([]string, error) {
	if libDir, err := ls.getKotlinLibDir(ktVersion); err == nil {
		var jars []string
		entries, err := os.ReadDir(libDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jar") {
					jars = append(jars, filepath.Join(libDir, entry.Name()))
				}
			}
		}
		if len(jars) > 0 {
			return jars, nil
		}
	}

	coord := KotlinGroupId + ":kotlin-compiler-embeddable:" + ktVersion
	art, err := ls.findArtifact(ls.BuildLibsBox, coord)
	if err != nil {
		return nil, err
	}
	all, _ := ls.BuildLibArtifacts()
	idx := ls.buildClasspathIndex(all)
	return art.ClasspathJars(idx), nil
}

func (ls *LibService) KaptJars(ktVersion string) ([]string, error) {
	if libDir, err := ls.getKotlinLibDir(ktVersion); err == nil {
		kaptPath := filepath.Join(libDir, "kotlin-annotation-processing.jar")
		if _, err := os.Stat(kaptPath); err == nil {
			return []string{kaptPath}, nil
		}
		entries, err := os.ReadDir(libDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() && strings.Contains(strings.ToLower(entry.Name()), "annotation") && strings.HasSuffix(entry.Name(), ".jar") {
					return []string{filepath.Join(libDir, entry.Name())}, nil
				}
			}
		}
	}

	coord := KotlinGroupId + ":kotlin-annotation-processing-embeddable:" + ktVersion
	art, err := ls.findArtifact(ls.BuildLibsBox, coord)
	if err != nil {
		return nil, err
	}
	all, _ := ls.BuildLibArtifacts()
	idx := ls.buildClasspathIndex(all)
	return art.ClasspathJars(idx), nil
}

func (ls *LibService) buildClasspathIndex(all []resolver.Artifact) map[string]*resolver.Artifact {
	idx := make(map[string]*resolver.Artifact)
	for i := range all {
		idx[all[i].Coordinate] = &all[i]
	}
	if ls.Ai2ProvidedDepsBox != nil {
		for _, key := range ls.Ai2ProvidedDepsBox.Keys() {
			if art, err := ls.Ai2ProvidedDepsBox.Get(key); err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				idx[art.Coordinate] = art
			}
		}
	}
	return idx
}

func (ls *LibService) adjustArtifactPaths(art *resolver.Artifact) {
	if art == nil {
		return
	}

	// Check if local lib exists
	if _, ok := ls.fs.ResolveLibPath(); !ok {
		return // not in local lib mode
	}

	// We resolve where the local lib root is
	libRoot, _ := ls.fs.ResolveLibPath()

	adjustPath := func(path string) string {
		if path == "" {
			return ""
		}

		// Find folder name like "repository", "libs", "tools", "cache", "appinventor" in the path
		parts := []string{"repository", "libs", "tools", "cache", "appinventor"}
		for _, part := range parts {
			// Check if the path contains "/part/" or "\part\"
			sepPart := string(filepath.Separator) + part + string(filepath.Separator)
			idx := strings.Index(path, sepPart)
			if idx != -1 {
				return filepath.Join(libRoot, path[idx+1:])
			}

			// Fallback: check with forward slash just in case
			forwardSepPart := "/" + part + "/"
			idx = strings.Index(path, forwardSepPart)
			if idx != -1 {
				return filepath.Join(libRoot, filepath.FromSlash(path[idx+1:]))
			}
		}

		return path
	}

	art.ArtifactFile = adjustPath(art.ArtifactFile)
	art.SourcesJar = adjustPath(art.SourcesJar)
}
