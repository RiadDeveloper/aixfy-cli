package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"aixfy/pkg/paths"
	"aixfy/pkg/services"

	"github.com/spf13/cobra"
)

// daemon_config.go — the persistent per-user daemon choice
// (M3-config, speed-mechanism round 2026-12-14; default
// flipped the same day, speed round 2026-12-14b).
//
// Warm daemons are default-on everywhere, desktop and
// Android: the user removed background-build-on-save ("build
// happens when the user builds") and delegated the desktop
// daemon default ("do whatever will be better") — warm
// daemons are what make the explicit build fast (a Kotlin
// edit compiles in ~1s warm instead of ~17s of cold JVM
// class loading). The cost is RAM: the five JVMs together
// hold ~1.09 GB resident while running, each exiting by
// itself after 1800s idle. `aixfy daemon disable` is the
// persistent opt-out for a machine that cannot spare it;
// `aixfy daemon enable` turns them back on;
// `aixfy daemon status` shows the effective state per tool.
//
// Precedence (compilerDaemonEnabled, highest first):
//  1. --no-daemon on the build: off, always.
//  2. AIXFY_NO_DAEMON=1 (truthy): off, always.
//  3. The per-tool env var when set: truthy on, falsy/empty
//     off — an explicit per-shell choice beats the config in
//     both directions.
//  4. This config when present: daemonsEnabled=true is on,
//     false is off (an explicit disable really turns the
//     default off for this user, on desktop and Android).
//  5. No config: the default — on, desktop and Android.
//
// The config lives in the per-user Aixfy data dir
// (paths.DefaultAixfyHomeDir — ~/.config/aixfy on Linux,
// %APPDATA%\aixfy on Windows, ~/Library/Application
// Support/aixfy on macOS), or under $AIXFY_HOME when that is
// set, so a portable/data-dir setup keeps its choice with
// its data. It is deliberately not in the project (the choice
// is about this machine's RAM, not the extension) and not in
// the install tree (which an upgrade replaces).
//
// A missing or corrupt config reads as "no choice made" and
// the default (on) applies: the config can never fail a
// build.

const daemonConfigVersion = 1

type daemonConfig struct {
	Version        int  `json:"version"`
	DaemonsEnabled bool `json:"daemonsEnabled"`
}

// daemonConfigPathOverride points the config at a test file.
// Empty means the real per-user location.
var daemonConfigPathOverride string

// daemonConfigPath resolves the config file location. Empty
// when no per-user dir can be determined (no persistent
// choice then exists; the default applies).
func daemonConfigPath() string {
	if daemonConfigPathOverride != "" {
		return daemonConfigPathOverride
	}
	if v := strings.TrimSpace(os.Getenv("AIXFY_HOME")); v != "" {
		if home := services.ExpandHome(v); filepath.IsAbs(home) {
			return filepath.Join(home, "daemons.json")
		}
	}
	if dir := paths.DefaultAixfyHomeDir(); dir != "" {
		return filepath.Join(dir, "daemons.json")
	}
	return ""
}

// loadDaemonConfig reads the config. The second result is
// false when the file is absent, unreadable or corrupt —
// all read as "no choice made" (the default applies).
func loadDaemonConfig() (daemonConfig, bool) {
	path := daemonConfigPath()
	if path == "" {
		return daemonConfig{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return daemonConfig{}, false
	}
	var cfg daemonConfig
	if json.Unmarshal(raw, &cfg) != nil || cfg.Version != daemonConfigVersion {
		return daemonConfig{}, false
	}
	return cfg, true
}

// saveDaemonConfig writes the choice atomically, creating
// the per-user dir on first use.
func saveDaemonConfig(enabled bool) (string, error) {
	path := daemonConfigPath()
	if path == "" {
		return "", fmt.Errorf("cannot determine the per-user Aixfy config directory on this machine")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(daemonConfig{Version: daemonConfigVersion, DaemonsEnabled: enabled}, "", "  ")
	if err != nil {
		return "", err
	}
	if err := writeFileAtomic(path, append(raw, '\n'), 0644); err != nil {
		return "", err
	}
	return path, nil
}

// The enablement check runs several times per build (once per
// tool per phase), so the parsed config is cached by path +
// mtime + size: a stat per check, a re-read only when the
// file actually changed (an `aixfy daemon enable` in another
// shell is picked up by the next build).
var daemonConfigCache struct {
	mu      sync.Mutex
	path    string
	mtime   int64
	size    int64
	enabled bool
	set     bool
	loaded  bool
}

// daemonConfigState reports the persistent choice: enabled
// is the stored value, set is false when no usable config
// exists (absent or corrupt — the default then applies).
func daemonConfigState() (enabled, set bool) {
	path := daemonConfigPath()
	if path == "" {
		return false, false
	}
	st, err := os.Stat(path)
	if err != nil {
		return false, false
	}
	daemonConfigCache.mu.Lock()
	defer daemonConfigCache.mu.Unlock()
	if daemonConfigCache.loaded && daemonConfigCache.path == path &&
		daemonConfigCache.mtime == st.ModTime().UnixNano() &&
		daemonConfigCache.size == st.Size() {
		return daemonConfigCache.enabled, daemonConfigCache.set
	}
	cfg, ok := loadDaemonConfig()
	daemonConfigCache.path = path
	daemonConfigCache.mtime = st.ModTime().UnixNano()
	daemonConfigCache.size = st.Size()
	daemonConfigCache.enabled = ok && cfg.DaemonsEnabled
	daemonConfigCache.set = ok
	daemonConfigCache.loaded = true
	return daemonConfigCache.enabled, daemonConfigCache.set
}

// daemonEnablementReason explains one tool's effective state
// for `aixfy daemon status`, following the same precedence
// compilerDaemonEnabled applies (minus the per-build
// --no-daemon flag, which status cannot see).
func daemonEnablementReason(tool compilerDaemonTool) (bool, string) {
	if v, ok := os.LookupEnv("AIXFY_NO_DAEMON"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return false, "off (AIXFY_NO_DAEMON is set)"
		}
	}
	if v, ok := os.LookupEnv(tool.EnvVar); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true, "on (" + tool.EnvVar + "=" + v + ")"
		case "0", "false", "no", "off", "":
			return false, "off (" + tool.EnvVar + "=" + v + ")"
		}
	}
	if enabled, set := daemonConfigState(); set {
		if enabled {
			return true, "on (enabled by `aixfy daemon enable`)"
		}
		return false, "off (disabled by `aixfy daemon disable` — `aixfy daemon enable` turns daemons back on)"
	}
	return true, "on (default — `aixfy daemon disable` turns daemons off for every build)"
}

