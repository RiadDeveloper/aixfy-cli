package resolver

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/net/html/charset"
)

type DependencyScope string

const (
	ScopeCompileMediated  DependencyScope = "compile"
	ScopeRuntimeMediated  DependencyScope = "runtime"
	ScopeProvidedMediated DependencyScope = "provided"
	ScopeTestMediated     DependencyScope = "test"
	ScopeSystemMediated   DependencyScope = "system"
	ScopeImportMediated   DependencyScope = "import"
)

func ParseDependencyScope(s string) DependencyScope {
	switch strings.ToLower(s) {
	case "compile":
		return ScopeCompileMediated
	case "runtime":
		return ScopeRuntimeMediated
	case "provided":
		return ScopeProvidedMediated
	case "test":
		return ScopeTestMediated
	case "system":
		return ScopeSystemMediated
	case "import":
		return ScopeImportMediated
	default:
		return ScopeCompileMediated // Default scope in Maven
	}
}

// Exclusion represents Maven transitives exclusions.
type Exclusion struct {
	XMLName    xml.Name `xml:"exclusion"`
	GroupID    string   `xml:"groupId"`
	ArtifactID string   `xml:"artifactId"`
}

// Dependency represents a POM dependency coordinate.
type Dependency struct {
	XMLName       xml.Name        `xml:"dependency"`
	GroupID       string          `xml:"groupId"`
	ArtifactID    string          `xml:"artifactId"`
	Version       string          `xml:"version,omitempty"`
	Type          string          `xml:"type,omitempty"`
	Classifier    string          `xml:"classifier,omitempty"`
	ScopeStr      string          `xml:"scope,omitempty"`
	Scope         DependencyScope `xml:"-"`
	ScopeExplicit bool            `xml:"-"`
	SystemPath    string          `xml:"systemPath,omitempty"`
	Optional      bool            `xml:"optional,omitempty"`
	Exclusions    []Exclusion     `xml:"exclusions>exclusion,omitempty"`
}

func (d *Dependency) ConflictKey() string {
	// Unified with ArtifactCoordinate.ConflictKey: group:artifact:
	// type[:classifier]. The audit's type-ignoring option
	// (g:a:classifier) was NOT taken: Maven matches
	// dependencyManagement by group:artifact:type:classifier, and
	// the pinned management-applier test requires a differently
	// typed (aar) management entry not to apply to a jar
	// dependency. So the one definition used in both places is
	// the type-inclusive one (the audit's stated alternative).
	classifierPart := ""
	if d.Classifier != "" {
		classifierPart = ":" + d.Classifier
	}
	typ := d.Type
	if typ == "" {
		typ = "jar"
	}
	return d.GroupID + ":" + d.ArtifactID + ":" + typ + classifierPart
}

func (d *Dependency) IsBomImport() bool {
	return d.Type == "pom" && d.Scope == ScopeImportMediated
}

func (d *Dependency) CopyWith(scope DependencyScope) Dependency {
	copied := *d
	copied.Scope = scope
	copied.ScopeStr = string(scope)
	return copied
}

// ParentRef points to the parent POM. RelativePath is a *string so an
// explicitly empty <relativePath/> (Maven: "do not look on the
// filesystem") is distinguishable from an absent element (Maven
// default ../pom.xml): nil means absent, non-nil "" means disabled.
type ParentRef struct {
	GroupID      string  `xml:"groupId"`
	ArtifactID   string  `xml:"artifactId"`
	Version      string  `xml:"version"`
	RelativePath *string `xml:"relativePath,omitempty"`
}

// ProfileActivation mirrors Maven's <activation>: a profile applies
// only when all of its conditions hold (an empty activation means the
// profile is inactive unless activeByDefault).
type ProfileActivation struct {
	ActiveByDefault bool             `xml:"activeByDefault,omitempty"`
	JDK             string           `xml:"jdk,omitempty"`
	OS              *ProfileOS       `xml:"os,omitempty"`
	Property        *ProfileProperty `xml:"property,omitempty"`
	File            *ProfileFile     `xml:"file,omitempty"`
}

