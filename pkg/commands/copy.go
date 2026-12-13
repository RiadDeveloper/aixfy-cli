package commands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	pkgblocks "aixfy/pkg/blocks"
	"aixfy/pkg/services"
)

// CopyCommand copies a component's blocks to the clipboard as Blockly
// XML, so they paste straight into the App Inventor Blocks editor with
// Ctrl+V (the same idea as Fast's `fast copy`, but the XML is generated
// from this project's own components.json, and the blocks are generic —
// no component instance is needed on screen).
//
// Run it in a project directory after at least one `aixfy build`, which
// writes components.json. With no flags it asks which component and
// which block type to copy.
type CopyCommand struct {
	fs  *services.FileService
	lgr *services.Logger
}

func NewCopyCommand(fs *services.FileService, lgr *services.Logger) *CopyCommand {
	return &CopyCommand{fs: fs, lgr: lgr}
}

func (c *CopyCommand) Run(component, blockType string, printOnly bool) int {
	// --print puts the blocks XML on stdout: reserve stdout
	// for it. The picker prompts go to stderr (below), and
	// log lines follow via DataStdout, so
	// `aixfy copy --print > blocks.xml` is clean XML even
	// when a choice had to be asked.
	if printOnly {
		c.lgr.DataStdout = true
	}
	componentsJson := filepath.Join(c.fs.BuildRawDir(), "components.json")
	data, err := os.ReadFile(componentsJson)
	if err != nil {
		c.lgr.Err("No components.json found — run `aixfy build` in this project first, then `aixfy copy`.")
		return 1
	}

	var comps []pkgblocks.ComponentMetadata
	if err := json.Unmarshal(data, &comps); err != nil {
		c.lgr.Err(fmt.Sprintf("Could not read components.json: %v", err))
		return 1
	}
	if len(comps) == 0 {
		c.lgr.Err("No components found in components.json.")
		return 1
	}

	comp, ok := c.pickComponent(comps, component)
	if !ok {
		return 1
	}

	blockType, ok = c.pickType(comp, blockType)
	if !ok {
		return 1
	}

	xmlDoc, count := pkgblocks.BlocksXML(comp, blockType)
	if count == 0 {
		c.lgr.Err(fmt.Sprintf("Component %s has no %s blocks to copy.", comp.Name, blockType))
		return 1
	}

	if printOnly {
		fmt.Print(xmlDoc)
		return 0
	}

	if err := copyToClipboard(xmlDoc); err != nil {
		// No clipboard tool on this machine, or the tool failed —
		// print the XML so the user can copy it by hand instead
		// of failing outright. The error says which it was.
		c.lgr.DataStdout = true
		fmt.Print(xmlDoc)
		c.lgr.Warn(fmt.Sprintf("Could not copy to the clipboard (%v) — the blocks XML is printed above, copy it by hand.", err))
		return 0
	}

	blockWord := "block"
	if count != 1 {
		blockWord = "blocks"
	}
	c.lgr.Info(fmt.Sprintf("Copied %d %s of %s (%s) to the clipboard — paste them in the Blocks editor with Ctrl+V.", count, blockWord, comp.Name, blockType))
	return 0
}

func (c *CopyCommand) pickComponent(comps []pkgblocks.ComponentMetadata, name string) (pkgblocks.ComponentMetadata, bool) {
	if name != "" {
		for _, comp := range comps {
			// The short name (PropTest) or the fully-qualified
			// type (com.example.props.proptest.PropTest) — the
			// latter is what the Designer shows, and it used to
			// be rejected even though it names the same component.
			if strings.EqualFold(comp.Name, name) || strings.EqualFold(comp.Type, name) {
				return comp, true
			}
		}
		c.lgr.Err(fmt.Sprintf("No component named %q in this project (have: %s).", name, compNames(comps)))
		return pkgblocks.ComponentMetadata{}, false
	}

	if len(comps) == 1 {
		return comps[0], true
	}

	fmt.Fprintln(os.Stderr, "Components:")
	for i, comp := range comps {
		fmt.Fprintf(os.Stderr, "  %d. %s\n", i+1, comp.Name)
	}
	n, ok := readChoice(len(comps))
	if !ok {
		c.lgr.Err("Cancelled.")
		return pkgblocks.ComponentMetadata{}, false
	}
	return comps[n-1], true
}

func (c *CopyCommand) pickType(comp pkgblocks.ComponentMetadata, blockType string) (string, bool) {
	types := availableTypes(comp)
	if blockType != "" {
		blockType = strings.ToLower(blockType)
		for _, t := range types {
			if t == blockType {
				return blockType, true
			}
		}
		if blockType == "all" {
			return "all", true
		}
		c.lgr.Err(fmt.Sprintf("No %q blocks in %s (have: %s).", blockType, comp.Name, strings.Join(types, ", ")))
		return "", false
	}

	if len(types) == 1 {
		return types[0], true
	}

	fmt.Fprintln(os.Stderr, "Block types:")
	for i, t := range types {
		fmt.Fprintf(os.Stderr, "  %d. %s\n", i+1, t)
	}
	fmt.Fprintf(os.Stderr, "  %d. all\n", len(types)+1)
	n, ok := readChoice(len(types) + 1)
	if !ok {
		c.lgr.Err("Cancelled.")
		return "", false
	}
	if n == len(types)+1 {
		return "all", true
	}
	return types[n-1], true
}

