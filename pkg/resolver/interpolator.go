package resolver

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// JavaSystemProperties mimics properties available in Maven.
type JavaSystemProperties struct {
	JavaVersion   string
	JavaHome      string
	OSName        string
	OSArch        string
	OSVersion     string
	FileSeparator string
	PathSeparator string
	LineSeparator string
	UserHome      string
	UserName      string
	UserDir       string
}

// resolveUserHome returns the home directory Maven's user.home
// needs, parameterised by GOOS (same pattern as
// ndkHostPrebuiltDirsFor in pkg/commands): on Windows it is
// %USERPROFILE% — never $HOME, which under Git Bash/MSYS2 is a
// Unix-style path (/c/Users/name) a JVM process cannot use as a
// home directory. os.UserHomeDir on Windows reads %USERPROFILE%
// (verified against Go 1.27.4's os/file.go), so the USERPROFILE
// branch below is exactly what it returns; it is read directly
// here so the Windows branch stays testable on Linux. The env
// vars are only the fallback when the primary lookup comes back
// empty.
func resolveUserHome(goos string) string {
	if goos == "windows" {
		if home := strings.TrimSpace(os.Getenv("USERPROFILE")); home != "" {
			return home
		}
	} else {
		// Unix (linux/darwin/android): $HOME is the home. The
		// fallback below (os.UserHomeDir) reads the HOST's home,
		// which on Windows is %USERPROFILE% — so a "linux"
		// lookup must not fall through to it while $HOME is set,
		// or the parameterised lookup returns the wrong OS's home.
		if home := strings.TrimSpace(os.Getenv("HOME")); home != "" {
			return home
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	if home := strings.TrimSpace(os.Getenv("HOME")); home != "" {
		return home
	}
	return strings.TrimSpace(os.Getenv("USERPROFILE"))
}

func NewJavaSystemProperties() JavaSystemProperties {
	return NewJavaSystemPropertiesFor(runtime.GOOS)
}

// NewJavaSystemPropertiesFor is NewJavaSystemProperties
// parameterised by GOOS, so the per-OS branches are unit-testable
// (the real function reads runtime.GOOS).
func NewJavaSystemPropertiesFor(goos string) JavaSystemProperties {
	isWindows := goos == "windows"
	fileSep := "/"
	pathSep := ":"
	lineSep := "\n"
	if isWindows {
		fileSep = "\\"
		pathSep = ";"
		lineSep = "\r\n"
	}

	userHome := resolveUserHome(goos)

	userName := os.Getenv("USER")
	if userName == "" {
		userName = os.Getenv("USERNAME")
	}

	userDir, _ := os.Getwd()

	return JavaSystemProperties{
		JavaVersion:   jdkVersionForActivation(),
		JavaHome:      os.Getenv("JAVA_HOME"),
		OSName:        mavenOSName(),
		OSArch:        mavenOSArch(),
		OSVersion:     mavenOSVersion(),
		FileSeparator: fileSep,
		PathSeparator: pathSep,
		LineSeparator: lineSep,
		UserHome:      userHome,
		UserName:      userName,
		UserDir:       userDir,
	}
}

func (jsp JavaSystemProperties) GetProperty(name string) string {
	switch name {
	case "java.version":
		return jsp.JavaVersion
	case "java.home":
		return jsp.JavaHome
	case "os.name":
		return jsp.OSName
	case "os.arch":
		return jsp.OSArch
	case "os.version":
		return jsp.OSVersion
	case "file.separator":
		return jsp.FileSeparator
	case "path.separator":
		return jsp.PathSeparator
	case "line.separator":
		return jsp.LineSeparator
	case "user.home":
		return jsp.UserHome
	case "user.name":
		return jsp.UserName
	case "user.dir":
		return jsp.UserDir
	default:
		return ""
	}
}

type ProjectContext struct {
	Pom         *Pom
	ParentChain []Pom
	Basedir     string
}

type PomInterpolator struct {
	MaxDepth         int
	SystemProperties JavaSystemProperties
}

func NewPomInterpolator() *PomInterpolator {
	return &PomInterpolator{
		MaxDepth:         10,
		SystemProperties: NewJavaSystemProperties(),
	}
}

func (pi *PomInterpolator) Interpolate(pom *Pom, parentChain []Pom, additionalProperties map[string]string, basedir string) *EffectivePom {
	// 1. Build property map
	props := pi.buildPropertyMap(pom, parentChain, additionalProperties)

	// 2. Build dependencyManagement
	mgmt := pi.buildDependencyManagement(pom, parentChain)

	ctx := &ProjectContext{
		Pom:         pom,
		ParentChain: parentChain,
		Basedir:     basedir,
	}

	// 3. Interpolate dependencies
	interpolatedDeps := make([]Dependency, len(pom.Dependencies))
	for i, d := range pom.Dependencies {
		interpolatedDeps[i] = pi.interpolateDependency(d, props, ctx)
	}

	// 4. Interpolate dependencyManagement
	interpolatedMgmt := make([]Dependency, len(mgmt))
	for i, d := range mgmt {
		interpolatedMgmt[i] = pi.interpolateDependency(d, props, ctx)
	}

	// 5. Interpolate fields
	groupId := pom.GroupID
	if groupId == "" && pom.Parent != nil {
		groupId = pom.Parent.GroupID
	}
	groupId = pi.interpolateValue(groupId, props, ctx)

	version := pom.Version
	if version == "" && pom.Parent != nil {
		version = pom.Parent.Version
	}
	version = pi.interpolateValue(version, props, ctx)

	name := pi.interpolateValue(pom.Name, props, ctx)
	description := pi.interpolateValue(pom.Description, props, ctx)
	url := pi.interpolateValue(pom.URL, props, ctx)

	interpolatedPom := *pom
	interpolatedPom.GroupID = groupId
	interpolatedPom.Version = version
	interpolatedPom.Name = name
	interpolatedPom.Description = description
	interpolatedPom.URL = url
	interpolatedPom.Dependencies = interpolatedDeps
	interpolatedPom.DependencyManagement = interpolatedMgmt

	return &EffectivePom{
		Pom:                  interpolatedPom,
		ParentChain:          parentChain,
		Properties:           props,
		DependencyManagement: interpolatedMgmt,
	}
}

func (pi *PomInterpolator) buildPropertyMap(pom *Pom, parentChain []Pom, additionalProperties map[string]string) PropertyMap {
	props := make(PropertyMap)

	// Additional properties first (lowest priority)
	for k, v := range additionalProperties {
		props[k] = v
	}

	// Parent properties
	for i := len(parentChain) - 1; i >= 0; i-- {
		for k, v := range parentChain[i].Properties {
			props[k] = v
		}
	}

	// Child properties (highest priority)
	for k, v := range pom.Properties {
		props[k] = v
	}

	return props
}

func (pi *PomInterpolator) buildDependencyManagement(pom *Pom, parentChain []Pom) []Dependency {
	var lists [][]Dependency

	// Parent management (most distant parent first)
	for i := len(parentChain) - 1; i >= 0; i-- {
		var filtered []Dependency
		for _, dep := range parentChain[i].DependencyManagement {
			if !dep.IsBomImport() {
				filtered = append(filtered, dep)
			}
		}
		lists = append(lists, filtered)
	}

	// Child management
	var child []Dependency
	for _, dep := range pom.DependencyManagement {
		if !dep.IsBomImport() {
			child = append(child, dep)
		}
	}
	lists = append(lists, child)

	return mergeManagementOrdered(lists...)
}

func (pi *PomInterpolator) interpolateDependency(dep Dependency, props PropertyMap, ctx *ProjectContext) Dependency {
	groupId := pi.interpolateValue(dep.GroupID, props, ctx)
	if groupId == "" {
		groupId = dep.GroupID
	}

	artifactId := pi.interpolateValue(dep.ArtifactID, props, ctx)
	if artifactId == "" {
		artifactId = dep.ArtifactID
	}

	version := pi.interpolateValue(dep.Version, props, ctx)
	depType := pi.interpolateValue(dep.Type, props, ctx)
	if depType == "" {
		depType = dep.Type
	}

	classifier := pi.interpolateValue(dep.Classifier, props, ctx)
	systemPath := pi.interpolateValue(dep.SystemPath, props, ctx)

	d := dep
	d.GroupID = groupId
	d.ArtifactID = artifactId
	d.Version = version
	d.Type = depType
	d.Classifier = classifier
	d.SystemPath = systemPath
	return d
}

func (pi *PomInterpolator) interpolateValue(val string, props PropertyMap, ctx *ProjectContext) string {
	if val == "" {
		return ""
	}
	if !strings.Contains(val, "$") {
		return val
	}
	resolving := make(map[string]bool)
	return pi.resolveProperties(val, props, ctx, resolving, 0)
}

func (pi *PomInterpolator) resolveProperties(val string, props PropertyMap, ctx *ProjectContext, resolving map[string]bool, depth int) string {
	if depth > pi.MaxDepth {
		return val
	}

	var out strings.Builder
	rest := val
	for {
		start := strings.Index(rest, "${")
		if start < 0 {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:start])
		// Find the matching close brace, counting nested ${...}
		// so a default like ${foo:-${bar}} parses whole instead
		// of stopping at the inner }.
		end := -1
		nest := 0
		for i := start; i < len(rest); i++ {
			if strings.HasPrefix(rest[i:], "${") {
				nest++
				i++
				continue
			}
			if rest[i] == '}' {
				nest--
				if nest == 0 {
					end = i
					break
				}
			}
		}
		if end < 0 {
			// Unclosed placeholder: leave the rest as-is.
			out.WriteString(rest[start:])
			return out.String()
		}
		propertyName := rest[start+2 : end]

		if resolving[propertyName] {
			out.WriteString(rest[start : end+1])
			rest = rest[end+1:]
			continue
		}

		resolving[propertyName] = true
		resolved, ok := pi.resolveProperty(propertyName, props, ctx, resolving, depth+1)
		delete(resolving, propertyName)

		if ok {
			out.WriteString(resolved)
		} else {
			out.WriteString(rest[start : end+1])
		}
		rest = rest[end+1:]
	}
}

// resolveProperty resolves one property name. The second result
// reports whether the property resolved at all — it is not the
// value: an explicitly empty property (e.g. <foo></foo> in
// <properties>) IS resolved, to "" (D-P2-15). The old string-only
// return let resolveProperties treat "" as "unresolved" and
// re-emit the literal ${foo}, so a dep version of "${foo}" with an
// empty foo failed instead of resolving empty.
func (pi *PomInterpolator) resolveProperty(name string, props PropertyMap, ctx *ProjectContext, resolving map[string]bool, depth int) (string, bool) {
	// Maven default syntax ${foo:-default}: the default applies when
	// foo is absent (mirroring interpolateVersionPass in resolver.go).
	// Split before any lookup so "foo:-default" is never treated as
	// a property literally named "foo:-default".
	def, hasDefault := "", false
	if idx := strings.Index(name, ":-"); idx >= 0 {
		name, def, hasDefault = name[:idx], name[idx+2:], true
	}
	// A property name may itself contain a placeholder ("${a${b}}"):
	// resolve the inner one first, as Maven does.
	if strings.Contains(name, "${") {
		name = pi.resolveProperties(name, props, ctx, resolving, depth)
	}
	defaultValue := func() (string, bool) {
		if !hasDefault {
			return "", false
		}
		if strings.Contains(def, "$") {
			return pi.resolveProperties(def, props, ctx, resolving, depth), true
		}
		return def, true
	}

	// 1. Check user-defined properties
	if val, ok := props[name]; ok {
		// Present with an empty value is resolved-empty — except
		// under ${foo:-default}, where Maven's ":-" means the
		// default applies when the value is unset OR empty.
		if val == "" {
			if hasDefault {
				return defaultValue()
			}
			return "", true
		}
		if strings.Contains(val, "$") {
			return pi.resolveProperties(val, props, ctx, resolving, depth), true
		}
		return val, true
	}

	// 2. Check project.* properties
	if strings.HasPrefix(name, "project.") && ctx != nil {
		projProp := pi.resolveProjectProperty(name, ctx)
		if projProp != "" {
			if strings.Contains(projProp, "$") {
				return pi.resolveProperties(projProp, props, ctx, resolving, depth), true
			}
			return projProp, true
		}
	}

	// 3. Check pom.* properties (alias for project.*)
	if strings.HasPrefix(name, "pom.") && ctx != nil {
		aliasName := "project." + name[4:]
		projProp := pi.resolveProjectProperty(aliasName, ctx)
		if projProp != "" {
			return projProp, true
		}
	}

	// 4. Check Java system properties
	if val := pi.SystemProperties.GetProperty(name); val != "" {
		return val, true
	}

	// 5. Check env.* properties
	if strings.HasPrefix(name, "env.") {
		if val, ok := os.LookupEnv(name[4:]); ok {
			// Set-but-empty is resolved-empty, as in step 1 —
			// except under ${env.FOO:-default}, where the
			// default applies to an empty value too.
			if val == "" && hasDefault {
				return defaultValue()
			}
			return val, true
		}
		return defaultValue()
	}

	return defaultValue()
}

func (pi *PomInterpolator) resolveProjectProperty(name string, ctx *ProjectContext) string {
	pom := ctx.Pom
	parent := pom.Parent

	switch name {
	case "project.groupId":
		if pom.GroupID != "" {
			return pom.GroupID
		}
		if parent != nil {
			return parent.GroupID
		}
	case "project.artifactId":
		return pom.ArtifactID
	case "project.version":
		if pom.Version != "" {
			return pom.Version
		}
		if parent != nil {
			return parent.Version
		}
	case "project.packaging":
		return pom.Packaging
	case "project.name":
		return pom.Name
	case "project.description":
		return pom.Description
	case "project.url":
		return pom.URL
	case "project.basedir":
		return ctx.Basedir
	case "project.build.directory":
		if ctx.Basedir != "" {
			return filepath.Join(ctx.Basedir, "target")
		}
	case "project.build.outputDirectory":
		if ctx.Basedir != "" {
			return filepath.Join(ctx.Basedir, "target", "classes")
		}
	case "project.build.sourceDirectory":
		if ctx.Basedir != "" {
			return filepath.Join(ctx.Basedir, "src", "main", "java")
		}
	case "project.build.testSourceDirectory":
		if ctx.Basedir != "" {
			return filepath.Join(ctx.Basedir, "src", "test", "java")
		}
	case "project.parent.groupId":
		if parent != nil {
			return parent.GroupID
		}
	case "project.parent.artifactId":
		if parent != nil {
			return parent.ArtifactID
		}
	case "project.parent.version":
		if parent != nil {
			return parent.Version
		}
	}
	return ""
}

// DependencyManagementApplier fills defaults from dependencyManagement block.
type DependencyManagementApplier struct{}

func (dma DependencyManagementApplier) Apply(dependencies []Dependency, management []Dependency) []Dependency {
	mgmtMap := make(map[string]Dependency)
	for _, m := range management {
		// R2-R11: an import-scoped management entry is a BOM
		// import, not a dependency default — Maven never applies
		// it to a regular dependency. A preserved parent import
		// entry must not set scope=import on a pom-typed dep,
		// which would drop it from the closure at the scope
		// filter. The version still resolves through
		// resolveCoordVersion, which consults management
		// directly.
		if m.IsBomImport() {
			continue
		}
		mgmtMap[m.ConflictKey()] = m
	}

	res := make([]Dependency, len(dependencies))
	for i, dep := range dependencies {
		managed, ok := mgmtMap[dep.ConflictKey()]
		if !ok {
			res[i] = dep
			continue
		}

		// Apply management
		merged := dep
		if merged.Version == "" {
			merged.Version = managed.Version
		}
		if merged.Type == "" || merged.Type == "jar" {
			merged.Type = managed.Type
		}
		if merged.Classifier == "" {
			merged.Classifier = managed.Classifier
		}
		if !merged.ScopeExplicit {
			merged.Scope = managed.Scope
			merged.ScopeExplicit = managed.ScopeExplicit
			merged.ScopeStr = managed.ScopeStr
		}
		if merged.SystemPath == "" {
			merged.SystemPath = managed.SystemPath
		}
		// Merge exclusions
		merged.Exclusions = append(merged.Exclusions, managed.Exclusions...)
		res[i] = merged
	}

	return res
}
