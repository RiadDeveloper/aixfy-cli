package commands

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeGitHubOAuth stands in for github.com's device endpoints.
// tokenReplies are served in order for the poll requests.
func fakeGitHubOAuth(t *testing.T, tokenReplies []string) *httptest.Server {
	t.Helper()
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if r.Form.Get("client_id") != "test-client" {
			t.Errorf("client_id = %q", r.Form.Get("client_id"))
		}
		switch r.URL.Path {
		case "/login/device/code":
			if r.Form.Get("scope") != "repo offline_access" {
				t.Errorf("scope = %q, want repo offline_access", r.Form.Get("scope"))
			}
			fmt.Fprint(w, `{"device_code":"dev123","user_code":"ABCD-1234",`+
				`"verification_uri":"https://github.com/login/device",`+
				`"expires_in":900,"interval":5}`)
		case "/login/oauth/access_token":
			if r.Form.Get("device_code") != "dev123" ||
				r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" {
				t.Errorf("bad poll form: %v", r.Form)
			}
			reply := tokenReplies[min(polls, len(tokenReplies)-1)]
			polls++
			fmt.Fprint(w, reply)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	oldBase, oldSleep := githubOAuthBaseURL, githubOAuthSleep
	githubOAuthBaseURL = srv.URL
	githubOAuthSleep = func(time.Duration) {}
	t.Cleanup(func() { githubOAuthBaseURL, githubOAuthSleep = oldBase, oldSleep })
	return srv
}

func TestDeviceLoginPendingThenToken(t *testing.T) {
	fakeGitHubOAuth(t, []string{
		`{"error":"authorization_pending"}`,
		`{"error":"slow_down"}`,
		`{"access_token":"gho_testtoken","refresh_token":"ghr_testrefresh","expires_in":28800,"token_type":"bearer","scope":"repo"}`,
	})
	var out bytes.Buffer
	if err := runDeviceLogin(&out, "test-client"); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "DEVICE ABCD-1234 https://github.com/login/device 900 5\n") {
		t.Fatalf("missing DEVICE line in %q", got)
	}
	if !strings.Contains(got, "TOKEN gho_testtoken\nREFRESH ghr_testrefresh ") {
		t.Fatalf("missing TOKEN/REFRESH lines in %q", got)
	}
	if strings.Count(got, "gho_testtoken") != 1 {
		t.Fatalf("token must be printed exactly once: %q", got)
	}
}

func TestDeviceLoginNoClientID(t *testing.T) {
	var out bytes.Buffer
	err := runDeviceLogin(&out, "")
	if err == nil || !strings.Contains(err.Error(), "not set up") {
		t.Fatalf("empty client ID must fail clearly, got %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("nothing may be printed without a client ID: %q", out.String())
	}
}

func TestDeviceLoginDeniedAndExpired(t *testing.T) {
	fakeGitHubOAuth(t, []string{`{"error":"access_denied"}`})
	var out bytes.Buffer
	if err := runDeviceLogin(&out, "test-client"); err == nil ||
		!strings.Contains(err.Error(), "declined") {
		t.Fatalf("denied: got %v", err)
	}

	fakeGitHubOAuth(t, []string{`{"error":"expired_token"}`})
	out.Reset()
	if err := runDeviceLogin(&out, "test-client"); err == nil ||
		!strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired: got %v", err)
	}
}

// GitHub sometimes answers a poll with a transient failure even
// after the user approved. That must not kill the sign-in.
func TestDeviceLoginTransientPollThenToken(t *testing.T) {
	fakeGitHubOAuth(t, []string{
		`{"error":"server_error","error_description":"The request failed to be processed."}`,
		`{"error":"authorization_pending"}`,
		`{"access_token":"gho_testtoken","token_type":"bearer","scope":"repo"}`,
	})
	var out bytes.Buffer
	if err := runDeviceLogin(&out, "test-client"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.String(), "TOKEN gho_testtoken\n") {
		t.Fatalf("missing TOKEN line in %q", out.String())
	}
}
