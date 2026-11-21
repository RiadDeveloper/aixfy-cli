package commands

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/utils"

	"github.com/spf13/cobra"
)

// The sync-time upgrade check reuses the upgrade path's fake
// release API server (upgrade_to_test.go): it answers
// /releases/latest from its "latest" entry. No test here touches
// the real GitHub API.

func TestSyncUpgradeCheckNotifiesWhenNewer(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)

	var out bytes.Buffer
	notifyNewerVersionAvailable(&out)
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Errorf("newer release: want upgrade notice, got %q", out.String())
	}
	if !strings.Contains(out.String(), "aixfy upgrade") {
		t.Errorf("notice did not say how to update: %q", out.String())
	}
	if got := strings.Count(out.String(), "\n"); got != 1 {
		t.Errorf("notice must be exactly one line, got %d lines: %q", got, out.String())
	}
}

func TestSyncUpgradeCheckSilentWhenCurrentOrOlder(t *testing.T) {
	for _, tag := range []string{"v" + utils.PackageVersion, utils.PackageVersion, "v0.9.9"} {
		api := newFakeReleaseAPIServer(t)
		api.releases["latest"] = api.release(tag, api.server.URL+"/"+tag)
		t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)

		var out bytes.Buffer
		notifyNewerVersionAvailable(&out)
		if out.Len() != 0 {
			t.Errorf("latest %s: want silence, got %q", tag, out.String())
		}
	}
}

func TestSyncUpgradeCheckSilentOnAPIFailure(t *testing.T) {
	// No "latest" release registered: the fake API answers 404
	// (the same status a private repo gives without a token).
	api := newFakeReleaseAPIServer(t)
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)

	var out bytes.Buffer
	notifyNewerVersionAvailable(&out)
	if out.Len() != 0 {
		t.Errorf("404 from API: want silence, got %q", out.String())
	}

	// A 500 is silent too.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("AIXFY_UPGRADE_API_BASE", srv.URL)
	out.Reset()
	notifyNewerVersionAvailable(&out)
	if out.Len() != 0 {
		t.Errorf("500 from API: want silence, got %q", out.String())
	}

	// And so is an unreachable API base.
	t.Setenv("AIXFY_UPGRADE_API_BASE", "http://127.0.0.1:1")
	out.Reset()
	notifyNewerVersionAvailable(&out)
	if out.Len() != 0 {
		t.Errorf("unreachable API: want silence, got %q", out.String())
	}
}

func TestSyncUpgradeCheckSilentOnTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer slow.Close()
	t.Setenv("AIXFY_UPGRADE_API_BASE", slow.URL)

	old := upgradeCheckTimeout
	upgradeCheckTimeout = 50 * time.Millisecond
	defer func() { upgradeCheckTimeout = old }()

	start := time.Now()
	var out bytes.Buffer
	notifyNewerVersionAvailable(&out)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("timed-out check took %v, want well under a second", elapsed)
	}
	if out.Len() != 0 {
		t.Errorf("timed-out API: want silence, got %q", out.String())
	}
}

func TestSyncUpgradeCheckRespectsEnvOptOut(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_NO_UPGRADE_CHECK", "1")

	var out bytes.Buffer
	notifyNewerVersionAvailable(&out)
	if out.Len() != 0 {
		t.Errorf("opted out: want silence, got %q", out.String())
	}
	if api.pathCount() != 0 {
		t.Errorf("opted out: check still hit the API; paths seen: %v", api.pathsSnapshot())
	}
}

// Both `aixfy sync` and `aixfy sync build` must carry the
// --no-upgrade-check flag. --help never runs a command's Run, so
// this needs no project, no Java and no network.
func TestSyncCommandsHaveNoUpgradeCheckFlag(t *testing.T) {
	root := &cobra.Command{Use: "aixfy"}
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "")
	root.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "")

	registerSubcommands(root)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true

	for _, path := range [][]string{{"sync"}, {"sync", "build"}} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("Find(%v): %v", path, err)
		}
		if f := cmd.Flags().Lookup("no-upgrade-check"); f == nil {
			t.Errorf("aixfy %v has no --no-upgrade-check flag", path)
		}
	}
}
