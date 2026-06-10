package resolver

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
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
	XMLName       xml.Name         `xml:"dependency"`
	GroupID       string           `xml:"groupId"`
	ArtifactID    string           `xml:"artifactId"`
	Version       string           `xml:"version,omitempty"`
	Type          string           `xml:"type,omitempty"`
	Classifier    string           `xml:"classifier,omitempty"`
	ScopeStr      string           `xml:"scope,omitempty"`
	Scope         DependencyScope  `xml:"-"`
	ScopeExplicit bool             `xml:"-"`
	SystemPath    string           `xml:"systemPath,omitempty"`
	Optional      bool             `xml:"optional,omitempty"`
	Exclusions    []Exclusion      `xml:"exclusions>exclusion,omitempty"`
}

func (d *Dependency) ConflictKey() string {
	classifierPart := ""
	if d.Classifier != "" {
		classifierPart = ":" + d.Classifier
	}
	return d.GroupID + ":" + d.ArtifactID + ":" + d.Type + classifierPart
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

// ParentRef points to the parent POM.
type ParentRef struct {
	GroupID      string `xml:"groupId"`
	ArtifactID   string `xml:"artifactId"`
	Version      string `xml:"version"`
	RelativePath string `xml:"relativePath,omitempty"`
}

// License defines copyright info.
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
	decoder.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		return input, nil
	}
	return decoder.Decode(v)
}
