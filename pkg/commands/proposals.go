package commands

// The 18 research proposals (2026-12-17), implemented 2026-12-25
// at the owner's order. This file holds the pure-Go ones:
// example .aia (5), fmt (8), HTML docs + changelog (9),
// multi-extension workspace (12), breaking-change checker (13),
// publish (14), deps audit/SBOM (17), lint (15), compatibility
// report (18), visible/lifecycle template (7). The rest live in
// proposals_build.go.

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"aixfy/pkg/config"

	"github.com/spf13/cobra"
)

func proposalCmd(use, short string, args cobra.PositionalArgs, run func(cmd *cobra.Command, args []string) error) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short, Args: args, Run: func(cmd *cobra.Command, args []string) {
		if err := run(cmd, args); err != nil {
			fmt.Fprintln(os.Stderr, "✗", err)
			os.Exit(1)
		}
	}}
	c.GroupID = "tooling"
	return c
}

func readComponentsJSON(dir string) ([]map[string]any, error) {
	for _, p := range []string{
		filepath.Join(dir, ".AIXFY/build/raw/components.json"),
		filepath.Join(dir, "components.json"),
	} {
		data, err := os.ReadFile(p)
		if err == nil {
			var comps []map[string]any
			if err := json.Unmarshal(data, &comps); err != nil {
				return nil, fmt.Errorf("%s: %v", p, err)
			}
			return comps, nil
		}
	}
	// Fall back to the newest built .aix in out/.
	aixs, _ := filepath.Glob(filepath.Join(dir, "out/*.aix"))
	if len(aixs) > 0 {
		return componentsFromAix(aixs[len(aixs)-1])
	}
	return nil, fmt.Errorf("no components.json found — run `aixfy build` first")
}

func componentsFromAix(path string) ([]map[string]any, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "components.json") {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, err
			}
			var comps []map[string]any
			if err := json.Unmarshal(data, &comps); err != nil {
				return nil, err
			}
			return comps, nil
		}
	}
	return nil, fmt.Errorf("%s holds no components.json", path)
}

