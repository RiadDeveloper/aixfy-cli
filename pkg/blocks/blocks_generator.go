package blocks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"aixfy/pkg/utils"
)

// GenerateBlocksImages generates SVG blocks for each platform.
// When shadow is on, method parameters and setter values with no
// default get type-based placeholders in their sockets (see
// GenerateMethodSVG); when off, only defaults are drawn — the
// historical output, kept byte-identical.
func GenerateBlocksImages(componentsJsonPath string, projectDir string, shadow bool) error {
	return GenerateBlocksImagesCached(componentsJsonPath, projectDir, shadow, "")
}

// GenerateBlocksImagesCached is GenerateBlocksImages with the
// per-block PNG content cache rooted at cacheDir (empty disables
// it): a block whose SVG is unchanged since an earlier build
// serves its stored PNG bytes instead of re-rasterizing, so a
// metadata-only edit (description, version) no longer re-renders
// the whole block set. Output bytes are identical either way —
// see png_cache.go for the key coverage and safety argument.
func GenerateBlocksImagesCached(componentsJsonPath string, projectDir string, shadow bool, cacheDir string) error {
	cache := newPNGCache(cacheDir)
	// 1. Read and parse components.json
	data, err := os.ReadFile(componentsJsonPath)
	if err != nil {
		return fmt.Errorf("failed to read components.json: %w", err)
	}

	var comps []ComponentMetadata
	if err := json.Unmarshal(data, &comps); err != nil {
		return fmt.Errorf("failed to parse components.json: %w", err)
	}

	// Duplicate component names would race on the same output
	// files (the per-component `seen` map below cannot catch them):
	// fail up front instead of writing corrupt PNGs.
	seenNames := make(map[string]bool)
	for _, comp := range comps {
		if seenNames[comp.Name] {
			return fmt.Errorf("duplicate component name %q in components.json", comp.Name)
		}
		seenNames[comp.Name] = true
	}

	// Names differing only by case collide on case-insensitive
	// filesystems (macOS/Windows): their per-name output files
	// are the same file, so generation used to race two
	// goroutines writing it (or silently overwrite it).
	if err := checkCaseInsensitiveCollisions(comps); err != nil {
		return err
	}

	platforms := []string{"appinventor", "kodular", "niotron", "androidbuilder"}

	// out/blocks must be a directory when it exists. On Windows,
	// os.RemoveAll silently succeeds when a path component is a
	// regular file (ERROR_PATH_NOT_FOUND maps to ENOENT, which
	// RemoveAll treats as "already gone"), so without this check a
	// file sitting at out/blocks would make the wipe below a no-op
	// and generation could still succeed — an empty component set
	// never touches the filesystem at all. Fail explicitly instead.
	blocksDir := filepath.Join(projectDir, "out", "blocks")
	if fi, err := os.Stat(blocksDir); err == nil && !fi.IsDir() {
		return fmt.Errorf("output directory %s exists and is not a directory", blocksDir)
	}

	// Regenerate from a clean slate: a renamed or removed block must
	// not leave its old PNG behind — the combiner globs *.png, so a
	// stale file used to stay in blocks.png forever. out/blocks holds
	// only generated images, so wiping it per platform is safe.
	for _, platform := range platforms {
		if err := os.RemoveAll(filepath.Join(projectDir, "out", "blocks", platform)); err != nil {
			return fmt.Errorf("failed to clear stale block images for %s: %w", platform, err)
		}
	}

	// Keep the block PNGs out of the Android gallery: .nomedia in
	// out/ covers out/blocks below it. Not inside out/blocks
	// itself — the docs/blocks cache verifies that tree's exact
	// file set, and a marker there would read as a stray file.
	outDir := filepath.Join(projectDir, "out")
	_ = os.MkdirAll(outDir, 0755)
	utils.EnsureNoMedia(outDir)

	// The wipe runs before the empty check on purpose: a project
	// whose components all went away must not keep its old PNGs
	// and combined blocks.png in out/.
	if len(comps) == 0 {
		return nil
	}

	// 2. Generate SVG blocks concurrently using a WaitGroup. Block
	// generation errors used to be swallowed (every WriteBlockPNG call
	// ignored its return); the first error is now collected and
	// returned with the file name, so a failed block fails the step
	// instead of silently shipping a half-generated set.
	var wg sync.WaitGroup
	// Bounded render pool: docs+blocks overlaps the shrink/dex
	// pipeline, so an unbounded burst of 1,100+ render goroutines
	// (AdMob) steals cores from the R8/D8 JVMs and inflates both
	// phases on a phone. Half the cores (max 4) still finishes
	// well inside the shrink+dex window; output bytes unchanged.
	renderWorkers := runtime.NumCPU() / 2
	if renderWorkers < 1 {
		renderWorkers = 1
	}
	if renderWorkers > 4 {
		renderWorkers = 4
	}
	renderSem := make(chan struct{}, renderWorkers)
	var errMu sync.Mutex
	var firstErr error
	fail := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	// Generate Event, Method, Property, Designer SVGs for each platform
	for _, platform := range platforms {
		for _, comp := range comps {
			// One image per (kind, name): a read-write property
			// spawns one getter + one setter, and duplicate entries
			// in components.json must not spawn two goroutines
			// writing the same file concurrently.
			seen := make(map[string]bool)
			once := func(kind, name string) bool {
				key := kind + "/" + name
				if seen[key] {
					return false
				}
				seen[key] = true
				return true
			}

			// Event SVG blocks
			for _, event := range comp.Events {
				if !once("Event", event.Name) {
					continue
				}
				renderSem <- struct{}{}
				wg.Add(1)
				go func(p string, cName string, ev ComponentEvent) {
					defer func() { <-renderSem; wg.Done() }()
					svg := GenerateEventSVG(p, cName, &ev)
					dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Event", ev.Name+".svg")
					if err := writeBlockPNGCached(dest, svg, cache); err != nil {
						fail(fmt.Errorf("failed to generate block image %s: %w", dest, err))
					}
				}(platform, comp.Name, event)
			}

			// Method SVG blocks
			for _, method := range comp.Methods {
				if !once("Method", method.Name) {
					continue
				}
				renderSem <- struct{}{}
				wg.Add(1)
				go func(p string, cName string, m ComponentMethod) {
					defer func() { <-renderSem; wg.Done() }()
					svg := GenerateMethodSVG(p, cName, &m, shadow)
					dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Method", m.Name+".svg")
					if err := writeBlockPNGCached(dest, svg, cache); err != nil {
						fail(fmt.Errorf("failed to generate block image %s: %w", dest, err))
					}
				}(platform, comp.Name, method)
			}

			// Getter / Setter blocks
			for _, prop := range comp.BlockProperties {
				rw := strings.ToLower(prop.RW)
				if rw == "invisible" {
					continue
				}

				if rw == "read-only" || rw == "read-write" {
					if once("Getter", prop.Name) {
						renderSem <- struct{}{}
						wg.Add(1)
						go func(p string, cName string, pr ComponentProperty) {
							defer func() { <-renderSem; wg.Done() }()
							svg := GenerateGetterSVG(p, cName, &pr)
							dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Getter", pr.Name+".svg")
							if err := writeBlockPNGCached(dest, svg, cache); err != nil {
								fail(fmt.Errorf("failed to generate block image %s: %w", dest, err))
							}
						}(platform, comp.Name, prop)
					}
				}

				if rw == "write-only" || rw == "read-write" {
					if once("Setter", prop.Name) {
						renderSem <- struct{}{}
						wg.Add(1)
						go func(p string, cName string, pr ComponentProperty, designerProps []ComponentDesignerProperty) {
							defer func() { <-renderSem; wg.Done() }()
							svg := GenerateSetterSVG(p, cName, &pr, designerProps, shadow)
							dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Setter", pr.Name+".svg")
							if err := writeBlockPNGCached(dest, svg, cache); err != nil {
								fail(fmt.Errorf("failed to generate block image %s: %w", dest, err))
							}
						}(platform, comp.Name, prop, comp.Properties)
					}
				}
			}

			// Designer property blocks
			for _, prop := range comp.Properties {
				if !once("Designer", prop.Name) {
					continue
				}
				renderSem <- struct{}{}
				wg.Add(1)
				go func(p string, cName string, dp ComponentDesignerProperty) {
					defer func() { <-renderSem; wg.Done() }()
					svg := GenerateDesignerSVG(p, &dp)
					dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Designer", dp.Name+".svg")
					if err := writeBlockPNGCached(dest, svg, cache); err != nil {
						fail(fmt.Errorf("failed to generate block image %s: %w", dest, err))
					}
				}(platform, comp.Name, prop)
			}

			// Helper (Option List) SVG blocks
			helpersMap := make(map[string]string)
			// One tag is one option list, so one tag has one default:
			// two helpers sharing a tag with different defaults used
			// to render the last one silently (slice order decided
			// which default the Helper block showed). Fail loudly
			// instead — one of the two defaults is wrong. The error
			// is collected with fail() (not returned directly) so
			// the goroutines already launched for this component
			// still finish before GenerateBlocksImages returns.
			helperSources := make(map[string]string)
			var helperErr error
			noteHelper := func(tag, defOpt, where string) {
				if tag == "" || helperErr != nil {
					return
				}
				if prev, ok := helpersMap[tag]; ok && prev != defOpt {
					helperErr = fmt.Errorf("component %q: option-list tag %q has conflicting defaults %q (%s) and %q (%s) — one tag is one option list, so give them the same default", comp.Name, tag, prev, helperSources[tag], defOpt, where)
					return
				}
				if _, ok := helpersMap[tag]; !ok {
					helperSources[tag] = where
				}
				helpersMap[tag] = defOpt
			}
			for _, prop := range comp.BlockProperties {
				if prop.Helper != nil && prop.Helper.Type == "OPTION_LIST" && prop.Helper.Data != nil {
					noteHelper(prop.Helper.Data.Tag, prop.Helper.Data.DefaultOpt, "property "+prop.Name)
				}
			}
			for _, method := range comp.Methods {
				// A method's own return-type helper (e.g. @Options on the
				// return type) also gets a Helper block image.
				if method.Helper != nil && method.Helper.Type == "OPTION_LIST" && method.Helper.Data != nil {
					noteHelper(method.Helper.Data.Tag, method.Helper.Data.DefaultOpt, "method "+method.Name+" return type")
				}
				for _, param := range method.Params {
					if param.Helper != nil && param.Helper.Type == "OPTION_LIST" && param.Helper.Data != nil {
						noteHelper(param.Helper.Data.Tag, param.Helper.Data.DefaultOpt, "method "+method.Name+" parameter "+param.Name)
					}
				}
			}

			// Event params can carry helpers too (e.g. @Options on an
			// event parameter) — without this the docs link a Helper
			// image that was never rendered.
			for _, event := range comp.Events {
				for _, param := range event.Params {
					if param.Helper != nil && param.Helper.Type == "OPTION_LIST" && param.Helper.Data != nil {
						noteHelper(param.Helper.Data.Tag, param.Helper.Data.DefaultOpt, "event "+event.Name+" parameter "+param.Name)
					}
				}
			}
			if helperErr != nil {
				fail(helperErr)
				continue
			}

			for tag, defaultOpt := range helpersMap {
				if !once("Helper", tag) {
					continue
				}
				renderSem <- struct{}{}
				wg.Add(1)
				go func(p string, cName string, t, d string) {
					defer func() { <-renderSem; wg.Done() }()
					svg := GenerateHelperSVG(p, t, d)
					dest := filepath.Join(projectDir, "out", "blocks", p, cName, "Helper", t+".svg")
					if err := writeBlockPNGCached(dest, svg, cache); err != nil {
						fail(fmt.Errorf("failed to generate block image %s: %w", dest, err))
					}
				}(platform, comp.Name, tag, defaultOpt)
			}
		}
	}

	wg.Wait()
	if firstErr != nil {
		return firstErr
	}

	// One combined image per platform + component: all of the
	// component's blocks stacked in a single picture (like Fast's
	// blocks.png), so the whole set can be shared as one file. The
	// blocks are stacked in components.json order, not the combiner's
	// fixed type order.
	// The combined images are independent per platform+component
	// (each stacks only its own directory's PNGs), so they stack
	// concurrently; components.png below depends on every
	// component's blocks.png and runs after this barrier. Errors
	// keep the first-failure shape of the per-block phase.
	var combWg sync.WaitGroup
	for _, platform := range platforms {
		for _, comp := range comps {
			combWg.Add(1)
			go func(platform string, comp ComponentMetadata) {
				defer combWg.Done()
				dir := filepath.Join(projectDir, "out", "blocks", platform, comp.Name)
				ordered := combinedOrder(comp)
				if err := writeCombinedBlocksImageOrdered(dir, ordered, cache); err != nil {
					fail(fmt.Errorf("failed to write combined blocks image for %s: %w", dir, err))
				}
			}(platform, comp)
		}
	}
	combWg.Wait()
	if firstErr != nil {
		return firstErr
	}

	// One combined image per platform for the whole extension:
	// every component's blocks.png stacked in components.json
	// order into out/blocks/<platform>/components.png, so the
	// extension's full block set can be shared as a single file.
	names := make([]string, 0, len(comps))
	for _, comp := range comps {
		names = append(names, comp.Name)
	}
	var compWg sync.WaitGroup
	for _, platform := range platforms {
		compWg.Add(1)
		go func(platform string) {
			defer compWg.Done()
			platformDir := filepath.Join(projectDir, "out", "blocks", platform)
			if err := writeComponentsImage(platformDir, names, cache); err != nil {
				fail(fmt.Errorf("failed to write components image for %s: %w", platformDir, err))
			}
		}(platform)
	}
	compWg.Wait()
	return firstErr
}

