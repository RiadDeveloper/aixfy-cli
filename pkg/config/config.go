package config

import (
	"os"

	"gopkg.in/yaml.v3"
)

// KotlinConfig contains Kotlin-specific compiler configuration.
type KotlinConfig struct {
	CompilerVersion string `yaml:"compiler_version"`
}

// Config represents the extension builder configuration parsed from aixfy.yaml.
type Config struct {
	Version              string       `yaml:"version"`
	MinSDK               int          `yaml:"min_sdk"`
	Homepage             string       `yaml:"homepage"`
	License              string       `yaml:"license"`
	Desugar              bool         `yaml:"desugar"`
	Proguard             *bool        `yaml:"proguard"`
	Assets               []string     `yaml:"assets"`
	Authors              []string     `yaml:"authors"`
	Dependencies         []string     `yaml:"dependencies"`
	ProvidedDependencies []string     `yaml:"provided_dependencies"`
	Repositories         []string     `yaml:"repositories"`
	Kotlin               KotlinConfig `yaml:"kotlin"`
}

// NewDefaultConfig returns a Config with default values.
func NewDefaultConfig() *Config {
	proguardDefault := false
	return &Config{
		MinSDK:               7,
		Desugar:              false,
		Proguard:             &proguardDefault,
		Assets:               []string{},
		Authors:              []string{},
		Dependencies:         []string{},
		ProvidedDependencies: []string{},
		Repositories:         []string{},
		Kotlin: KotlinConfig{
			CompilerVersion: "1.8.0",
		},
	}
}

// LoadConfig reads and parses the configuration from a file.
func LoadConfig(filePath string) (*Config, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}

	cfg := NewDefaultConfig()
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}
