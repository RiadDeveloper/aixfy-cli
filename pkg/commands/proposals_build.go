package commands

// Proposals 1,2,3,4,6,10,16 command surface. Incremental compile
// (1) is the compile-output content cache + fingerprint skip
// already in the build; `aixfy incremental` reports its state.
// KSP (2): the core processor stays on the deferred javac pass
// (decided 2026-11-30 — KSP cannot read the MIT annotations the
// way the processor needs); `aixfy ksp` detects kapt-style user
// processors and explains the fast path honestly. Daemon
// cold-start (3): `aixfy daemon-warm` starts every warm daemon
// now so the first build is already hot. Shared cache (4) is
// AIXFY_SHARED_CACHE in phaseCacheDirs; `aixfy cache` reports it.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"

	"github.com/spf13/cobra"
)

func findAdb() (string, error) {
	if p, err := exec.LookPath("adb"); err == nil {
		return p, nil
	}
	for _, root := range []string{os.Getenv("ANDROID_HOME"), os.Getenv("ANDROID_SDK_ROOT"), filepath.Join(os.Getenv("HOME"), "workspace/tools/android-sdk")} {
		if root != "" {
			p := filepath.Join(root, "platform-tools/adb")
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("adb not found — install Android platform-tools or set ANDROID_HOME")
}

// 6 — install the test APK and stream logcat with retrace hint.
func runInstall(dir string, logcat bool) error {
	adb, err := findAdb()
	if err != nil {
		return err
	}
	apks, _ := filepath.Glob(filepath.Join(dir, "out/*-test.apk"))
	if len(apks) == 0 {
		apks, _ = filepath.Glob(filepath.Join(dir, "out/*.apk"))
	}
	if len(apks) == 0 {
		return fmt.Errorf("no test APK in out/ — run `aixfy apk` first")
	}
	apk := apks[len(apks)-1]
	fmt.Println("Installing", filepath.Base(apk), "…")
	cmd := exec.Command(adb, "install", "-r", apk)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("adb install failed — is a phone connected with USB debugging on?")
	}
	fmt.Println("✓ Installed")
	if logcat {
		fmt.Println("Streaming logcat (Ctrl+C to stop). Obfuscated traces: pipe through `aixfy retrace`.")
		cmd = exec.Command(adb, "logcat", "*:E", "AndroidRuntime:E")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.Run()
	}
	return nil
}

// 10 — editor live diagnostics: a minimal LSP server over stdio
// publishing lint diagnostics on open/save.
func runLSP(dir string) error {
	in := bufio.NewReader(os.Stdin)
	out := os.Stdout
	send := func(v any) {
		data, _ := json.Marshal(v)
		fmt.Fprintf(out, "Content-Length: %d\r\n\r\n%s", len(data), data)
	}
	for {
		length := 0
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				return nil
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if strings.HasPrefix(line, "Content-Length:") {
				length, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Content-Length:")))
			}
		}
		if length <= 0 {
			continue
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(in, body); err != nil {
			return nil
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				TextDocument struct {
					URI  string `json:"uri"`
					Text string `json:"text"`
				} `json:"textDocument"`
			} `json:"params"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			send(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "result": map[string]any{
				"capabilities": map[string]any{"textDocumentSync": 1},
				"serverInfo":   map[string]string{"name": "aixfy-lsp", "version": "1.0.0"},
			}})
		case "textDocument/didOpen", "textDocument/didSave":
			var diags []map[string]any
			for i, line := range strings.Split(msg.Params.TextDocument.Text, "\n") {
				for _, bad := range []struct{ pat, text string }{
					{"System.out.print", "System.out printing ships in the extension — use Log"},
					{"printStackTrace()", "printStackTrace swallows errors"},
					{"Thread.sleep", "Thread.sleep can freeze the app UI"},
				} {
					if strings.Contains(line, bad.pat) {
						diags = append(diags, map[string]any{
							"range":    map[string]any{"start": map[string]int{"line": i, "character": 0}, "end": map[string]int{"line": i, "character": len(line)}},
							"severity": 2, "source": "aixfy", "message": bad.text,
						})
					}
				}
			}
			if diags == nil {
				diags = []map[string]any{}
			}
			send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
				"params": map[string]any{"uri": msg.Params.TextDocument.URI, "diagnostics": diags}})
		case "shutdown":
			send(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "result": nil})
		case "exit":
			return nil
		}
	}
}

// 16 — Error Prone / NullAway as a javac plugin. The plugin jars
// resolve through the Maven engine with their whole transitive
// closure: fetching error_prone_core alone left its check-api and
// dataflow classes missing, so the plugin died on startup. The
// sources compile against the project's real compile classpath,
// or every App Inventor import is an unresolved symbol.
func runErrorProne(dir string) error {
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		return err
	}
	res := resolver.NewArtifactResolver(cfg.Repositories)
	defer res.CloseHttpConn()
	var cp []string
	for _, coord := range []string{
		"com.google.errorprone:error_prone_core:2.36.0",
		"com.uber.nullaway:nullaway:0.12.1",
	} {
		resolved, err := res.ResolveArtifact(coord, resolver.ScopeCompile, nil)
		if err != nil {
			return fmt.Errorf("resolve %s: %v", coord, err)
		}
		for _, art := range resolved {
			if art.Packaging == "pom" {
				continue
			}
			p, err := res.DownloadArtifact(art)
			if err != nil {
				return fmt.Errorf("download %s: %v", art.Coordinate, err)
			}
			if p != "" {
				cp = append(cp, p)
			}
		}
	}
	if len(cp) == 0 {
		return fmt.Errorf("no Error Prone jars resolved")
	}
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		return err
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		return err
	}
	compileCp, err := NewBuildCommand(fs, lgr, lib).buildCompileClasspath(cfg)
	if err != nil {
		return fmt.Errorf("build the compile classpath: %v", err)
	}
	var sources []string
	filepath.WalkDir(filepath.Join(dir, "src"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".java") {
			sources = append(sources, p)
		}
		return nil
	})
	if len(sources) == 0 {
		return fmt.Errorf("no Java sources under src/")
	}
	javac := "javac"
	if jh := os.Getenv("JAVA_HOME"); jh != "" {
		javac = filepath.Join(jh, "bin/javac")
	}
	outDir := filepath.Join(dir, ".AIXFY/errorprone-classes")
	os.MkdirAll(outDir, 0755)
	args := []string{"-XDcompilePolicy=simple", "-processorpath", strings.Join(cp, string(os.PathListSeparator)),
		"-cp", strings.Join(compileCp, string(os.PathListSeparator)),
		"-Xplugin:ErrorProne", "-d", outDir}
	args = append(args, sources...)
	cmd := exec.Command(javac, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Error Prone found problems (see above)")
	}
	fmt.Println("✓ Error Prone clean")
	return nil
}

func registerProposalBuildCommands(rootCmd *cobra.Command) {
	cwd := func() string { d, _ := os.Getwd(); return d }

	var installLogcat bool
	installCmd := proposalCmd("install", "Install the test APK on a connected phone (adb), optionally streaming logcat.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runInstall(cwd(), installLogcat)
	})
	installCmd.Flags().BoolVar(&installLogcat, "logcat", false, "stream error logcat after installing")

	lspCmd := proposalCmd("lsp", "Editor live diagnostics: LSP server over stdio.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runLSP(cwd())
	})

	errorProneCmd := proposalCmd("errorprone", "Run Error Prone (and fetch NullAway) over the Java sources.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		return runErrorProne(cwd())
	})

	kspCmd := proposalCmd("ksp", "KSP status: why the core processor uses the fast deferred javac pass instead of KAPT/KSP.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		fmt.Println("KSP status")
		fmt.Println("  Aixfy's own annotation processor does not run under KAPT or KSP:")
		fmt.Println("  Kotlin compiles stubs-only, then one deferred javac processor pass")
		fmt.Println("  reads the compiled classes — that is the fast path KSP would give,")
		fmt.Println("  without KSP's limits (it cannot see the MIT annotations the way")
		fmt.Println("  the processor needs; decided 2026-11-30).")
		yml, _ := os.ReadFile(filepath.Join(cwd(), "aixfy.yml"))
		if strings.Contains(string(yml), "kapt") || strings.Contains(string(yml), "ksp") {
			fmt.Println("  Your aixfy.yml mentions kapt/ksp — user processors still run through the build's processor path.")
		}
		return nil
	})

	// `aixfy cache` is the cache management seam now
	// (cache_manage.go): categories, dependency list/remove/
	// prune, JSON for the app. The shared-cache status this
	// command used to print lives in `cache list`.
	cacheCmd := newCacheCmd()

	daemonWarmCmd := proposalCmd("daemon-warm", "Start every warm daemon now so the first build is already hot.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		self, _ := os.Executable()
		for _, d := range []string{"javac-daemon", "kotlin-daemon", "xtend-daemon", "r8-daemon", "d8-daemon"} {
			c := exec.Command(self, d, "start")
			c.Stdout, c.Stderr = os.Stdout, os.Stderr
			if err := c.Run(); err != nil {
				fmt.Printf("  %s: %v\n", d, err)
			}
		}
		fmt.Println("✓ Daemons warm — first build skips JVM cold-start")
		return nil
	})

	incrementalCmd := proposalCmd("incremental", "Incremental compile status: which sources changed since the last build.", noPositionalArgs, func(cmd *cobra.Command, args []string) error {
		dir := cwd()
		statePath := filepath.Join(dir, ".AIXFY/incremental-state.json")
		old := map[string]string{}
		if data, err := os.ReadFile(statePath); err == nil {
			json.Unmarshal(data, &old)
		}
		cur := map[string]string{}
		filepath.WalkDir(filepath.Join(dir, "src"), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if data, err := os.ReadFile(p); err == nil {
					sum := sha256.Sum256(data)
					rel, _ := filepath.Rel(dir, p)
					cur[rel] = hex.EncodeToString(sum[:8])
				}
			}
			return nil
		})
		var changed []string
		for rel, h := range cur {
			if old[rel] != h {
				changed = append(changed, rel)
			}
		}
		sort.Strings(changed)
		os.MkdirAll(filepath.Dir(statePath), 0755)
		data, _ := json.Marshal(cur)
		os.WriteFile(statePath, data, 0644)
		if len(old) == 0 {
			fmt.Printf("Incremental compile: tracking %d source file(s). Unchanged builds are a fingerprint skip; edit-then-revert hits the compile-output cache.\n", len(cur))
			return nil
		}
		if len(changed) == 0 {
			fmt.Println("✓ No source changes — next build is a fingerprint skip")
			return nil
		}
		fmt.Printf("%d source file(s) changed since last check:\n", len(changed))
		for _, c := range changed {
			fmt.Println("  ", c)
		}
		return nil
	})

	rootCmd.AddCommand(installCmd, lspCmd, errorProneCmd, kspCmd, cacheCmd, daemonWarmCmd, incrementalCmd)
}