// ProfileOS mirrors Maven's <activation><os>.
type ProfileOS struct {
	Name    string `xml:"name,omitempty"`
	Family  string `xml:"family,omitempty"`
	Arch    string `xml:"arch,omitempty"`
	Version string `xml:"version,omitempty"`
}

// ProfileProperty mirrors Maven's <activation><property>.
type ProfileProperty struct {
	Name  string `xml:"name,omitempty"`
	Value string `xml:"value,omitempty"`
}

// ProfileFile mirrors Maven's <activation><file>.
type ProfileFile struct {
	Exists  string `xml:"exists,omitempty"`
	Missing string `xml:"missing,omitempty"`
}

// Profile is one <profile>: dependencies, dependencyManagement and
// properties that only apply when the profile is activated.
type Profile struct {
	ID                   string             `xml:"id"`
	Activation           *ProfileActivation `xml:"activation,omitempty"`
	Properties           PropertyMap        `xml:"properties"`
	Dependencies         []Dependency       `xml:"dependencies>dependency"`
	DependencyManagement []Dependency       `xml:"dependencyManagement>dependencies>dependency"`
}
type License struct {
	Name         string `xml:"name,omitempty"`
	URL          string `xml:"url,omitempty"`
	Distribution string `xml:"distribution,omitempty"`
	Comments     string `xml:"comments,omitempty"`
}

// Scm represents source code management.
type Scm struct {
	Connection          string `xml:"connection,omitempty"`
	DeveloperConnection string `xml:"developerConnection,omitempty"`
	URL                 string `xml:"url,omitempty"`
	Tag                 string `xml:"tag,omitempty"`
}

// Relocation describes a library relocated to another group/artifact.
type Relocation struct {
	GroupID    string `xml:"groupId,omitempty"`
	ArtifactID string `xml:"artifactId,omitempty"`
	Version    string `xml:"version,omitempty"`
	Message    string `xml:"message,omitempty"`
}

// DistributionManagement contains distribution policies and relocation information.
type DistributionManagement struct {
	Relocation *Relocation `xml:"relocation,omitempty"`
}

// PropertyMap maps arbitrary tags inside <properties> to values.
type PropertyMap map[string]string

func (pm *PropertyMap) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	*pm = make(PropertyMap)
	for {
		t, err := d.Token()
		if err != nil {
			return err
		}
		switch tt := t.(type) {
		case xml.StartElement:
			var value string
			if err := d.DecodeElement(&value, &tt); err != nil {
				return err
			}
			(*pm)[tt.Name.Local] = value
		case xml.EndElement:
			if tt.Name == start.Name {
				return nil
			}
		}
	}
}

// Pom corresponds to raw unmarshaled POM document structure.
type Pom struct {
	XMLName                xml.Name                `xml:"project"`
	ModelVersion           string                  `xml:"modelVersion"`
	GroupID                string                  `xml:"groupId"`
	ArtifactID             string                  `xml:"artifactId"`
	Version                string                  `xml:"version"`
	Packaging              string                  `xml:"packaging"`
	Name                   string                  `xml:"name"`
	Description            string                  `xml:"description"`
	URL                    string                  `xml:"url"`
	Parent                 *ParentRef              `xml:"parent"`
	Properties             PropertyMap             `xml:"properties"`
	Profiles               []Profile               `xml:"profiles>profile"`
	Dependencies           []Dependency            `xml:"dependencies>dependency"`
	DependencyManagement   []Dependency            `xml:"dependencyManagement>dependencies>dependency"`
	Modules                []string                `xml:"modules>module"`
	Licenses               []License               `xml:"licenses>license"`
	Scm                    *Scm                    `xml:"scm"`
	DistributionManagement *DistributionManagement `xml:"distributionManagement"`
}