// availableTypes lists the block types a component actually has, in
// display order. Designer properties have no blocks, so they are not
// listed.
func availableTypes(comp pkgblocks.ComponentMetadata) []string {
	var types []string
	if len(comp.Events) > 0 {
		types = append(types, "event")
	}
	if len(comp.Methods) > 0 {
		types = append(types, "method")
	}
	hasGetter, hasSetter := false, false
	for _, pr := range comp.BlockProperties {
		rw := strings.ToLower(pr.RW)
		if rw == "read-only" || rw == "read-write" {
			hasGetter = true
		}
		if rw == "write-only" || rw == "read-write" {
			hasSetter = true
		}
	}
	if hasGetter {
		types = append(types, "getter")
	}
	if hasSetter {
		types = append(types, "setter")
	}
	return types
}

func compNames(comps []pkgblocks.ComponentMetadata) string {
	names := make([]string, len(comps))
	for i, comp := range comps {
		names[i] = comp.Name
	}
	return strings.Join(names, ", ")
}

// stdinReader is shared by every readChoice call in the process. A
// new bufio.Reader per call used to buffer past the first line, so
// piped input lost the second answer (the first reader had already
// swallowed it).
var stdinReader = bufio.NewReader(os.Stdin)

// readChoice reads one line from stdin and parses it as a number in
// 1..max. An invalid line re-prompts with "Invalid selection. Try
// again." — a typo must not abort the command as "Cancelled" (the
// runner's interactive menu loops the same way). Only EOF cancels,
// returning false; that is the one case the callers report as
// "Cancelled." A final answer with no trailing newline still
// counts (piped input), and a bad final line with no newline after
// it ends at EOF instead of looping forever on nothing.
func readChoice(max int) (int, bool) {
	reader := stdinReader
	for {
		fmt.Fprint(os.Stderr, "Choose a number: ")
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return 0, false
		}
		n, parseErr := strconv.Atoi(strings.TrimSpace(line))
		if parseErr == nil && n >= 1 && n <= max {
			return n, true
		}
		if err == io.EOF {
			return 0, false
		}
		fmt.Fprintln(os.Stderr, "Invalid selection. Try again.")
	}
}

// clipboardTimeout bounds each clipboard-tool attempt: xclip on a
// dead X server or wl-copy with no compositor can hang forever, and
// a hung tool used to hang the whole CLI (B-P2-24). Copying a few KB
// of block XML takes milliseconds; 10s is generous. A variable, not
// a constant, so tests can shorten it.
var clipboardTimeout = 10 * time.Second

// copyToClipboard writes text to the system clipboard using the first
// tool available on this machine. It returns an error when no tool is
// found (the caller falls back to printing the text).
func copyToClipboard(text string) error {
	candidates := clipboardCandidates(runtime.GOOS)

	foundTool := false
	var lastErr error
	for _, cand := range candidates {
		var cmd *exec.Cmd
		ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
		if cand.viaCmd {
			// clip is a cmd.exe builtin: when cmd.exe itself
			// cannot be found (a scrubbed PATH in a test, or a
			// broken Windows install) the candidate is not
			// available at all — it must not count as "a tool
			// existed but failed", or the no-tool message would
			// be wrong.
			if _, err := exec.LookPath("cmd.exe"); err != nil {
				cancel()
				continue
			}
			foundTool = true
			cmd = exec.CommandContext(ctx, "cmd.exe", "/c", cand.name)
		} else {
			path, err := exec.LookPath(cand.name)
			if err != nil {
				cancel()
				continue
			}
			foundTool = true
			cmd = exec.CommandContext(ctx, path, cand.args...)
		}
		cmd.Stdin = bytes.NewReader([]byte(text))
		err := cmd.Run()
		timedOut := ctx.Err() == context.DeadlineExceeded
		cancel()
		if err == nil {
			return nil
		}
		if timedOut {
			lastErr = fmt.Errorf("clipboard tool %s timed out after %s", cand.name, clipboardTimeout)
		} else {
			lastErr = fmt.Errorf("clipboard tool %s failed: %w", cand.name, err)
		}
	}
	if foundTool {
		// A tool existed but failed to run: say so, with the
		// failure — the old code reported "no clipboard tool
		// found" here and hid the real error.
		return lastErr
	}
	return fmt.Errorf("no clipboard tool found")
}

// clipboardCandidate is one way to reach the system clipboard.
type clipboardCandidate struct {
	name   string
	args   []string
	viaCmd bool // run through cmd.exe — needed for builtins like clip
}

// clipboardCandidates lists the clipboard tools for an OS, in
// preference order.
func clipboardCandidates(goos string) []clipboardCandidate {
	switch goos {
	case "darwin":
		return []clipboardCandidate{{"pbcopy", nil, false}}
	case "windows":
		// clip is a cmd.exe builtin, not an executable on PATH, so
		// exec.LookPath("clip") always fails — invoke it via cmd.exe.
		// It reads the OEM/ANSI codepage, so non-ASCII block XML
		// can come out mangled; PowerShell Set-Clipboard takes
		// UTF-8 from stdin instead, so it goes first and clip
		// stays as the fallback.
		return []clipboardCandidate{
			{"powershell", []string{"-NoProfile", "-Command", "[Console]::InputEncoding = [System.Text.Encoding]::UTF8; [Console]::In.ReadToEnd() | Set-Clipboard"}, false},
			{"clip", nil, true},
		}
	default: // linux and the rest
		return []clipboardCandidate{
			{"xclip", []string{"-selection", "clipboard"}, false},
			{"xsel", []string{"--clipboard", "--input"}, false},
			{"wl-copy", nil, false},
		}
	}
}
