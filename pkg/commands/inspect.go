package commands

// Inspect tools (2026-12-31): look inside .aia projects and .aix
// extensions without opening the Designer. Community threads keep
// hitting the same walls — an extension update that does not take
// effect inside a project, an import that fails with "null", a
// minSdk nobody can see. These ten commands answer those from the
// file itself: aia info/screens/blocks/extensions/diff, aix
// info/blocks/permissions/manifest, and a markdown report.

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

func zipEntries(path string) (map[string][]byte, []string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, nil, err
	}
	defer zr.Close()
	out := map[string][]byte{}
	var names []string
	seen := map[string]bool{}
	for _, f := range zr.File {
		// A repeated name is ambiguous: zip readers disagree on
		// which copy wins. Identical copies are harmless and
		// counted once; two different text entries under one
		// name are an error, never a silent pick.
		duplicate := seen[f.Name]
		if !duplicate {
			seen[f.Name] = true
			names = append(names, f.Name)
		}
		// Only the small text entries are ever read back. Media
		// assets and bundled jars stay on disk — reading every
		// entry into memory could exhaust a phone on a project
		// with big assets.
		if f.FileInfo().IsDir() || f.UncompressedSize64 > 32<<20 || !inspectTextEntry(f.Name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: entry %s cannot be opened: %w", path, f.Name, err)
		}
		data, err := io.ReadAll(io.LimitReader(rc, 32<<20+1))
		rc.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: entry %s is damaged: %w", path, f.Name, err)
		}
		if len(data) > 32<<20 {
			return nil, nil, fmt.Errorf("%s: entry %s is larger than its header claims", path, f.Name)
		}
		if prev, ok := out[f.Name]; ok && !bytes.Equal(prev, data) {
			return nil, nil, fmt.Errorf("%s: entry %s appears twice with different contents", path, f.Name)
		}
		out[f.Name] = data
	}
	sort.Strings(names)
	return out, names, nil
}