func (p *Pom) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	type Alias Pom
	aux := &struct {
		*Alias
	}{
		Alias: (*Alias)(p),
	}
	if err := d.DecodeElement(aux, &start); err != nil {
		return err
	}
	if p.Packaging == "" {
		p.Packaging = "jar"
	}
	// Post process dependencies to set explicit scope and Parse ScopeEnum
	for i := range p.Dependencies {
		dep := &p.Dependencies[i]
		if dep.Type == "" {
			dep.Type = "jar"
		}
		dep.ScopeExplicit = dep.ScopeStr != ""
		dep.Scope = ParseDependencyScope(dep.ScopeStr)
	}
	for i := range p.DependencyManagement {
		dep := &p.DependencyManagement[i]
		if dep.Type == "" {
			dep.Type = "jar"
		}
		dep.ScopeExplicit = dep.ScopeStr != ""
		dep.Scope = ParseDependencyScope(dep.ScopeStr)
	}
	for i := range p.Profiles {
		for j := range p.Profiles[i].Dependencies {
			dep := &p.Profiles[i].Dependencies[j]
			if dep.Type == "" {
				dep.Type = "jar"
			}
			dep.ScopeExplicit = dep.ScopeStr != ""
			dep.Scope = ParseDependencyScope(dep.ScopeStr)
		}
		for j := range p.Profiles[i].DependencyManagement {
			dep := &p.Profiles[i].DependencyManagement[j]
			if dep.Type == "" {
				dep.Type = "jar"
			}
			dep.ScopeExplicit = dep.ScopeStr != ""
			dep.Scope = ParseDependencyScope(dep.ScopeStr)
		}
	}
	return nil
}

// EffectivePom represents parsed POM with variables resolved.
type EffectivePom struct {
	Pom                  Pom
	ParentChain          []Pom
	Properties           PropertyMap
	DependencyManagement []Dependency
}

func (ep *EffectivePom) GroupID() string {
	if ep.Pom.GroupID != "" {
		return ep.Pom.GroupID
	}
	if ep.Pom.Parent != nil {
		return ep.Pom.Parent.GroupID
	}
	return ""
}

func (ep *EffectivePom) ArtifactID() string {
	return ep.Pom.ArtifactID
}

func (ep *EffectivePom) Version() string {
	if ep.Pom.Version != "" {
		return ep.Pom.Version
	}
	if ep.Pom.Parent != nil {
		return ep.Pom.Parent.Version
	}
	return ""
}

func (ep *EffectivePom) Packaging() string {
	return ep.Pom.Packaging
}

func (ep *EffectivePom) Dependencies() []Dependency {
	return ep.Pom.Dependencies
}

// applyActivatedProfiles merges the dependencies, dependencyManagement
// and properties of every activated <profile> into the POM. Profiles
// used to be parsed not at all, so profile-activated dependencies were
// silently dropped. Activation is evaluated for JDK, OS, property and
// file conditions (all present conditions must hold); a profile whose
// activation cannot be evaluated — a <jdk> condition when no JDK
// version is known, or a <file> condition with no basedir — is skipped
// with a warning on stderr instead of being silently dropped.
//
// basedir is the directory holding this POM file ("" when the POM came
// from a remote repository, where file activation cannot be evaluated).
func (p *Pom) applyActivatedProfiles(basedir string) {
	if len(p.Profiles) == 0 {
		return
	}
	for _, prof := range p.Profiles {
		active, whyNot := profileActive(prof.Activation, p, basedir)
		if !active {
			if whyNot != "" {
				fmt.Fprintf(os.Stderr, "Warning: skipping profile '%s' in %s:%s — %s.\n", prof.ID, p.GroupID, p.ArtifactID, whyNot)
			}
			continue
		}
		if p.Properties == nil {
			p.Properties = make(PropertyMap)
		}
		for k, v := range prof.Properties {
			if _, exists := p.Properties[k]; !exists {
				p.Properties[k] = v
			}
		}
		for _, dep := range prof.Dependencies {
			if !hasDependency(p.Dependencies, dep) {
				p.Dependencies = append(p.Dependencies, dep)
			}
		}
		for _, dep := range prof.DependencyManagement {
			if !hasDependency(p.DependencyManagement, dep) {
				p.DependencyManagement = append(p.DependencyManagement, dep)
			}
		}
	}
}

