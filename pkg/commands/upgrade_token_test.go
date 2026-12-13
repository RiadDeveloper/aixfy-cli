package commands

import (
	"strings"
	"testing"
)

// Fix 2026-12-01: `aixfy upgrade` ran the release lookup
// unauthenticated unless --access-token was given, so on a shared
// public IP GitHub's 60-requests-per-hour unauthenticated limit was
// already gone and the upgrade failed with a 403 even though the
// user had a token in their environment. The token now resolves as
// --access-token, then GH_TOKEN, then GITHUB_TOKEN (the gh CLI
// convention). Both vars are set explicitly in every case below so
// the test is hermetic whatever the ambient environment carries.
func TestResolveGitHubToken(t *testing.T) {
	cases := []struct {
		name      string
		flag      string
		ghToken   string
		githubTok string
		want      string
	}{
		{"flag wins over both env vars", "flag-token", "gh-token", "github-token", "flag-token"},
		{"flag is trimmed", "  flag-token  ", "", "", "flag-token"},
		{"whitespace-only flag counts as unset", "   ", "gh-token", "github-token", "gh-token"},
		{"GH_TOKEN wins over GITHUB_TOKEN", "", "gh-token", "github-token", "gh-token"},
		{"GITHUB_TOKEN is the fallback", "", "", "github-token", "github-token"},
		{"whitespace-only env counts as unset", "", "   ", "github-token", "github-token"},
		{"nothing set", "", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GH_TOKEN", tc.ghToken)
			t.Setenv("GITHUB_TOKEN", tc.githubTok)
			if got := resolveGitHubToken(tc.flag); got != tc.want {
				t.Errorf("resolveGitHubToken(%q) = %q, want %q", tc.flag, got, tc.want)
			}
		})
	}
}

func TestUpgradeUsesEnvToken(t *testing.T) {
	cases := []struct {
		name      string
		flagToken string
		ghToken   string
		githubTok string
		wantAuth  string
	}{
		{"GH_TOKEN is sent when no flag is given", "", "env-token-123", "", "token env-token-123"},
		{"GITHUB_TOKEN is the fallback", "", "", "github-token-456", "token github-token-456"},
		{"--access-token wins over both env vars", "flag-token-789", "env-token-123", "github-token-456", "token flag-token-789"},
		{"GH_TOKEN wins over GITHUB_TOKEN", "", "env-token-123", "github-token-456", "token env-token-123"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeReleaseAPIServer(t)
			api.releases["v1.0.1"] = api.release("v1.0.1", api.server.URL+"/v1.0.1")
			t.Setenv("GH_TOKEN", tc.ghToken)
			t.Setenv("GITHUB_TOKEN", tc.githubTok)
			u := newUpgradeTestCommand(t, api)
			// The fake release has no binary asset, so the upgrade
			// must stop at "Could not find release asset" — after
			// fetching the release. The fetch must have carried
			// the resolved token.
			var code int
			_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, tc.flagToken, "1.0.1") })
			if code == 0 {
				t.Fatalf("upgrade succeeded, want failure (fake release has no binary asset); stderr %q", errOut)
			}
			if !strings.Contains(errOut, "Could not find release asset") {
				t.Fatalf("unexpected stderr %q", errOut)
			}
			if !api.sawAuth(tc.wantAuth) {
				t.Errorf("release lookup did not send Authorization %q; headers seen: %v", tc.wantAuth, api.authsSnapshot())
			}
		})
	}
}