func inspectTextEntry(name string) bool {
	lower := strings.ToLower(name)
	for _, ext := range []string{".scm", ".bky", ".json", ".properties"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func fileHash(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

type aiaScreen struct {
	Name       string
	Components []string // "Name (Type)"
	Blocks     int
	BlockTypes map[string]int
	// Shadow blocks are Blockly's default-value placeholders,
	// not logic the author placed, so they are counted apart
	// instead of inflating the block total.
	Shadows     int
	ShadowTypes map[string]int
}

type aiaInfo struct {
	Name       string
	Screens    []aiaScreen
	Assets     []string
	Extensions []string
}

func parseScm(data []byte) (string, []string) {
	s := string(data)
	if i := strings.Index(s, "{"); i >= 0 {
		s = s[i:]
	}
	if i := strings.LastIndex(s, "}"); i >= 0 {
		s = s[:i+1]
	}
	var root map[string]any
	if json.Unmarshal([]byte(s), &root) != nil {
		return "", nil
	}
	props, _ := root["Properties"].(map[string]any)
	var comps []string
	var walk func(m map[string]any)
	walk = func(m map[string]any) {
		raw, _ := m["$Components"].([]any)
		for _, r := range raw {
			c, _ := r.(map[string]any)
			if c == nil {
				continue
			}
			comps = append(comps, fmt.Sprintf("%s (%s)", strOf(c, "$Name"), strOf(c, "$Type")))
			walk(c)
		}
	}
	if props != nil {
		walk(props)
		return strOf(props, "$Name"), comps
	}
	return "", comps
}

var blockTypeRe = regexp.MustCompile(`<block type="([^"]+)"`)
var shadowTypeRe = regexp.MustCompile(`<shadow type="([^"]+)"`)

func parseAia(path string) (*aiaInfo, error) {
	entries, names, err := zipEntries(path)
	if err != nil {
		return nil, err
	}
	info := &aiaInfo{Name: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))}
	if props, ok := entries["youngandroidproject/project.properties"]; ok {
		for _, line := range strings.Split(string(props), "\n") {
			if strings.HasPrefix(line, "name=") {
				info.Name = strings.TrimSpace(line[5:])
			}
		}
	}
	screens := map[string]*aiaScreen{}
	var order []string
	get := func(n string) *aiaScreen {
		if screens[n] == nil {
			screens[n] = &aiaScreen{Name: n, BlockTypes: map[string]int{}, ShadowTypes: map[string]int{}}
			order = append(order, n)
		}
		return screens[n]
	}
	for _, n := range names {
		switch {
		case strings.HasSuffix(n, ".scm"):
			name, comps := parseScm(entries[n])
			if name == "" {
				name = strings.TrimSuffix(filepath.Base(n), ".scm")
			}
			sc := get(name)
			sc.Components = comps
		case strings.HasSuffix(n, ".bky"):
			sc := get(strings.TrimSuffix(filepath.Base(n), ".bky"))
			for _, m := range blockTypeRe.FindAllStringSubmatch(string(entries[n]), -1) {
				sc.Blocks++
				sc.BlockTypes[m[1]]++
			}
			for _, m := range shadowTypeRe.FindAllStringSubmatch(string(entries[n]), -1) {
				sc.Shadows++
				sc.ShadowTypes[m[1]]++
			}
		case strings.HasPrefix(n, "assets/external_comps/"):
			info.Extensions = append(info.Extensions, n)
		case strings.HasPrefix(n, "assets/") && !strings.HasSuffix(n, "/"):
			info.Assets = append(info.Assets, n)
		}
	}
	sort.Strings(order)
	for _, n := range order {
		info.Screens = append(info.Screens, *screens[n])
	}
	if len(info.Screens) == 0 {
		return nil, fmt.Errorf("%s holds no screens — is it really an .aia?", path)
	}
	return info, nil
}

// Embedded extension folders carry their own components.json, so the
// version actually inside the project can be read back. That is the
// check for "I updated the extension but nothing changed".
func aiaExtensionVersions(path string) ([]string, error) {
	entries, names, err := zipEntries(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, "assets/external_comps/") && strings.HasSuffix(n, "components.json") {
			var comps []map[string]any
			if err := json.Unmarshal(entries[n], &comps); err != nil {
				return nil, fmt.Errorf("%s: %s is not valid JSON: %w", path, n, err)
			}
			for _, c := range comps {
				out = append(out, fmt.Sprintf("%s  version %v  (%s)", strOf(c, "name"), c["version"], strOf(c, "type")))
			}
		}
		if strings.HasPrefix(n, "assets/external_comps/") && strings.HasSuffix(n, ".aix") {
			out = append(out, filepath.Base(n)+"  (bundled .aix file)")
		}
	}
	sort.Strings(out)
	return out, nil
}

func aixBuildInfos(path string) ([]map[string]any, error) {
	entries, names, err := zipEntries(path)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if strings.HasSuffix(n, "component_build_infos.json") {
			var infos []map[string]any
			if err := json.Unmarshal(entries[n], &infos); err != nil {
				return nil, fmt.Errorf("%s: %s is not valid JSON: %w", path, n, err)
			}
			return infos, nil
		}
	}
	return nil, nil
}

