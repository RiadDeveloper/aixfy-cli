package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitHubAPI stands in for api.github.com: the old token is
// rejected with 401, the refreshed one creates the repo.
func fakeGitHubAPI(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer newtoken" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"message":"Bad credentials"}`)
			return
		}
		w.WriteHeader(201)
		fmt.Fprint(w, `{"clone_url":"https://github.com/test/newrepo.git"}`)
	}))
	t.Cleanup(srv.Close)
	old := githubAPIBaseURL
	githubAPIBaseURL = srv.URL
	t.Cleanup(func() { githubAPIBaseURL = old })
	return srv
}

func fakeRefreshEndpoint(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if r.Form.Get("grant_type") != "refresh_token" ||
			r.Form.Get("refresh_token") != "oldrefresh" {
			fmt.Fprint(w, `{"error":"bad_refresh_token"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"newtoken","refresh_token":"newrefresh","expires_in":28800}`)
	}))
	t.Cleanup(srv.Close)
	old := githubOAuthBaseURL
	githubOAuthBaseURL = srv.URL
	t.Cleanup(func() { githubOAuthBaseURL = old })
}

func resetRefreshState(t *testing.T) {
	t.Helper()
	refreshOnce = sync.Once{}
	refreshResult = false
	t.Cleanup(func() {
		refreshOnce = sync.Once{}
		refreshResult = false
	})
}

// The phone bug: sign in one day, create a repository the next,
// GitHub answers 401 because the access token expired after
// eight hours. With the refresh token saved, the create must
// refresh and succeed without the user signing in again.
func TestCreateRepoRefreshesExpiredToken(t *testing.T) {
	fakeGitHubAPI(t)
	fakeRefreshEndpoint(t)
	resetRefreshState(t)
	t.Setenv("AIXFY_GIT_TOKEN", "oldtoken")
	t.Setenv("AIXFY_GIT_REFRESH_TOKEN", "oldrefresh")
	t.Setenv("AIXFY_GIT_TOKEN_EXPIRES", "1") // long expired
	t.Setenv("AIXFY_GIT_TOKEN_CAPTURE", "")

	url, err := githubCreateRepo("newrepo", true)
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://github.com/test/newrepo.git" {
		t.Fatalf("url = %q", url)
	}
	if os.Getenv("AIXFY_GIT_TOKEN") != "newtoken" ||
		os.Getenv("AIXFY_GIT_REFRESH_TOKEN") != "newrefresh" {
		t.Fatal("rotated tokens must replace the old pair")
	}
}

// A token saved before refresh support existed has no refresh
// token: the 401 must surface so the app can ask for a fresh
// sign-in instead of failing silently.
func TestCreateRepoExpiredWithoutRefresh(t *testing.T) {
	fakeGitHubAPI(t)
	resetRefreshState(t)
	t.Setenv("AIXFY_GIT_TOKEN", "oldtoken")
	t.Setenv("AIXFY_GIT_REFRESH_TOKEN", "")
	t.Setenv("AIXFY_GIT_TOKEN_EXPIRES", "")

	_, err := githubCreateRepo("newrepo", true)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("want 401 error, got %v", err)
	}
}

// A still-valid token must not be refreshed early.
func TestCurrentTokenSkipsFreshToken(t *testing.T) {
	resetRefreshState(t)
	t.Setenv("AIXFY_GIT_TOKEN", "goodtoken")
	t.Setenv("AIXFY_GIT_REFRESH_TOKEN", "oldrefresh")
	t.Setenv("AIXFY_GIT_TOKEN_EXPIRES",
		fmt.Sprint(time.Now().Unix()+3600))
	if got := currentGitToken(); got != "goodtoken" {
		t.Fatalf("token = %q", got)
	}
}