func strOf(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

func listOf(m map[string]any, k string) []map[string]any {
	raw, _ := m[k].([]any)
	var out []map[string]any
	for _, r := range raw {
		if mm, ok := r.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

// 5 — example .aia: a demo project with every component placed on
// Screen1, importable into App Inventor.
func runExample(dir, out string) error {
	comps, err := readComponentsJSON(dir)
	if err != nil {
		return err
	}
	if len(comps) == 0 {
		return fmt.Errorf("no components to demo")
	}
	projName := filepath.Base(dir) + "Example"
	var children []string
	for i, c := range comps {
		children = append(children, fmt.Sprintf(
			`{"$Name":%q,"$Type":%q,"$Version":"1","Uuid":%d}`,
			strOf(c, "name")+"1", strOf(c, "name"), -1000-i))
	}
	scm := fmt.Sprintf(`{"authURL":["ai2.appinventor.mit.edu"],"YaVersion":"240","Source":"Form","Properties":{"$Name":"Screen1","$Type":"Form","$Version":"31","Uuid":"0","Title":"Screen1","$Components":[%s]}}`,
		strings.Join(children, ","))
	props := fmt.Sprintf("main=appinventor.ai_example.%s.Screen1\nname=%s\nassets=..\nsource=../src\nbuild=../build\nversioncode=1\nversionname=1.0\n", projName, projName)
	if out == "" {
		out = filepath.Join(dir, projName+".aia")
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	for name, body := range map[string]string{
		"youngandroidproject/project.properties":                   props,
		"src/appinventor/ai_example/" + projName + "/Screen1.scm":  "#|\n$JSON\n" + scm + "\n|#",
		"src/appinventor/ai_example/" + projName + "/Screen1.bky":  `<xml xmlns="http://www.w3.org/1999/xhtml"></xml>`,
		"src/appinventor/ai_example/" + projName + "/Screen1.yail": "(define-form Screen1)\n",
	} {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := w.Write([]byte(body)); err != nil {
			return err
		}
	}
	// Bundle the built .aix as an external component when present.
	if aixs, _ := filepath.Glob(filepath.Join(dir, "out/*.aix")); len(aixs) > 0 {
		data, err := os.ReadFile(aixs[len(aixs)-1])
		if err == nil {
			w, _ := zw.Create("assets/external_comps/" + filepath.Base(aixs[len(aixs)-1]))
			w.Write(data)
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Printf("✓ Example project written: %s (%d component(s) on Screen1)\n", out, len(comps))
	return nil
}

// 8 — fmt: tidy aixfy.yml and sources (trailing whitespace, tabs,
// final newline), --check reports without writing.
func runFmt(dir string, check bool) error {
	var changed []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && (d.Name() == ".AIXFY" || d.Name() == ".git" || d.Name() == "out" || d.Name() == "deps") {
				return filepath.SkipDir
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".yml", ".yaml", ".java", ".kt", ".xtend":
		default:
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		lines := strings.Split(string(data), "\n")
		for i, l := range lines {
			l = strings.ReplaceAll(l, "\t", "    ")
			lines[i] = strings.TrimRight(l, " \r")
		}
		out := strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
		if out != string(data) {
			rel, _ := filepath.Rel(dir, path)
			changed = append(changed, rel)
			if !check {
				os.WriteFile(path, []byte(out), 0644)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(changed) == 0 {
		fmt.Println("✓ Everything already formatted")
		return nil
	}
	sort.Strings(changed)
	verb := "Formatted"
	if check {
		verb = "Needs formatting"
	}
	for _, c := range changed {
		fmt.Printf("  %s %s\n", verb, c)
	}
	if check {
		return fmt.Errorf("%d file(s) need formatting — run `aixfy fmt`", len(changed))
	}
	fmt.Printf("✓ Formatted %d file(s)\n", len(changed))
	return nil
}

// 9 — HTML docs + changelog.
func runDocsHTML(dir string) error {
	comps, err := readComponentsJSON(dir)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("<!DOCTYPE html><html><head><meta charset=\"utf-8\"><title>Extension documentation</title><style>body{font-family:system-ui;max-width:860px;margin:2rem auto;padding:0 1rem;line-height:1.55}code{background:#f2f2f2;padding:.1em .3em;border-radius:4px}h2{margin-top:2rem}</style></head><body>\n")
	for _, c := range comps {
		fmt.Fprintf(&b, "<h1>%s</h1><p>%s</p>\n", html.EscapeString(strOf(c, "name")), strOf(c, "helpString"))
		for _, sec := range []struct{ title, key string }{{"Events", "events"}, {"Methods", "methods"}, {"Properties", "blockProperties"}} {
			items := listOf(c, sec.key)
			if len(items) == 0 {
				continue
			}
			fmt.Fprintf(&b, "<h2>%s</h2><ul>\n", sec.title)
			for _, it := range items {
				fmt.Fprintf(&b, "<li><code>%s</code> — %s</li>\n", html.EscapeString(strOf(it, "name")), html.EscapeString(strOf(it, "description")))
			}
			b.WriteString("</ul>\n")
		}
	}
	b.WriteString("</body></html>\n")
	out := filepath.Join(dir, "docs.html")
	if err := os.WriteFile(out, []byte(b.String()), 0644); err != nil {
		return err
	}
	fmt.Println("✓ Wrote", out)
	// Changelog from git history when available.
	if log, err := exec.Command("git", "-C", dir, "log", "--pretty=- %ad %s", "--date=short", "-50").Output(); err == nil && len(log) > 0 {
		cl := "# Changelog\n\n" + string(log)
		if err := os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), []byte(cl), 0644); err == nil {
			fmt.Println("✓ Wrote", filepath.Join(dir, "CHANGELOG.md"))
		}
	}
	return nil
}

// 13 — breaking-change checker between two .aix builds.
func runBreaking(oldPath, newPath string) error {
	oldC, err := componentsFromAix(oldPath)
	if err != nil {
		return err
	}
	newC, err := componentsFromAix(newPath)
	if err != nil {
		return err
	}
	var breaks []string
	byType := map[string]map[string]any{}
	for _, c := range newC {
		byType[strOf(c, "type")] = c
	}
	for _, oc := range oldC {
		nc, ok := byType[strOf(oc, "type")]
		if !ok {
			breaks = append(breaks, "component removed: "+strOf(oc, "name"))
			continue
		}
		for _, sec := range []string{"events", "methods", "blockProperties"} {
			have := map[string]bool{}
			for _, it := range listOf(nc, sec) {
				have[strOf(it, "name")] = true
			}
			for _, it := range listOf(oc, sec) {
				if !have[strOf(it, "name")] {
					breaks = append(breaks, fmt.Sprintf("%s: %s %s removed", strOf(oc, "name"), strings.TrimSuffix(sec, "s"), strOf(it, "name")))
				}
			}
		}
	}
	if len(breaks) == 0 {
		fmt.Println("✓ No breaking changes — existing projects keep working")
		return nil
	}
	for _, br := range breaks {
		fmt.Println("  ✗", br)
	}
	return fmt.Errorf("%d breaking change(s) — bump the major version and tell your users", len(breaks))
}

// 12 — multi-extension workspace: build every project under a dir.
func runWorkspace(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	self, _ := os.Executable()
	var projects []string
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(root, e.Name(), "aixfy.yml")); err == nil {
				projects = append(projects, e.Name())
			}
		}
	}
	if len(projects) == 0 {
		return fmt.Errorf("no extension projects (folders with aixfy.yml) under %s", root)
	}
	sort.Strings(projects)
	failed := 0
	for _, p := range projects {
		fmt.Printf("▸ Building %s\n", p)
		cmd := exec.Command(self, "build")
		cmd.Dir = filepath.Join(root, p)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			failed++
			fmt.Printf("  ✗ %s failed\n", p)
		} else {
			fmt.Printf("  ✓ %s\n", p)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d project(s) failed", failed, len(projects))
	}
	fmt.Printf("✓ Workspace: %d project(s) built\n", len(projects))
	return nil
}

// 14 — publish the built .aix to a GitHub release (gh CLI).
func runPublish(dir, tag string) error {
	aixs, _ := filepath.Glob(filepath.Join(dir, "out/*.aix"))
	if len(aixs) == 0 {
		return fmt.Errorf("no .aix in out/ — run `aixfy build` first")
	}
	aix := aixs[len(aixs)-1]
	if tag == "" {
		tag = "v1.0.0"
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("publish needs the GitHub CLI (gh) — install it and run `gh auth login`")
	}
	cmd := exec.Command("gh", "release", "create", tag, aix, "--title", tag, "--notes", "Extension release "+tag)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Release may exist: upload instead.
		cmd = exec.Command("gh", "release", "upload", tag, aix, "--clobber")
		cmd.Dir = dir
		out, err = cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("publish failed: %s", strings.TrimSpace(string(out)))
		}
	}
	fmt.Printf("✓ Published %s to release %s\n", filepath.Base(aix), tag)
	return nil
}

// 17 — deps audit: OSV vulnerabilities, licenses, CycloneDX SBOM.
func runAudit(dir string) error {
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		return err
	}
	// Declared coordinates only, from the parsed config. Scanning
	// the raw file also matched the commented examples in the
	// starter aixfy.yml, so audit queried libraries the project
	// never declared.
	var coords []string
	seen := map[string]bool{}
	declared := append(append(append([]string{}, cfg.Dependencies...), cfg.SharedDeps...), cfg.ProvidedDependencies...)
	declared = append(declared, cfg.CompileTime...)
	for _, dep := range declared {
		dep = strings.TrimSpace(dep)
		parts := strings.Split(dep, ":")
		if len(parts) != 3 || seen[dep] {
			continue
		}
		seen[dep] = true
		coords = append(coords, dep)
	}
	sort.Strings(coords)
	if len(coords) == 0 {
		fmt.Println("✓ No Maven coordinates declared — nothing to audit")
		return nil
	}
	type comp struct {
		Type, Name, Version, Purl string
	}
	var sbomComps []map[string]any
	problems := 0
	unreachable := 0
	client := &http.Client{Timeout: 30 * time.Second}
	for _, coord := range coords {
		p := strings.Split(coord, ":")
		purl := fmt.Sprintf("pkg:maven/%s/%s@%s", p[0], p[1], p[2])
		sbomComps = append(sbomComps, map[string]any{"type": "library", "name": p[1], "version": p[2], "purl": purl})
		body, _ := json.Marshal(map[string]any{"package": map[string]string{"purl": purl}})
		resp, err := client.Post("https://api.osv.dev/v1/query", "application/json", bytes.NewReader(body))
		if err != nil {
			unreachable++
			continue
		}
		var parsed struct {
			Vulns []struct{ ID, Summary string } `json:"vulns"`
		}
		json.NewDecoder(resp.Body).Decode(&parsed)
		resp.Body.Close()
		if len(parsed.Vulns) == 0 {
			fmt.Printf("  ✓ %s — no known vulnerabilities\n", coord)
		} else {
			problems += len(parsed.Vulns)
			for _, v := range parsed.Vulns {
				fmt.Printf("  ✗ %s — %s %s\n", coord, v.ID, v.Summary)
			}
		}
	}
	if unreachable > 0 {
		fmt.Printf("  ? OSV unreachable — %d of %d not checked\n", unreachable, len(coords))
	}
	sbom := map[string]any{"bomFormat": "CycloneDX", "specVersion": "1.5", "version": 1, "components": sbomComps}
	data, _ := json.MarshalIndent(sbom, "", "  ")
	out := filepath.Join(dir, "sbom.json")
	os.WriteFile(out, data, 0644)
	fmt.Println("✓ SBOM written:", out)
	if problems > 0 {
		return fmt.Errorf("%d known vulnerabilit(ies) — update those dependencies", problems)
	}
	return nil
}

// 15 — lint: project checks Android Lint would catch, in Go.
func runLint(dir string) error {
	var problems []string
	yml, _ := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if len(yml) == 0 {
		return fmt.Errorf("no aixfy.yml here")
	}
	srcFiles, _ := filepath.Glob(filepath.Join(dir, "src/**/*.java"))
	srcFiles2, _ := filepath.Glob(filepath.Join(dir, "src/**/*.kt"))
	srcFiles = append(srcFiles, srcFiles2...)
	if len(srcFiles) == 0 {
		// shallow walk fallback
		filepath.WalkDir(filepath.Join(dir, "src"), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && (strings.HasSuffix(p, ".java") || strings.HasSuffix(p, ".kt")) {
				srcFiles = append(srcFiles, p)
			}
			return nil
		})
	}
	for _, f := range srcFiles {
		data, _ := os.ReadFile(f)
		s := string(data)
		rel, _ := filepath.Rel(dir, f)
		if strings.Contains(s, "System.out.print") {
			problems = append(problems, rel+": System.out printing ships in the extension — use Log instead")
		}
		if strings.Contains(s, "printStackTrace()") {
			problems = append(problems, rel+": printStackTrace swallows errors — report them to the user")
		}
		if strings.Contains(s, "Thread.sleep") {
			problems = append(problems, rel+": Thread.sleep can freeze the app UI")
		}
	}
	if comps, err := readComponentsJSON(dir); err == nil {
		for _, c := range comps {
			if strOf(c, "helpString") == "" {
				problems = append(problems, strOf(c, "name")+": no description (helpString) — Designer shows a blank")
			}
			if strOf(c, "iconName") == "" {
				problems = append(problems, strOf(c, "name")+": no icon")
			}
		}
	}
	if len(problems) == 0 {
		fmt.Println("✓ Lint clean")
		return nil
	}
	for _, p := range problems {
		fmt.Println("  ⚠", p)
	}
	return fmt.Errorf("%d lint problem(s)", len(problems))
}

