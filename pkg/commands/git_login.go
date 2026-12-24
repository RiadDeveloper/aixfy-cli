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
	AccessToken string `json:"access_token"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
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

	var code deviceCodeResponse
	err := oauthPost(client, "/login/device/code", url.Values{
		"client_id": {clientID},
		"scope":     {"repo"},
	}, &code)
	if err != nil {
		return fmt.Errorf("could not reach GitHub to start sign-in: %v", err)
	}
	if code.Error != "" || code.DeviceCode == "" || code.UserCode == "" {
		return fmt.Errorf("GitHub could not start sign-in%s", oauthErrSuffix(code.Error, code.ErrorDesc))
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
			return nil
		}
		switch tok.Error {
		case "authorization_pending":
			// Not approved yet — keep polling at the interval.
		case "slow_down":
			interval += 5
		case "expired_token":
			return fmt.Errorf("the sign-in code expired before it was approved — try again")
		case "access_denied":
			return fmt.Errorf("sign-in was declined on GitHub")
		default:
			return fmt.Errorf("GitHub sign-in failed%s", oauthErrSuffix(tok.Error, tok.ErrorDesc))
		}
	}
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

func oauthPost(client *http.Client, path string, form url.Values, out any) error {
	req, err := http.NewRequest("POST", githubOAuthBaseURL+path,
		strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Aixfy")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("unexpected reply from GitHub (HTTP %d)", resp.StatusCode)
	}
	return nil
}