// checkCaseInsensitiveCollisions fails loudly when two component or
// block names differ only by case. Each kind writes its own
// per-name file (Event/<name>.svg, Method/<name>.svg, ...), so a
// case-only pair in the same kind — or two components whose names
// differ only by case — lands on the same file on a
// case-insensitive filesystem. Exact duplicates are rejected by the
// caller before this runs; this catches the case-only pairs, naming
// both, instead of letting two goroutines race on one file.
func checkCaseInsensitiveCollisions(comps []ComponentMetadata) error {
	seenComp := make(map[string]string)
	for _, comp := range comps {
		// An exact duplicate is not this check's business: the
		// caller rejects duplicate components above, and exact
		// duplicate blocks/tags are deduped (or conflict-checked)
		// downstream — only a case-ONLY pair collides.
		if prev, ok := seenComp[strings.ToLower(comp.Name)]; ok && prev != comp.Name {
			return fmt.Errorf("component names %q and %q differ only by case and collide on case-insensitive filesystems", prev, comp.Name)
		}
		seenComp[strings.ToLower(comp.Name)] = comp.Name
		check := func(kind string, names []string) error {
			seen := make(map[string]string)
			for _, n := range names {
				if prev, ok := seen[strings.ToLower(n)]; ok && prev != n {
					return fmt.Errorf("component %q: %s names %q and %q differ only by case and collide on case-insensitive filesystems", comp.Name, kind, prev, n)
				}
				seen[strings.ToLower(n)] = n
			}
			return nil
		}
		var events, methods, props, designers, tags []string
		for _, ev := range comp.Events {
			events = append(events, ev.Name)
			for _, p := range ev.Params {
				if p.Helper != nil && p.Helper.Type == "OPTION_LIST" && p.Helper.Data != nil {
					tags = append(tags, p.Helper.Data.Tag)
				}
			}
		}
		for _, m := range comp.Methods {
			methods = append(methods, m.Name)
			if m.Helper != nil && m.Helper.Type == "OPTION_LIST" && m.Helper.Data != nil {
				tags = append(tags, m.Helper.Data.Tag)
			}
			for _, p := range m.Params {
				if p.Helper != nil && p.Helper.Type == "OPTION_LIST" && p.Helper.Data != nil {
					tags = append(tags, p.Helper.Data.Tag)
				}
			}
		}
		for _, pr := range comp.BlockProperties {
			props = append(props, pr.Name)
			if pr.Helper != nil && pr.Helper.Type == "OPTION_LIST" && pr.Helper.Data != nil {
				tags = append(tags, pr.Helper.Data.Tag)
			}
		}
		for _, dp := range comp.Properties {
			designers = append(designers, dp.Name)
		}
		for _, kindNames := range []struct {
			kind  string
			names []string
		}{
			{"event", events},
			{"method", methods},
			{"property", props},
			{"designer property", designers},
			{"helper tag", tags},
		} {
			if err := check(kindNames.kind, kindNames.names); err != nil {
				return err
			}
		}
	}
	return nil
}