// fileSize reports the size or the Stat error; ignoring that
// error and reading Size() off a nil FileInfo panics.
func fileSize(path string) (int64, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// assetDiff compares asset names, not counts: swapping one asset
// for another keeps the count and must still show up.
func assetDiff(oldAssets, newAssets []string) (added, removed []string) {
	oldSet := map[string]bool{}
	for _, n := range oldAssets {
		oldSet[n] = true
	}
	newSet := map[string]bool{}
	for _, n := range newAssets {
		newSet[n] = true
		if !oldSet[n] {
			added = append(added, n)
		}
	}
	for _, n := range oldAssets {
		if !newSet[n] {
			removed = append(removed, n)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

type blockCount struct {
	name  string
	count int
}

// sortedBlockTypes orders by count, then name, so equal counts
// print the same way every run instead of in map order.
func sortedBlockTypes(types map[string]int) []blockCount {
	var rows []blockCount
	for name, count := range types {
		rows = append(rows, blockCount{name, count})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].count != rows[j].count {
			return rows[i].count > rows[j].count
		}
		return rows[i].name < rows[j].name
	})
	return rows
}

var permissionNotes = map[string]string{
	"android.permission.CAMERA":                     "camera — Play asks for a declaration",
	"android.permission.RECORD_AUDIO":               "microphone — Play asks for a declaration",
	"android.permission.ACCESS_FINE_LOCATION":       "precise location — Play asks for a declaration",
	"android.permission.ACCESS_BACKGROUND_LOCATION": "background location — Play review is strict",
	"android.permission.READ_CONTACTS":              "contacts — Play asks for a declaration",
	"android.permission.SEND_SMS":                   "sending SMS — Play restricts this hard",
	"android.permission.READ_SMS":                   "reading SMS — Play restricts this hard",
	"android.permission.CALL_PHONE":                 "phone calls",
	"android.permission.WRITE_EXTERNAL_STORAGE":     "old storage write — ignored on Android 11+",
	"android.permission.READ_EXTERNAL_STORAGE":      "old storage read — replaced by media permissions",
	"android.permission.POST_NOTIFICATIONS":         "notifications (Android 13+ runtime ask)",
	"android.permission.INTERNET":                   "internet access",
	"android.permission.BLUETOOTH_CONNECT":          "Bluetooth connect (runtime ask)",
	"android.permission.SYSTEM_ALERT_WINDOW":        "draw over other apps — special access",
	"android.permission.REQUEST_INSTALL_PACKAGES":   "install other apps — Play restricts this",
}

func subCmd(c *cobra.Command) *cobra.Command {
	c.GroupID = ""
	return c
}

func registerInspectCommands(rootCmd *cobra.Command) {
	aiaCmd := &cobra.Command{Use: "aia", Short: "Inspect an .aia project file without opening the Designer."}
	aiaCmd.GroupID = "tooling"
	aixCmd := &cobra.Command{Use: "aix", Short: "Inspect an .aix extension file without importing it."}
	aixCmd.GroupID = "tooling"

	// 1 — aia info
	aiaCmd.AddCommand(subCmd(proposalCmd("info <file.aia>", "Project summary: screens, components, blocks, assets, extensions.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		info, err := parseAia(args[0])
		if err != nil {
			return err
		}
		size, err := fileSize(args[0])
		if err != nil {
			return err
		}
		fmt.Printf("%s  (%d bytes)\nSHA-256 %s\n", info.Name, size, fileHash(args[0]))
		blocks, comps := 0, 0
		for _, s := range info.Screens {
			blocks += s.Blocks
			comps += len(s.Components)
		}
		fmt.Printf("Screens %d · components %d · blocks %d · assets %d · extension entries %d\n",
			len(info.Screens), comps, blocks, len(info.Assets), len(info.Extensions))
		for _, s := range info.Screens {
			fmt.Printf("  %s — %d component(s), %d block(s), %d shadow block(s)\n", s.Name, len(s.Components), s.Blocks, s.Shadows)
		}
		return nil
	})))

	// 2 — aia screens
	aiaCmd.AddCommand(subCmd(proposalCmd("screens <file.aia>", "Component tree of every screen.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		info, err := parseAia(args[0])
		if err != nil {
			return err
		}
		for _, s := range info.Screens {
			fmt.Println(s.Name)
			for _, c := range s.Components {
				fmt.Println("  ", c)
			}
		}
		return nil
	})))

	// 3 — aia blocks
	aiaCmd.AddCommand(subCmd(proposalCmd("blocks <file.aia>", "Block counts by type, per screen.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		info, err := parseAia(args[0])
		if err != nil {
			return err
		}
		for _, s := range info.Screens {
			fmt.Printf("%s — %d block(s), %d shadow block(s)\n", s.Name, s.Blocks, s.Shadows)
			for _, r := range sortedBlockTypes(s.BlockTypes) {
				fmt.Printf("  %4d  %s\n", r.count, r.name)
			}
			for _, r := range sortedBlockTypes(s.ShadowTypes) {
				fmt.Printf("  %4d  shadow %s\n", r.count, r.name)
			}
		}
		return nil
	})))

	// 4 — aia extensions
	aiaCmd.AddCommand(subCmd(proposalCmd("extensions <file.aia>", "Extensions really inside the project, with their versions.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		vers, err := aiaExtensionVersions(args[0])
		if err != nil {
			return err
		}
		if len(vers) == 0 {
			fmt.Println("No external extensions inside this project.")
			return nil
		}
		for _, v := range vers {
			fmt.Println(" ", v)
		}
		fmt.Println("If a version here is older than the .aix you imported, the project never took the update.")
		return nil
	})))

	// 5 — aia diff
	aiaCmd.AddCommand(subCmd(proposalCmd("diff <old.aia> <new.aia>", "What changed between two exports of a project.", cobra.ExactArgs(2), func(cmd *cobra.Command, args []string) error {
		a, err := parseAia(args[0])
		if err != nil {
			return err
		}
		b, err := parseAia(args[1])
		if err != nil {
			return err
		}
		byName := func(info *aiaInfo) map[string]aiaScreen {
			m := map[string]aiaScreen{}
			for _, s := range info.Screens {
				m[s.Name] = s
			}
			return m
		}
		am, bm := byName(a), byName(b)
		changed := false
		var names []string
		for name := range bm {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			bs := bm[name]
			as, ok := am[name]
			if !ok {
				changed = true
				fmt.Printf("+ screen %s (%d components, %d blocks)\n", name, len(bs.Components), bs.Blocks)
				continue
			}
			// Same counts can still hide a swapped component or
			// block type, so compare the lists, not just sizes.
			if strings.Join(as.Components, "|") != strings.Join(bs.Components, "|") ||
				fmt.Sprint(as.BlockTypes) != fmt.Sprint(bs.BlockTypes) ||
				fmt.Sprint(as.ShadowTypes) != fmt.Sprint(bs.ShadowTypes) {
				changed = true
				fmt.Printf("~ %s: components %d -> %d, blocks %d -> %d\n", name, len(as.Components), len(bs.Components), as.Blocks, bs.Blocks)
			}
		}
		var gone []string
		for name := range am {
			if _, ok := bm[name]; !ok {
				gone = append(gone, name)
			}
		}
		sort.Strings(gone)
		for _, name := range gone {
			changed = true
			fmt.Println("- screen", name)
		}
		added, removed := assetDiff(a.Assets, b.Assets)
		for _, n := range added {
			changed = true
			fmt.Println("+ asset", n)
		}
		for _, n := range removed {
			changed = true
			fmt.Println("- asset", n)
		}
		ea, err := aiaExtensionVersions(args[0])
		if err != nil {
			return err
		}
		eb, err := aiaExtensionVersions(args[1])
		if err != nil {
			return err
		}
		if strings.Join(ea, "|") != strings.Join(eb, "|") {
			changed = true
			fmt.Println("Extensions changed:")
			for _, v := range eb {
				fmt.Println("  now:", v)
			}
		}
		if !changed {
			fmt.Println("No differences in screens, components, blocks, assets or extensions.")
		}
		return nil
	})))

	// 6 — aix info
	aixCmd.AddCommand(subCmd(proposalCmd("info <file.aix>", "Extension summary: components, version, minSdk, size.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		comps, err := componentsFromAix(args[0])
		if err != nil {
			return err
		}
		size, err := fileSize(args[0])
		if err != nil {
			return err
		}
		fmt.Printf("%s  (%d bytes, Designer limit 4 MB)\nSHA-256 %s\n", filepath.Base(args[0]), size, fileHash(args[0]))
		infos, err := aixBuildInfos(args[0])
		if err != nil {
			return err
		}
		for _, c := range comps {
			fmt.Printf("  %s  version %v", strOf(c, "name"), c["version"])
			// Match by type, not position: the two files do not
			// promise the same component order.
			for _, info := range infos {
				if strOf(info, "type") == strOf(c, "type") {
					if v, ok := info["androidMinSdk"]; ok {
						fmt.Printf("  minSdk %v", v)
					}
					break
				}
			}
			fmt.Println()
			if d := strOf(c, "description"); d != "" {
				fmt.Println("    ", d)
			}
		}
		return nil
	})))

	// 7 — aix blocks
	aixCmd.AddCommand(subCmd(proposalCmd("blocks <file.aix>", "Every block the extension gives: events, methods, properties.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		comps, err := componentsFromAix(args[0])
		if err != nil {
			return err
		}
		for _, c := range comps {
			fmt.Println(strOf(c, "name"))
			for _, ev := range listOf(c, "events") {
				fmt.Println("  when", strOf(ev, "name"))
			}
			for _, m := range listOf(c, "methods") {
				fmt.Println("  call", strOf(m, "name"))
			}
			for _, p := range listOf(c, "properties") {
				fmt.Println("  property", strOf(p, "name"))
			}
		}
		return nil
	})))

	// 8 — aix permissions
	aixCmd.AddCommand(subCmd(proposalCmd("permissions <file.aix>", "Permissions the extension adds, with plain notes.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		infos, err := aixBuildInfos(args[0])
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, info := range infos {
			raw, _ := info["permissions"].([]any)
			for _, r := range raw {
				if s, ok := r.(string); ok {
					seen[s] = true
				}
			}
		}
		if len(seen) == 0 {
			fmt.Println("This extension adds no permissions.")
			return nil
		}
		var perms []string
		for p := range seen {
			perms = append(perms, p)
		}
		sort.Strings(perms)
		for _, p := range perms {
			if note := permissionNotes[p]; note != "" {
				fmt.Printf("  %s — %s\n", p, note)
			} else {
				fmt.Println(" ", p)
			}
		}
		return nil
	})))

	// 9 — aix manifest
	aixCmd.AddCommand(subCmd(proposalCmd("manifest <file.aix>", "Build-info entries the app builder will merge.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		infos, err := aixBuildInfos(args[0])
		if err != nil {
			return err
		}
		if len(infos) == 0 {
			return fmt.Errorf("%s holds no component_build_infos.json", args[0])
		}
		for _, info := range infos {
			fmt.Println(strOf(info, "type"))
			for _, k := range []string{"androidMinSdk", "libraries", "native", "activities", "services", "broadcastReceivers", "contentProviders", "assets"} {
				if v, ok := info[k]; ok {
					fmt.Printf("  %s: %v\n", k, v)
				}
			}
		}
		return nil
	})))

	// 10 — report
	var reportOut string
	reportCmd := proposalCmd("report <file.aia|file.aix>", "Write a markdown report of a project or extension file.", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string) error {
		var b strings.Builder
		if strings.HasSuffix(strings.ToLower(args[0]), ".aia") {
			info, err := parseAia(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "# %s\n\nSHA-256 `%s`\n\n", info.Name, fileHash(args[0]))
			for _, s := range info.Screens {
				fmt.Fprintf(&b, "## %s\n\n%d components, %d blocks, %d shadow blocks.\n\n", s.Name, len(s.Components), s.Blocks, s.Shadows)
				for _, c := range s.Components {
					fmt.Fprintf(&b, "- %s\n", c)
				}
				b.WriteString("\n")
			}
			vers, err := aiaExtensionVersions(args[0])
			if err != nil {
				return err
			}
			if len(vers) > 0 {
				b.WriteString("## Extensions inside\n\n")
				for _, v := range vers {
					fmt.Fprintf(&b, "- %s\n", v)
				}
			}
		} else {
			comps, err := componentsFromAix(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "# %s\n\nSHA-256 `%s`\n\n", filepath.Base(args[0]), fileHash(args[0]))
			for _, c := range comps {
				fmt.Fprintf(&b, "## %s (version %v)\n\n%s\n\n", strOf(c, "name"), c["version"], strOf(c, "description"))
				for _, ev := range listOf(c, "events") {
					fmt.Fprintf(&b, "- when **%s**\n", strOf(ev, "name"))
				}
				for _, m := range listOf(c, "methods") {
					fmt.Fprintf(&b, "- call **%s**\n", strOf(m, "name"))
				}
				for _, p := range listOf(c, "properties") {
					fmt.Fprintf(&b, "- property **%s**\n", strOf(p, "name"))
				}
				b.WriteString("\n")
			}
		}
		out := reportOut
		if out == "" {
			out = strings.TrimSuffix(args[0], filepath.Ext(args[0])) + "-report.md"
		}
		if err := os.WriteFile(out, []byte(b.String()), 0644); err != nil {
			return err
		}
		fmt.Println("✓ Report written:", out)
		return nil
	})
	reportCmd.Flags().StringVar(&reportOut, "out", "", "output markdown path")

	rootCmd.AddCommand(aiaCmd, aixCmd, reportCmd)
}