func hasDependency(deps []Dependency, want Dependency) bool {
	for _, d := range deps {
		if d.ConflictKey() == want.ConflictKey() {
			return true
		}
	}
	return false
}

// profileActive evaluates one <activation>. It returns (false, reason)
// when the profile is inactive for a reason worth warning about, and
// (false, "") for a plain non-match.
func profileActive(act *ProfileActivation, pom *Pom, basedir string) (bool, string) {
	if act == nil {
		return false, ""
	}
	if act.ActiveByDefault {
		return true, ""
	}
	anyCondition := false
	if act.JDK != "" {
		anyCondition = true
		ver := jdkVersionForActivation()
		if ver == "" {
			return false, "its <jdk> activation cannot be evaluated (no JDK version known — set JAVA_VERSION or JAVA_HOME)"
		}
		if !jdkMatches(act.JDK, ver) {
			return false, ""
		}
	}
	if act.OS != nil {
		anyCondition = true
		if act.OS.Version != "" {
			// Documented limitation (chosen over implementing
			// OS-version detection: the resolver runs on Linux,
			// macOS and Windows, and there is no portable,
			// reliable way to get a Maven-comparable OS version
			// on all three — uname -r, sw_vers and the registry
			// all report different version schemes, so any
			// detection would match on one platform and silently
			// mis-match on another). A profile gated on
			// <os><version> therefore never activates, and the
			// warning says so instead of leaving the profile
			// silently dead.
			return false, "its <os><version> activation cannot be evaluated (aixfy does not detect the OS version, so a profile gated on OS version never activates)"
		}
		if !osMatches(act.OS) {
			return false, ""
		}
	}
	if act.Property != nil {
		anyCondition = true
		if !propertyMatches(act.Property, pom) {
			return false, ""
		}
	}
	if act.File != nil {
		anyCondition = true
		if basedir == "" {
			return false, "its <file> activation cannot be evaluated (POM came from a remote repository)"
		}
		if act.File.Exists != "" {
			if _, err := os.Stat(filepath.Join(basedir, act.File.Exists)); err != nil {
				return false, ""
			}
		}
		if act.File.Missing != "" {
			if _, err := os.Stat(filepath.Join(basedir, act.File.Missing)); err == nil {
				return false, ""
			}
		}
	}
	if !anyCondition {
		return false, ""
	}
	return true, ""
}

// jdkVersionForActivation finds the JDK version the build runs with:
// JAVA_VERSION wins, else the version number in JAVA_HOME's directory
// name (jdk-17, java-21-openjdk, ...). "" means unknown.
func jdkVersionForActivation() string {
	if v := strings.TrimSpace(os.Getenv("JAVA_VERSION")); v != "" {
		return v
	}
	home := os.Getenv("JAVA_HOME")
	if home == "" {
		return ""
	}
	base := home
	for len(base) > 1 && (base[len(base)-1] == '/' || base[len(base)-1] == '\\') {
		base = base[:len(base)-1]
	}
	if idx := strings.LastIndexAny(base, "/\\"); idx >= 0 {
		base = base[idx+1:]
	}
	// First run of digits (with dots) in the directory name.
	start := -1
	for i := 0; i < len(base); i++ {
		if base[i] >= '0' && base[i] <= '9' {
			start = i
			break
		}
	}
	if start < 0 {
		return ""
	}
	end := start
	for end < len(base) && ((base[end] >= '0' && base[end] <= '9') || base[end] == '.') {
		end++
	}
	return base[start:end]
}

