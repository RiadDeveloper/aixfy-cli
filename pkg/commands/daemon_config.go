package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"aixfy/pkg/paths"
	"aixfy/pkg/services"

	"github.com/spf13/cobra"
)

// daemon_config.go — the persistent desktop daemon opt-in
// (M3-config, speed-mechanism round 2026-12-14).
//
// Warm daemons are default-on on Android and opt-in on
// desktop (the user declined desktop default-on 2026-12-08:
// the five JVMs together hold ~1.09 GB resident). Until now
// the desktop opt-in was five per-shell env vars
// (AIXFY_KOTLIN_DAEMON=1 and friends), so enabling daemons
// meant re-setting them in every shell. `aixfy daemon enable`
// writes a one-time per-user config that every later build
// reads; `aixfy daemon disable` removes the opt-in;
// `aixfy daemon status` shows the effective state per tool.
//
// This is NOT a desktop default flip: a fresh install has no
// config and stays opt-in until the user enables it once.
//
// Precedence (compilerDaemonEnabled, highest first):
//  1. --no-daemon on the build: off, always.
//  2. AIXFY_NO_DAEMON=1 (truthy): off, always.
//  3. The per-tool env var when set: truthy on, falsy/empty
//     off — an explicit per-shell choice beats the config in
//     both directions.
//  4. This config: daemonsEnabled=true turns every tool on.
//     Absent/false is "no opt-in", never a force-off, so
//     Android's default-on is untouched by a disable.
//  5. Platform default: on for Android, off for desktop.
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
// A missing or corrupt config reads as "not enabled": the
// config can never fail a build.

const daemonConfigVersion = 1

type daemonConfig struct {
	Version        int  `json:"version"`
	DaemonsEnabled bool `json:"daemonsEnabled"`
}

// daemonConfigPathOverride points the config at a test file.
// Empty means the real per-user location.
var daemonConfigPathOverride string

// daemonConfigPath resolves the config file location. Empty
// when no per-user dir can be determined (the opt-in then
// simply does not exist).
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
// all read as "no opt-in".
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

// saveDaemonConfig writes the opt-in atomically, creating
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
// shell, or a watch-mode rebuild after one, is picked up).
var daemonConfigCache struct {
	mu      sync.Mutex
	path    string
	mtime   int64
	size    int64
	enabled bool
	loaded  bool
}

// daemonConfigEnabled reports the persistent opt-in.
func daemonConfigEnabled() bool {
	path := daemonConfigPath()
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	daemonConfigCache.mu.Lock()
	defer daemonConfigCache.mu.Unlock()
	if daemonConfigCache.loaded && daemonConfigCache.path == path &&
		daemonConfigCache.mtime == st.ModTime().UnixNano() &&
		daemonConfigCache.size == st.Size() {
		return daemonConfigCache.enabled
	}
	cfg, ok := loadDaemonConfig()
	enabled := ok && cfg.DaemonsEnabled
	daemonConfigCache.path = path
	daemonConfigCache.mtime = st.ModTime().UnixNano()
	daemonConfigCache.size = st.Size()
	daemonConfigCache.enabled = enabled
	daemonConfigCache.loaded = true
	return enabled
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
	if daemonConfigEnabled() {
		return true, "on (enabled by `aixfy daemon enable`)"
	}
	if runtime.GOOS == "android" {
		return true, "on (Android default)"
	}
	return false, "off (desktop default — `aixfy daemon enable` turns daemons on for every build)"
}