// newDaemonConfigCmd builds `aixfy daemon enable|disable|status`.
func newDaemonConfigCmd() *cobra.Command {
	daemonCmd := &cobra.Command{
		Use:   "daemon",
		Short: "Turn the warm build daemons on or off for every build on this machine.",
		Long:  "The five warm daemons (Kotlin, Xtend, javac, R8, D8) keep one JVM per tool hot across builds, so repeat builds skip the compiler JVM startup — a Kotlin edit compiles in ~1s instead of ~17s cold, for example. They are on by default on desktop and Android alike. Together they hold about 1.09 GB of RAM while running; each one exits by itself after 1800s idle.\n\n`aixfy daemon disable` turns them off persistently for every later build on this machine (for a machine that cannot spare the RAM), and `aixfy daemon enable` turns them back on — no per-shell environment variables either way. A per-tool environment variable (AIXFY_KOTLIN_DAEMON=1 and friends) still overrides the config in both directions, and --no-daemon / AIXFY_NO_DAEMON=1 on a build always wins. The individual *-daemon commands (kotlin-daemon, xtend-daemon, javac-daemon, r8-daemon, d8-daemon) start, stop and inspect each daemon by hand.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q — run `aixfy daemon --help` for the command list", args[0], cmd.CommandPath())
			}
			return cmd.Help()
		},
	}
	enableCmd := &cobra.Command{
		Use:   "enable",
		Short: "Enable warm daemons for every build on this machine (the default).",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			path, err := saveDaemonConfig(true)
			if err != nil {
				lgr.Err(fmt.Sprintf("Could not save the daemon choice: %v", err))
				os.Exit(1)
			}
			lgr.Info("Warm daemons enabled for every build on this machine.")
			lgr.Info("Saved to " + path + " — builds read it automatically, no environment variables needed.")
			lgr.Info("Cost: the five daemons (Kotlin, Xtend, javac, R8, D8) together hold about 1.09 GB of RAM while running, and each exits by itself after 1800s idle. They spawn overlapped with the first build that needs them and serve that build's phases as their first runs, so later builds reuse them warm.")
			lgr.Info("Overrides still win: AIXFY_<TOOL>_DAEMON=0 turns one tool off, and --no-daemon (or AIXFY_NO_DAEMON=1) turns them all off for one build. Run `aixfy daemon disable` to turn them off persistently.")
		},
	}
	disableCmd := &cobra.Command{
		Use:   "disable",
		Short: "Disable warm daemons for every build on this machine (builds go back to cold JVMs).",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			path, err := saveDaemonConfig(false)
			if err != nil {
				lgr.Err(fmt.Sprintf("Could not save the daemon choice: %v", err))
				os.Exit(1)
			}
			lgr.Info("Warm daemons disabled for every build on this machine (" + path + ").")
			lgr.Info("Builds compile in fresh JVMs again — slower, but no daemon RAM — unless a per-tool environment variable (AIXFY_KOTLIN_DAEMON=1 and friends) turns one back on for a shell. Daemons already running are no longer used by builds and exit by themselves after 1800s idle; the *-daemon stop commands stop them now. Run `aixfy daemon enable` to turn them back on.")
		},
	}
	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show whether warm daemons are enabled, and why, per tool.",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			path := daemonConfigPath()
			if cfg, ok := loadDaemonConfig(); ok {
				state := "disabled"
				if cfg.DaemonsEnabled {
					state = "enabled"
				}
				lgr.Info(fmt.Sprintf("Persistent choice: %s (%s)", state, path))
			} else if path != "" {
				if _, err := os.Stat(path); err == nil {
					lgr.Warn(fmt.Sprintf("Persistent choice: %s exists but could not be read as a daemon config — ignoring it, so the default (on) applies. Run `aixfy daemon enable` or `aixfy daemon disable` to rewrite it.", path))
				} else {
					lgr.Info(fmt.Sprintf("Persistent choice: not set (%s does not exist — the default applies; `aixfy daemon disable` creates it)", path))
				}
			} else {
				lgr.Info("Persistent choice: no per-user config directory could be determined on this machine (the default applies)")
			}
			for _, tool := range []compilerDaemonTool{kotlinDaemonTool, xtendDaemonTool, javacDaemonTool, r8DaemonTool, d8DaemonTool} {
				_, reason := daemonEnablementReason(tool)
				lgr.Info(fmt.Sprintf("%s daemon: %s", tool.Name, reason))
			}
			lgr.Info("Per-build override: --no-daemon (or AIXFY_NO_DAEMON=1) always wins. Running daemons exit after 1800s idle; together they hold about 1.09 GB of RAM.")
		},
	}
	daemonCmd.AddCommand(enableCmd, disableCmd, statusCmd)
	return daemonCmd
}