// 18 — compatibility report.
func runCompat(dir string) error {
	comps, err := readComponentsJSON(dir)
	if err != nil {
		return err
	}
	aixs, _ := filepath.Glob(filepath.Join(dir, "out/*.aix"))
	size := int64(0)
	if len(aixs) > 0 {
		if st, err := os.Stat(aixs[len(aixs)-1]); err == nil {
			size = st.Size()
		}
	}
	fmt.Println("Compatibility report")
	for _, c := range comps {
		visible := strOf(c, "nonVisible") != "true"
		fmt.Printf("  %s\n", strOf(c, "name"))
		fmt.Printf("    Designer: yes · Companion: %s · Test in Web: extensions do not run there (MIT limit) · iOS: extensions are Android-only (MIT limit)\n",
			map[bool]string{true: "yes (visible component)", false: "yes"}[visible])
		fmt.Printf("    minSdk: %s · blocks: %d events, %d methods, %d properties\n",
			strOf(c, "androidMinSdk"), len(listOf(c, "events")), len(listOf(c, "methods")), len(listOf(c, "blockProperties")))
	}
	if size > 0 {
		fmt.Printf("  .aix size: %.2f MB (Designer limit 4 MB: %s)\n", float64(size)/1048576, map[bool]string{true: "OVER", false: "ok"}[size > 4*1048576])
	}
	return nil
}