// newDaemonConfigCmd builds `aixfy daemon enable|disable|status`.
func newDaemonConfigCmd() *cobra.Command {
	daemonCmd := &cobra.Command{
		Use:   "daemon",
		Short: "Turn the warm build daemons on or off for every build on this machine.",
		Long:  "The five warm daemons (Kotlin, Xtend, javac, R8, D8) keep one JVM per tool hot across builds, so repeat builds skip the compiler JVM startup — a Kotlin edit compiles in ~1s instead of ~17s cold, for example. On Android they are on by default. On desktop they are opt-in, because together they hold about 1.09 GB of RAM while running; each one exits by itself after 600s idle.\n\n`aixfy daemon enable` opts in once, persistently, for every later build on this machine — no per-shell environment variables. `aixfy daemon disable` removes the opt-in. A per-tool environment variable (AIXFY_KOTLIN_DAEMON=1 and friends) still overrides the config in both directions, and --no-daemon / AIXFY_NO_DAEMON=1 on a build always wins. The individual *-daemon commands (kotlin-daemon, xtend-daemon, javac-daemon, r8-daemon, d8-daemon) start, stop and inspect each daemon by hand.",
		Args:  noPositionalArgs,
	}
	enableCmd := &cobra.Command{
		Use:   "enable",
		Short: "Enable warm daemons for every build on this machine (one-time opt-in).",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			path, err := saveDaemonConfig(true)
			if err != nil {
				lgr.Err(fmt.Sprintf("Could not save the daemon opt-in: %v", err))
				os.Exit(1)
			}
			lgr.Info("Warm daemons enabled for every build on this machine.")
			lgr.Info("Saved to " + path + " — builds read it automatically, no environment variables needed.")
			lgr.Info("Cost: the five daemons (Kotlin, Xtend, javac, R8, D8) together hold about 1.09 GB of RAM while running, and each exits by itself after 600s idle. They start in the background when a build first needs them, so the first build after enabling may still compile cold while they warm up.")
			lgr.Info("Overrides still win: AIXFY_<TOOL>_DAEMON=0 turns one tool off, and --no-daemon (or AIXFY_NO_DAEMON=1) turns them all off for one build. Run `aixfy daemon disable` to remove this opt-in.")
			if runtime.GOOS == "android" {
				lgr.Info("Note: on Android daemons are already on by default; this opt-in changes nothing here.")
			}
		},
	}
	disableCmd := &cobra.Command{
		Use:   "disable",
		Short: "Remove the persistent daemon opt-in (desktop builds go back to cold JVMs).",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			path, err := saveDaemonConfig(false)
			if err != nil {
				lgr.Err(fmt.Sprintf("Could not save the daemon opt-in: %v", err))
				os.Exit(1)
			}
			lgr.Info("Warm daemon opt-in removed (" + path + ").")
			lgr.Info("Desktop builds compile in fresh JVMs again unless a per-tool environment variable (AIXFY_KOTLIN_DAEMON=1 and friends) opts in. Daemons already running are no longer used by builds and exit by themselves after 600s idle; the *-daemon stop commands stop them now.")
			if runtime.GOOS == "android" {
				lgr.Info("Note: on Android daemons stay on by default — this only removes the desktop opt-in.")
			}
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
				lgr.Info(fmt.Sprintf("Persistent opt-in: %s (%s)", state, path))
			} else if path != "" {
				if _, err := os.Stat(path); err == nil {
					lgr.Warn(fmt.Sprintf("Persistent opt-in: %s exists but could not be read as a daemon config — treating it as not enabled. Run `aixfy daemon enable` to rewrite it.", path))
				} else {
					lgr.Info(fmt.Sprintf("Persistent opt-in: not set (%s does not exist — `aixfy daemon enable` creates it)", path))
				}
			} else {
				lgr.Info("Persistent opt-in: no per-user config directory could be determined on this machine")
			}
			for _, tool := range []compilerDaemonTool{kotlinDaemonTool, xtendDaemonTool, javacDaemonTool, r8DaemonTool, d8DaemonTool} {
				_, reason := daemonEnablementReason(tool)
				lgr.Info(fmt.Sprintf("%s daemon: %s", tool.Name, reason))
			}
			lgr.Info("Per-build override: --no-daemon (or AIXFY_NO_DAEMON=1) always wins. Running daemons exit after 600s idle; together they hold about 1.09 GB of RAM.")
		},
	}
	daemonCmd.AddCommand(enableCmd, disableCmd, statusCmd)
	return daemonCmd
}