// jdkMatches implements Maven's <jdk> activation: a plain version
// matches by prefix ("17" matches "17.0.9", "1.7" matches "1.7.0_80"
// and the modern "7"), and "[17,21)"-style ranges compare versions.
func jdkMatches(spec, version string) bool {
	spec = strings.TrimSpace(spec)
	version = strings.TrimSpace(version)
	if spec == "" {
		return true
	}
	if strings.HasPrefix(spec, "[") || strings.HasPrefix(spec, "(") {
		vr, err := ParseVersionRange(spec)
		if err != nil {
			return false
		}
		return vr.Contains(ParseMavenVersion(version))
	}
	norm := func(v string) string {
		return strings.TrimPrefix(v, "1.")
	}
	if norm(version) == norm(spec) || strings.HasPrefix(norm(version), norm(spec)+".") {
		return true
	}
	// Legacy form: spec "1.7" against a modern version "7".
	return version == spec || strings.HasPrefix(version, spec+".")
}

// osMatches implements Maven's <os> activation against this machine
// (runtime.GOOS/GOARCH): name/arch/version match by case-insensitive
// prefix, family by the OS family (windows, mac, unix).
func osMatches(osAct *ProfileOS) bool {
	sysName, sysArch := runtime.GOOS, runtime.GOARCH
	switch sysName {
	case "windows":
		sysName = "Windows"
	case "darwin":
		sysName = "Mac OS X"
	case "linux":
		sysName = "Linux"
	}
	if osAct.Name != "" && !strings.HasPrefix(strings.ToLower(sysName), strings.ToLower(osAct.Name)) {
		return false
	}
	if osAct.Arch != "" {
		arch := strings.ToLower(sysArch)
		want := strings.ToLower(osAct.Arch)
		// amd64 and x86_64 are the same architecture under two names.
		if (arch == "amd64" && want == "x86_64") || (arch == "x86_64" && want == "amd64") {
			// match
		} else if !strings.HasPrefix(arch, want) && !strings.HasPrefix(want, arch) {
			return false
		}
	}
	if osAct.Version != "" {
		// No reliable OS version is available here, and detecting
		// it portably (uname -r / os-release on Linux, sw_vers on
		// macOS, registry on Windows) is out of scope for this
		// resolver: only an empty requirement can be satisfied, so
		// a version condition does not match. profileActive
		// documents this limitation in its warning instead of
		// silently skipping the profile.
		return false
	}
	if osAct.Family != "" {
		family := strings.ToLower(osAct.Family)
		name := strings.ToLower(sysName)
		switch family {
		case "windows":
			if !strings.Contains(name, "windows") {
				return false
			}
		case "mac":
			if !strings.Contains(name, "mac") {
				return false
			}
		case "unix":
			if strings.Contains(name, "windows") || strings.Contains(name, "mac") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// propertyMatches implements Maven's <property> activation: the named
// property must be defined (in the POM's own properties, a Java system
// property, or the environment) and, when a value is given, equal it.
func propertyMatches(prop *ProfileProperty, pom *Pom) bool {
	if prop.Name == "" {
		return false
	}
	val, ok := "", false
	if pom != nil {
		if v, exists := pom.Properties[prop.Name]; exists {
			val, ok = v, true
		}
	}
	if !ok {
		if strings.HasPrefix(prop.Name, "env.") {
			if v, exists := os.LookupEnv(prop.Name[4:]); exists {
				val, ok = v, true
			}
		} else if v := NewJavaSystemProperties().GetProperty(prop.Name); v != "" {
			val, ok = v, true
		} else if v, exists := os.LookupEnv(prop.Name); exists {
			val, ok = v, true
		}
	}
	if !ok {
		return false
	}
	if prop.Value != "" {
		return val == prop.Value
	}
	return true
}

// ParsePom parses bytes content into Pom struct.
func ParsePom(data []byte) (*Pom, error) {
	var p Pom
	if err := unmarshalXML(data, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func unmarshalXML(data []byte, v interface{}) error {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.CharsetReader = func(label string, input io.Reader) (io.Reader, error) {
		// Transcode non-UTF-8 POMs (e.g. ISO-8859-1) instead of
		// failing on their non-ASCII bytes. charset.NewReaderLabel
		// returns an error for an unknown encoding, which surfaces
		// as a clear parse error naming the encoding.
		return charset.NewReaderLabel(label, input)
	}
	return decoder.Decode(v)
}
