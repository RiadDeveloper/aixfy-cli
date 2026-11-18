package blocks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// GenerateBlocksImages generates SVG blocks for each platform
func GenerateBlocksImages(componentsJsonPath string, projectDir string) error {
	// 1. Read and parse components.json
	data, err := os.ReadFile(componentsJsonPath)
	if err != nil {
		return fmt.Errorf("failed to read components.json: %w", err)
	}

	var comps []ComponentMetadata
	if err := json.Unmarshal(data, &comps); err != nil {
		return fmt.Errorf("failed to parse components.json: %w", err)
	}

	if len(comps) == 0 {
		return nil
	}

	platforms := []string{"appinventor", "kodular", "niotron", "androidbuilder"}

	// 2. Generate SVG blocks concurrently using a WaitGroup
	var wg sync.WaitGroup

	// Generate Event, Method, Property, Designer SVGs for each platform
	for _, platform := range platforms {
		for _, comp := range comps {

			// Event SVG blocks
			for _, event := range comp.Events {
				wg.Add(1)
				go func(p string, cName string, ev ComponentEvent) {
					defer wg.Done()
					svg := GenerateEventSVG(p, cName, &ev)
					dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Event", ev.Name+".svg")
					WriteSVGFile(dest, svg)
				}(platform, comp.Name, event)
			}

			// Method SVG blocks
			for _, method := range comp.Methods {
				wg.Add(1)
				go func(p string, cName string, m ComponentMethod) {
					defer wg.Done()
					svg := GenerateMethodSVG(p, cName, &m)
					dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Method", m.Name+".svg")
					WriteSVGFile(dest, svg)
				}(platform, comp.Name, method)
			}

			// Getter / Setter blocks
			for _, prop := range comp.BlockProperties {
				rw := strings.ToLower(prop.RW)
				if rw == "invisible" {
					continue
				}

				if rw == "read-only" || rw == "read-write" {
					wg.Add(1)
					go func(p string, cName string, pr ComponentProperty) {
						defer wg.Done()
						svg := GenerateGetterSVG(p, cName, &pr)
						dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Getter", pr.Name+".svg")
						WriteSVGFile(dest, svg)
					}(platform, comp.Name, prop)
				}

				if rw == "write-only" || rw == "read-write" {
					wg.Add(1)
					go func(p string, cName string, pr ComponentProperty, designerProps []ComponentDesignerProperty) {
						defer wg.Done()
						svg := GenerateSetterSVG(p, cName, &pr, designerProps)
						dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Setter", pr.Name+".svg")
						WriteSVGFile(dest, svg)
					}(platform, comp.Name, prop, comp.Properties)
				}
			}

			// Designer property blocks
			for _, prop := range comp.Properties {
				wg.Add(1)
				go func(p string, cName string, dp ComponentDesignerProperty) {
					defer wg.Done()
					svg := GenerateDesignerSVG(p, &dp)
					dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Designer", dp.Name+".svg")
					WriteSVGFile(dest, svg)
				}(platform, comp.Name, prop)
			}

			// Helper (Option List) SVG blocks
			helpersMap := make(map[string]string)
			for _, prop := range comp.BlockProperties {
				if prop.Helper != nil && prop.Helper.Type == "OPTION_LIST" && prop.Helper.Data != nil {
					tag := prop.Helper.Data.Tag
					if tag != "" {
						helpersMap[tag] = prop.Helper.Data.DefaultOpt
					}
				}
			}
			for _, method := range comp.Methods {
				// A method's own return-type helper (e.g. @Options on the
				// return type) also gets a Helper block image.
				if method.Helper != nil && method.Helper.Type == "OPTION_LIST" && method.Helper.Data != nil {
					tag := method.Helper.Data.Tag
					if tag != "" {
						helpersMap[tag] = method.Helper.Data.DefaultOpt
					}
				}
				for _, param := range method.Params {
					if param.Helper != nil && param.Helper.Type == "OPTION_LIST" && param.Helper.Data != nil {
						tag := param.Helper.Data.Tag
						if tag != "" {
							helpersMap[tag] = param.Helper.Data.DefaultOpt
						}
					}
				}
			}

			// Event params can carry helpers too (e.g. @Options on an
			// event parameter) — without this the docs link a Helper
			// image that was never rendered.
			for _, event := range comp.Events {
				for _, param := range event.Params {
					if param.Helper != nil && param.Helper.Type == "OPTION_LIST" && param.Helper.Data != nil {
						tag := param.Helper.Data.Tag
						if tag != "" {
							helpersMap[tag] = param.Helper.Data.DefaultOpt
						}
					}
				}
			}

			for tag, defaultOpt := range helpersMap {
				wg.Add(1)
				go func(p string, cName string, t, d string) {
					defer wg.Done()
					svg := GenerateHelperSVG(p, t, d)
					dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Helper", t+".svg")
					WriteSVGFile(dest, svg)
				}(platform, comp.Name, tag, defaultOpt)
			}
		}
	}

	wg.Wait()

	// One combined image per platform + component: all of the
	// component's blocks stacked in a single picture (like Fast's
	// blocks.png), so the whole set can be shared as one file.
	for _, platform := range platforms {
		for _, comp := range comps {
			dir := filepath.Join(projectDir, "out", "blocks", platform, comp.Name)
			_ = WriteCombinedBlocksImage(dir)
		}
	}
	return nil
}
