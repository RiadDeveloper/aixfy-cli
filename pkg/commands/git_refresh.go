package commands

// GitHub access tokens from new OAuth apps expire after eight
// hours. The sign-in also returns a refresh token (six months);
// the app stores both Keystore-encrypted and passes them in the
// environment of each git run. When the access token is expired
// or GitHub rejects it, this file trades the refresh token for a
// fresh pair so the connection survives without the user signing
// in again. Rotated tokens are printed on TOKEN/REFRESH lines
// only when the app asked to capture them
// (AIXFY_GIT_TOKEN_CAPTURE=1) — in a terminal they must never
// reach the screen.

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	refreshOnce   sync.Once
	refreshResult bool
)

// currentGitToken returns the saved access token, refreshing it
// first when its known expiry has passed (or is about to).
func currentGitToken() string {
	token := strings.TrimSpace(os.Getenv("AIXFY_GIT_TOKEN"))
	if token == "" {
		return ""
	}
	if expiry, err := strconv.ParseInt(
		strings.TrimSpace(os.Getenv("AIXFY_GIT_TOKEN_EXPIRES")), 10, 64,
	); err == nil && expiry > 0 && expiry <= time.Now().Unix()+300 {
		refreshGitToken()
		token = strings.TrimSpace(os.Getenv("AIXFY_GIT_TOKEN"))
	}
	return token
}

// refreshGitToken trades the saved refresh token for a fresh
// access token, once per process. It reports whether a new
// token is now in the environment.
func refreshGitToken() bool {
	refreshOnce.Do(func() {
		refreshResult = doRefreshGitToken()
	})
	return refreshResult
}

// forceRefreshGitToken is the reactive path: GitHub just
// rejected the access token, so refresh even if the saved
// expiry still looked fine (clock skew, early revocation).
func forceRefreshGitToken() bool {
	if refreshResult {
		return true
	}
	refreshOnce = sync.Once{}
	return refreshGitToken()
}

func doRefreshGitToken() bool {
	refresh := strings.TrimSpace(os.Getenv("AIXFY_GIT_REFRESH_TOKEN"))
	if refresh == "" {
		return false
	}
	client := &http.Client{Timeout: 30 * time.Second}
	var tok deviceTokenResponse
	// Device-flow tokens refresh with the client ID alone;
	// no client secret exists to ship.
	err := oauthPost(client, "/login/oauth/access_token", url.Values{
		"client_id":     {GitHubOAuthClientID},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
	}, &tok)
	if err != nil || tok.AccessToken == "" {
		return false
	}
	os.Setenv("AIXFY_GIT_TOKEN", tok.AccessToken)
	expires := int64(0)
	if tok.ExpiresIn > 0 {
		expires = time.Now().Unix() + int64(tok.ExpiresIn)
		os.Setenv("AIXFY_GIT_TOKEN_EXPIRES", strconv.FormatInt(expires, 10))
	}
	if tok.RefreshToken != "" {
		os.Setenv("AIXFY_GIT_REFRESH_TOKEN", tok.RefreshToken)
	}
	if os.Getenv("AIXFY_GIT_TOKEN_CAPTURE") == "1" {
		// The app captures these lines, stores the pair
		// encrypted, and never shows them.
		fmt.Printf("TOKEN %s\n", tok.AccessToken)
		if tok.RefreshToken != "" {
			fmt.Printf("REFRESH %s %d\n", tok.RefreshToken, expires)
		}
	}
	return true
}