// combinedOrder lists a component's per-block PNGs in components.json
// order (events, methods, getters/setters, designer properties,
// helpers), deduplicated.
func combinedOrder(comp ComponentMetadata) []string {
	var ordered []string
	seen := make(map[string]bool)
	add := func(rel string) {
		if !seen[rel] {
			seen[rel] = true
			ordered = append(ordered, rel)
		}
	}
	for _, ev := range comp.Events {
		add(filepath.Join("Event", ev.Name+".png"))
	}
	for _, m := range comp.Methods {
		add(filepath.Join("Method", m.Name+".png"))
	}
	for _, prop := range comp.BlockProperties {
		rw := strings.ToLower(prop.RW)
		if rw == "invisible" {
			continue
		}
		if rw == "read-only" || rw == "read-write" {
			add(filepath.Join("Getter", prop.Name+".png"))
		}
		if rw == "write-only" || rw == "read-write" {
			add(filepath.Join("Setter", prop.Name+".png"))
		}
	}
	for _, prop := range comp.Properties {
		add(filepath.Join("Designer", prop.Name+".png"))
	}
	helpers := make(map[string]bool)
	collectHelper := func(h *BlockHelper) {
		if h != nil && h.Type == "OPTION_LIST" && h.Data != nil && h.Data.Tag != "" {
			helpers[h.Data.Tag] = true
		}
	}
	for _, prop := range comp.BlockProperties {
		collectHelper(prop.Helper)
	}
	for _, m := range comp.Methods {
		collectHelper(m.Helper)
		for _, p := range m.Params {
			collectHelper(p.Helper)
		}
	}
	for _, ev := range comp.Events {
		for _, p := range ev.Params {
			collectHelper(p.Helper)
		}
	}
	tags := make([]string, 0, len(helpers))
	for tag := range helpers {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	for _, tag := range tags {
		add(filepath.Join("Helper", tag+".png"))
	}
	return ordered
}