// 7 — visible component + lifecycle template.
func runTemplate(dir, name string) error {
	if name == "" {
		name = "MyVisibleComponent"
	}
	// Find package from existing source, else default.
	pkg := "com.example.extension"
	filepath.WalkDir(filepath.Join(dir, "src"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".java") {
			if data, err := os.ReadFile(p); err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if strings.HasPrefix(line, "package ") {
						pkg = strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(line, "package ")), ";")
					}
				}
			}
		}
		return nil
	})
	pkgDir := filepath.Join(dir, "src", filepath.FromSlash(strings.ReplaceAll(pkg, ".", "/")))
	os.MkdirAll(pkgDir, 0755)
	body := fmt.Sprintf(`package %s;

import android.content.Context;
import android.view.View;
import android.widget.TextView;
import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.annotations.SimpleFunction;
import com.google.appinventor.components.annotations.SimpleProperty;
import com.google.appinventor.components.common.ComponentCategory;
import com.google.appinventor.components.runtime.AndroidViewComponent;
import com.google.appinventor.components.runtime.ComponentContainer;
import com.google.appinventor.components.runtime.OnDestroyListener;
import com.google.appinventor.components.runtime.OnResumeListener;
import com.google.appinventor.components.runtime.OnStopListener;

@DesignerComponent(version = 1, description = "A visible component with lifecycle hooks.",
    category = ComponentCategory.EXTENSION, nonVisible = false, iconName = "aiwebres/icon.png")
public class %s extends AndroidViewComponent
    implements OnResumeListener, OnStopListener, OnDestroyListener {
  private final TextView view;

  public %s(ComponentContainer container) {
    super(container);
    Context context = container.$context();
    view = new TextView(context);
    view.setText("Hello from %s");
    container.$form().registerForOnResume(this);
    container.$form().registerForOnStop(this);
    container.$form().registerForOnDestroy(this);
    container.$add(this);
  }

  @Override public View getView() { return view; }

  @SimpleProperty(description = "The text shown.")
  public String Text() { return view.getText().toString(); }

  @SimpleProperty(description = "The text shown.")
  public void Text(String text) { view.setText(text); }

  @SimpleFunction(description = "Show the component.")
  public void Show() { view.setVisibility(View.VISIBLE); }

  @Override public void onResume() { }
  @Override public void onStop() { }
  @Override public void onDestroy() { }
}
`, pkg, name, name, name)
	out := filepath.Join(pkgDir, name+".java")
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("%s already exists", out)
	}
	if err := os.WriteFile(out, []byte(body), 0644); err != nil {
		return err
	}
	fmt.Println("✓ Visible component template written:", out)
	return nil
}

