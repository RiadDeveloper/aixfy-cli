package analyzer

import (
	"aixfy/pkg/blocks"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Diagnostic represents a lint finding
type Diagnostic struct {
	Level      string // "ERROR" or "WARNING"
	Rule       string // Rule name
	Message    string
	File       string
	Suggestion string
}

// Rule defines a static check on compiled component metadata
type Rule interface {
	Name() string
	Check(fs *services.FileService, cfg *config.Config, comps []blocks.ComponentMetadata, buildInfos []utils.ComponentBuildInfo) []Diagnostic
}

// Rules holds all the active validation checks.
// To add a new check in the future, append it to this slice.
var Rules = []Rule{
	&PropertyAlignmentRule{},
	&AssetIntegrityRule{},
	&NamespaceConflictRule{},
	&TypeCompatibilityRule{},
}

// Analyze runs all registered rules against the components and build metadata.
func Analyze(fs *services.FileService, cfg *config.Config, comps []blocks.ComponentMetadata, buildInfos []utils.ComponentBuildInfo) []Diagnostic {
	var diagnostics []Diagnostic
	for _, rule := range Rules {
		res := rule.Check(fs, cfg, comps, buildInfos)
		for i := range res {
			if res[i].Rule == "" {
				res[i].Rule = rule.Name()
			}
		}
		diagnostics = append(diagnostics, res...)
	}
	return diagnostics
}
