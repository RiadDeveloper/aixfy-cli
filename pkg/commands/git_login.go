package commands

// GitHub sign-in with the OAuth device flow — no token to copy
// and paste. `aixfy git login` asks GitHub for a short user code,
// prints it for the app to show big on screen, then polls until
// the user approves in the browser. The access token is printed
// exactly once, on its own TOKEN line, so the app can capture it
// from the process output and store it Keystore-encrypted. The
// token is never written to a file or a log by this command.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// GitHubOAuthClientID is the client ID of the Aixfy OAuth App
// (github.com/settings/developers → OAuth Apps, with "Enable
// Device Flow" checked). It is empty until the app is registered;
// while empty, `aixfy git login` fails with a clear message
// instead of starting a flow that cannot finish. Paste the
// registered client ID here — it is a public identifier, not a
// secret, and the device flow needs no client secret.
const GitHubOAuthClientID = "Ov23liYWfn3yB5jXWU1m"

// Test seams: the OAuth endpoints and the poll sleep.
var (
	githubOAuthBaseURL = "https://github.com"
	githubOAuthSleep   = time.Sleep
)

func newGitLoginCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "login",
		Short: "Sign in to GitHub with a device code (no token to paste)",
		Long: "Sign in to GitHub with the OAuth device flow. A short code is " +
			"printed (DEVICE line); enter it at the verification URL in a " +
			"browser and approve. The access token is then printed once " +
			"on a TOKEN line for the app to capture — treat that line as " +
			"a password and never share it.",
		Run: func(cmd *cobra.Command, args []string) {
			if err := runDeviceLogin(os.Stdout, GitHubOAuthClientID); err != nil {
				fmt.Fprintln(os.Stderr, "Error:", err)
				os.Exit(1)
			}
		},
	}
}

type deviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
	Error           string `json:"error"`
	ErrorDesc       string `json:"error_description"`
}

type deviceTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