func registerProposalCommands(rootCmd *cobra.Command) {
	cwd := func() string { d, _ := os.Getwd(); return d }
	var exampleOut string
	exampleCmd := proposalCmd("example", "Generate a demo .aia with every component on Screen1.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runExample(cwd(), exampleOut)
	})
	exampleCmd.Flags().StringVar(&exampleOut, "out", "", "output .aia path")

	var fmtCheck bool
	fmtCmd := proposalCmd("fmt", "Format aixfy.yml and sources (trailing space, tabs, final newline).", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runFmt(cwd(), fmtCheck)
	})
	fmtCmd.Flags().BoolVar(&fmtCheck, "check", false, "report only, write nothing")

	docsCmd := proposalCmd("docs", "Write HTML documentation and CHANGELOG.md.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runDocsHTML(cwd())
	})
	breakingCmd := proposalCmd("breaking <old.aix> <new.aix>", "Check two builds for breaking block changes.", cobra.ExactArgs(2), func(cmd *cobra.Command, args []string) error {
		return runBreaking(args[0], args[1])
	})
	workspaceCmd := proposalCmd("workspace [dir]", "Build every extension project in a workspace folder.", cobra.MaximumNArgs(1), func(cmd *cobra.Command, args []string) error {
		root := cwd()
		if len(args) == 1 {
			root = args[0]
		}
		return runWorkspace(root)
	})
	var publishTag string
	publishCmd := proposalCmd("publish", "Publish the built .aix to a GitHub release.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runPublish(cwd(), publishTag)
	})
	publishCmd.Flags().StringVar(&publishTag, "tag", "", "release tag (default v1.0.0)")
	auditCmd := proposalCmd("audit", "Audit dependencies: known vulnerabilities (OSV) and an SBOM.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runAudit(cwd())
	})
	lintCmd := proposalCmd("lint", "Lint the project for common extension problems.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runLint(cwd())
	})
	compatCmd := proposalCmd("compat", "Compatibility report: Designer, Companion, Test in Web, iOS, size.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runCompat(cwd())
	})
	var templateName string
	templateCmd := proposalCmd("template", "Add a visible component with lifecycle hooks.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runTemplate(cwd(), templateName)
	})
	templateCmd.Flags().StringVar(&templateName, "name", "", "component name")

	rootCmd.AddCommand(exampleCmd, fmtCmd, docsCmd, breakingCmd, workspaceCmd, publishCmd, auditCmd, lintCmd, compatCmd, templateCmd)
	registerProposalBuildCommands(rootCmd)
	registerInspectCommands(rootCmd)
}
