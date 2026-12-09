package resolver

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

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

// ParseDependencyScope maps a POM <scope> string to a
// DependencyScope. An absent/empty scope means compile (the
// Maven default). Any other unknown value is an error, not a
// silent compile (D-P2-33): Maven rejects unknown scopes, so
// treating e.g. "compil" or "tests" as compile built a closure
// Maven itself would refuse — and the typo stayed invisible
// until the app build failed somewhere else entirely.
func ParseDependencyScope(s string) (DependencyScope, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "compile":
		return ScopeCompileMediated, nil
	case "runtime":
		return ScopeRuntimeMediated, nil
	case "provided":
		return ScopeProvidedMediated, nil
	case "test":
		return ScopeTestMediated, nil
	case "system":
		return ScopeSystemMediated, nil
	case "import":
		return ScopeImportMediated, nil
	default:
		return "", fmt.Errorf("unknown dependency scope %q (want compile, runtime, provided, test, system or import)", s)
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
	// ParseWarnings collects the warnings parsing this POM produced
	// (skipped profiles, ...). ParsePom records them here and never
	// prints: the caller (the resolver) reports them through its
	// own warning hook, so they get the Logger prefix like every
	// other warning instead of a raw stderr line.
	ParseWarnings []string `xml:"-"`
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
		scope, err := ParseDependencyScope(dep.ScopeStr)
		if err != nil {
			return fmt.Errorf("dependency %s:%s: %w", dep.GroupID, dep.ArtifactID, err)
		}
		dep.Scope = scope
	}
	for i := range p.DependencyManagement {
		dep := &p.DependencyManagement[i]
		if dep.Type == "" {
			dep.Type = "jar"
		}
		dep.ScopeExplicit = dep.ScopeStr != ""
		scope, err := ParseDependencyScope(dep.ScopeStr)
		if err != nil {
			return fmt.Errorf("dependencyManagement entry %s:%s: %w", dep.GroupID, dep.ArtifactID, err)
		}
		dep.Scope = scope
	}
	for i := range p.Profiles {
		for j := range p.Profiles[i].Dependencies {
			dep := &p.Profiles[i].Dependencies[j]
			if dep.Type == "" {
				dep.Type = "jar"
			}
			dep.ScopeExplicit = dep.ScopeStr != ""
			scope, err := ParseDependencyScope(dep.ScopeStr)
			if err != nil {
				return fmt.Errorf("profile %s dependency %s:%s: %w", p.Profiles[i].ID, dep.GroupID, dep.ArtifactID, err)
			}
			dep.Scope = scope
		}
		for j := range p.Profiles[i].DependencyManagement {
			dep := &p.Profiles[i].DependencyManagement[j]
			if dep.Type == "" {
				dep.Type = "jar"
			}
			dep.ScopeExplicit = dep.ScopeStr != ""
			scope, err := ParseDependencyScope(dep.ScopeStr)
			if err != nil {
				return fmt.Errorf("profile %s dependencyManagement entry %s:%s: %w", p.Profiles[i].ID, dep.GroupID, dep.ArtifactID, err)
			}
			dep.Scope = scope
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
	// Maven's DefaultProfileSelector (getActiveProfiles): a profile
	// whose conditions hold is active; a profile with
	// <activeByDefault> is collected separately and only activates
	// when NO other profile in this POM activated through its
	// conditions. The old code returned true for activeByDefault
	// unconditionally, so a POM with a conditional profile AND a
	// default profile merged BOTH — Maven merges only the
	// conditional one, and the default profile's dependencies
	// (which Maven would never include) silently entered the
	// build. Note the fallback is by-default-only: a profile with
	// activeByDefault AND a failing condition still activates
	// through the fallback when nothing else is active (Maven's
	// else-if checks isActiveByDefault alone), so the fallback
	// must not require the conditions to hold.
	conditionActive := make([]bool, len(p.Profiles))
	whyNot := make([]string, len(p.Profiles))
	anyConditionActive := false
	for i, prof := range p.Profiles {
		active, why := profileActive(prof.Activation, p, basedir)
		conditionActive[i] = active
		whyNot[i] = why
		if active {
			anyConditionActive = true
		}
	}
	for i, prof := range p.Profiles {
		active := conditionActive[i]
		if !active && !anyConditionActive && prof.Activation != nil && prof.Activation.ActiveByDefault {
			active = true
		}
		if !active {
			if whyNot[i] != "" {
				// Recorded, not printed: ParsePom has no resolver
				// to report through — the caller reports
				// ParseWarnings via its warning hook.
				p.ParseWarnings = append(p.ParseWarnings, fmt.Sprintf("skipping profile '%s' in %s:%s — %s.", prof.ID, p.GroupID, p.ArtifactID, whyNot[i]))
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

// profileActive evaluates one <activation>'s CONDITIONS only
// (JDK/OS/property/file, all present conditions must hold). It
// deliberately does NOT honour <activeByDefault>: Maven applies
// that as a fallback in DefaultProfileSelector.getActiveProfiles
// (only when no other profile in the POM activated), and
// applyActivatedProfiles implements the fallback there. A profile
// with no conditions at all is inactive here (false, ""), so the
// fallback can still pick it up. It returns (false, reason) when
// the profile is inactive for a reason worth warning about, and
// (false, "") for a plain non-match.
func profileActive(act *ProfileActivation, pom *Pom, basedir string) (bool, string) {
	if act == nil {
		return false, ""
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
		if act.OS.Version != "" && mavenOSVersion() == "" {
			// The OS version cannot be detected on this machine,
			// so a profile gated on <os><version> can never
			// activate here. Warn instead of leaving it silently
			// dead. (When the version IS detectable, osMatches
			// below evaluates it normally.)
			return false, "its <os><version> activation cannot be evaluated (aixfy could not detect the OS version on this machine)"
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

// knownJDKVersion is the JDK version the commands layer already
// resolved for this run (see SetKnownJDKVersion). It wins over
// every other source below: on the phone the bundled JDK lives at
// a digit-less path (".../jdk") with no JAVA_HOME in the environment
// and no `java` on PATH — the jvm-runner is the only java — so the
// env/dir-name/probe chain all come up empty and every <jdk>
// profile (guava-parent's javadocs-jdk11-12, open-jre-modules,
// javac-for-jvm18plus, ...) warns "no JDK version known" on every
// build, even though the CLI knows exactly which JDK it runs with.
var knownJDKVersionMu sync.RWMutex
var knownJDKVersion string

// SetKnownJDKVersion pins the JDK version <jdk> profile activation
// and ${java.version} interpolation use for the rest of this
// process. The commands layer calls it from the JDK it already
// resolved (its `release` file, else its own `java -version`
// probe through the Android-aware runner). An empty value clears
// the pin. It is process-global by design — one CLI run uses one
// JDK — and tests must reset it with SetKnownJDKVersion("").
func SetKnownJDKVersion(v string) {
	knownJDKVersionMu.Lock()
	defer knownJDKVersionMu.Unlock()
	knownJDKVersion = strings.TrimSpace(v)
}

// KnownJDKVersion returns the pinned JDK version, or "" when the
// commands layer has not pinned one.
func KnownJDKVersion() string {
	knownJDKVersionMu.RLock()
	defer knownJDKVersionMu.RUnlock()
	return knownJDKVersion
}

// jdkVersionForActivation finds the JDK version the build runs with:
// the commands layer's pinned version wins, else JAVA_VERSION,
// else the version number in JAVA_HOME's directory name (jdk-17,
// java-21-openjdk, ...), else a bounded `java -version` probe
// (D-P2-16: a JAVA_HOME without digits — or no JAVA_HOME at all —
// used to leave ${java.version} unresolved). "" means unknown.
func jdkVersionForActivation() string {
	if v := KnownJDKVersion(); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("JAVA_VERSION")); v != "" {
		return v
	}
	home := os.Getenv("JAVA_HOME")
	if home == "" {
		return probeJavaVersion()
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
		return probeJavaVersion()
	}
	end := start
	for end < len(base) && ((base[end] >= '0' && base[end] <= '9') || base[end] == '.') {
		end++
	}
	return base[start:end]
}

// probeJavaVersionOnce caches the `java -version` probe:
// jdkVersionForActivation runs per POM/profile activation, and
// spawning java every time would be slow. One probe per process is
// enough — the JDK does not change mid-run.
var probeJavaVersionOnce sync.Once
var probedJavaVersion string

// javaVersionPattern matches the version in `java -version` output:
// openjdk version "17.0.21" ... / java version "1.8.0_392" ...
var javaVersionPattern = regexp.MustCompile(`version "([^"]+)"`)

// probeJavaVersion runs `java -version` (bounded) and returns the
// version it reports, or "" when no java runs.
func probeJavaVersion() string {
	probeJavaVersionOnce.Do(func() {
		probedJavaVersion = runJavaVersionProbe()
	})
	return probedJavaVersion
}

func runJavaVersionProbe() string {
	// $JAVA_HOME/bin/java wins when JAVA_HOME is set; when it
	// cannot run (a JAVA_HOME with no bin/java in it), fall back
	// to `java` from PATH instead of reporting nothing.
	if home := strings.TrimSpace(os.Getenv("JAVA_HOME")); home != "" {
		if v := runJavaVersionProbeExe(filepath.Join(home, "bin", "java")); v != "" {
			return v
		}
	}
	return runJavaVersionProbeExe("java")
}

func runJavaVersionProbeExe(javaExe string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, javaExe, "-version")
	// `java -version` writes to stderr.
	out, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	return parseJavaVersionOutput(string(out))
}

// parseJavaVersionOutput extracts the version number from
// `java -version` output ("openjdk version \"17.0.21\" ...").
// Without the quoted form it falls back to the first
// dotted-number token, so an odd JVM banner still yields something.
func parseJavaVersionOutput(out string) string {
	if m := javaVersionPattern.FindStringSubmatch(out); m != nil {
		return strings.TrimSpace(m[1])
	}
	for _, field := range strings.Fields(out) {
		trimmed := strings.Trim(field, `",`)
		if isDottedVersion(trimmed) {
			return trimmed
		}
	}
	return ""
}

// isDottedVersion reports whether s looks like a version number:
// digits and dots only, starting with a digit.
func isDottedVersion(s string) bool {
	if s == "" || s[0] < '0' || s[0] > '9' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && s[i] != '.' {
			return false
		}
	}
	return true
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

// osMatches implements Maven's <os> activation against this machine:
// name/arch/version match by case-insensitive prefix, family by the
// OS family (windows, mac, unix). Names and architectures use
// Maven's spellings ("Windows 10", "Mac OS X", "aarch64" — see
// mavenOSName/mavenOSArch), and the version is the detected OS
// version (uname -r / sw_vers / RtlGetVersion).
func osMatches(osAct *ProfileOS) bool {
	sysName, sysArch, sysVersion := mavenOSName(), mavenOSArch(), mavenOSVersion()
	if osAct.Name != "" && !strings.HasPrefix(strings.ToLower(sysName), strings.ToLower(osAct.Name)) {
		return false
	}
	if osAct.Arch != "" && !osArchMatches(sysArch, osAct.Arch) {
		return false
	}
	if osAct.Version != "" {
		// The version is detectable on Linux, macOS and Windows
		// (see mavenOSVersion). When it is not detectable there
		// is nothing to match against, so the condition fails;
		// profileActive warns about that case instead of leaving
		// the profile silently dead.
		if sysVersion == "" {
			return false
		}
		if !strings.HasPrefix(strings.ToLower(sysVersion), strings.ToLower(osAct.Version)) {
			return false
		}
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
// property must be defined as a user or system property and, when a
// value is given, equal it. Maven NEVER consults the POM's own
// <properties> here — the old code checked them first, so a profile
// activated whenever the POM itself defined the property, even with
// no -D flag and no such system property.
func propertyMatches(prop *ProfileProperty, pom *Pom) bool {
	if prop.Name == "" {
		return false
	}
	val, ok := "", false
	if strings.HasPrefix(prop.Name, "env.") {
		if v, exists := os.LookupEnv(prop.Name[4:]); exists {
			val, ok = v, true
		}
	} else if v := NewJavaSystemProperties().GetProperty(prop.Name); v != "" {
		val, ok = v, true
	} else if v, exists := os.LookupEnv(prop.Name); exists {
		val, ok = v, true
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