// runDeviceLogin runs the whole flow, writing the DEVICE and
// TOKEN protocol lines to w.
func runDeviceLogin(w io.Writer, clientID string) error {
	if strings.TrimSpace(clientID) == "" {
		return fmt.Errorf("GitHub sign-in is not set up in this build yet " +
			"(no OAuth client ID). You can still connect with a personal " +
			"access token from the app")
	}
	client := &http.Client{Timeout: 30 * time.Second}

	// GitHub sometimes answers a good request with a transient
	// failure ("The request failed to be processed"), and a phone
	// network drops requests too. Neither means sign-in is broken,
	// so ask a few times before giving up.
	var code deviceCodeResponse
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			githubOAuthSleep(time.Duration(attempt*2) * time.Second)
		}
		code = deviceCodeResponse{}
		err = oauthPost(client, "/login/device/code", url.Values{
			"client_id": {clientID},
			// offline_access makes GitHub return a refresh
			// token: new OAuth apps issue access tokens that
			// expire after eight hours, and without the
			// refresh token the saved sign-in dies with a
			// 401 the next day.
			"scope": {"repo offline_access"},
		}, &code)
		if err == nil && code.DeviceCode != "" && code.UserCode != "" {
			break
		}
		if err != nil {
			// oauthPost already retried the dropped
			// requests; only GitHub's own transient
			// answers are worth asking again here.
			break
		}
		if !oauthTransient(code.Error, code.ErrorDesc) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("could not reach GitHub to start sign-in. " +
			"Check the internet connection, then try again")
	}
	if code.Error != "" || code.DeviceCode == "" || code.UserCode == "" {
		return fmt.Errorf("GitHub could not start sign-in right now. "+
			"Wait a moment, then try again%s", oauthErrSuffix(code.Error, code.ErrorDesc))
	}
	verifyURL := code.VerificationURI
	if verifyURL == "" {
		verifyURL = githubOAuthBaseURL + "/login/device"
	}
	interval := code.Interval
	if interval <= 0 {
		interval = 5
	}
	expiresIn := code.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 900
	}
	// The app shows this code big and opens the URL in a browser.
	fmt.Fprintf(w, "DEVICE %s %s %d %d\n", code.UserCode, verifyURL, expiresIn, interval)

	deadline := time.Now().Add(time.Duration(expiresIn) * time.Second)
	unknownPolls := 0
	for {
		githubOAuthSleep(time.Duration(interval) * time.Second)
		if time.Now().After(deadline) {
			return fmt.Errorf("the sign-in code expired before it was approved — try again")
		}
		var tok deviceTokenResponse
		err := oauthPost(client, "/login/oauth/access_token", url.Values{
			"client_id":   {clientID},
			"device_code": {code.DeviceCode},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		}, &tok)
		if err != nil {
			// A dropped poll is not fatal: the code is still
			// valid until it expires, so keep polling.
			continue
		}
		if tok.AccessToken != "" {
			// Once, for the app to capture. Never logged here.
			fmt.Fprintf(w, "TOKEN %s\n", tok.AccessToken)
			if tok.RefreshToken != "" {
				expires := int64(0)
				if tok.ExpiresIn > 0 {
					expires = time.Now().Unix() + int64(tok.ExpiresIn)
				}
				fmt.Fprintf(w, "REFRESH %s %d\n", tok.RefreshToken, expires)
			}
			return nil
		}
		switch tok.Error {
		case "authorization_pending":
			// Not approved yet — keep polling at the interval.
			unknownPolls = 0
		case "slow_down":
			unknownPolls = 0
			interval += 5
		case "expired_token":
			return fmt.Errorf("the sign-in code expired before it was approved — try again")
		case "access_denied":
			return fmt.Errorf("sign-in was declined on GitHub")
		default:
			// A transient GitHub failure while polling must
			// not kill a sign-in the user may already have
			// approved. Keep polling; only a long run of
			// unknown answers is a real failure.
			if oauthTransient(tok.Error, tok.ErrorDesc) {
				unknownPolls++
				if unknownPolls <= 12 {
					continue
				}
			}
			return fmt.Errorf("GitHub sign-in did not finish. "+
				"Try signing in again%s", oauthErrSuffix(tok.Error, tok.ErrorDesc))
		}
	}
}

// oauthTransient reports whether a GitHub error answer is the
// kind that goes away on its own: no error code at all, or the
// generic processing failure GitHub returns under load.
func oauthTransient(code, desc string) bool {
	if code == "" {
		return true
	}
	return strings.Contains(strings.ToLower(desc), "failed to be processed")
}

func oauthErrSuffix(code, desc string) string {
	if desc != "" {
		return ": " + desc
	}
	if code != "" {
		return " (" + code + ")"
	}
	return ""
}

// oauthPost sends one OAuth form post (device code, poll, or
// token refresh) with the shared GitHub retry policy. The form
// is encoded fresh for every try, so the body is never sent
// half-consumed. A temporary GitHub 5xx is retried inside
// githubRequest; one that stays comes back as the busy
// message, and a dropped connection as the unreachable one —
// never the raw transport error.
func oauthPost(client *http.Client, path string, form url.Values, out any) error {
	status, _, body, err := githubRequest(client, 1<<20, githubAttempts,
		func() (*http.Request, error) {
			req, err := http.NewRequest("POST", githubOAuthBaseURL+path,
				strings.NewReader(form.Encode()))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("User-Agent", "Aixfy")
			return req, nil
		})
	if err != nil {
		return err
	}
	if retryableGitHubStatus(status) &&
		json.Unmarshal(body, out) != nil {
		// A 5xx with no JSON answer at all. One that carries
		// GitHub's own error object falls through, so the
		// callers' transient-answer handling still sees it.
		return githubBusyError(status)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("unexpected reply from GitHub (HTTP %d)", status)
	}
	return nil
}
