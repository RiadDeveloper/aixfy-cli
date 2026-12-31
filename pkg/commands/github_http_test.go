package commands

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// recordRetryWaits replaces the retry sleep so tests run fast
// and can check the backoff that would have been waited.
func recordRetryWaits(t *testing.T) *[]time.Duration {
	t.Helper()
	waits := &[]time.Duration{}
	old := githubRetrySleep
	githubRetrySleep = func(d time.Duration) {
		*waits = append(*waits, d)
	}
	t.Cleanup(func() { githubRetrySleep = old })
	return waits
}

// dropConnection closes the connection without answering, the
// way a phone network drop looks to the client: unexpected EOF.
func dropConnection(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		conn.Close()
	}
}

func fakeAPI(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	old := githubAPIBaseURL
	githubAPIBaseURL = srv.URL
	t.Cleanup(func() { githubAPIBaseURL = old })
	t.Setenv("AIXFY_GIT_TOKEN", "testtoken")
	t.Setenv("AIXFY_GIT_USER", "tester")
	t.Setenv("AIXFY_GIT_REFRESH_TOKEN", "")
	t.Setenv("AIXFY_GIT_TOKEN_EXPIRES", "")
	resetRefreshState(t)
}

// The phone report: My Repositories died with a raw
// `Get "https://api.github.com/user/repos?...": unexpected EOF`.
// A dropped connection must be retried quietly instead.
func TestGitHubAPIRetriesEOFThenSucceeds(t *testing.T) {
	waits := recordRetryWaits(t)
	var calls atomic.Int32
	fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			dropConnection(w, r)
			return
		}
		fmt.Fprint(w, `[{"full_name":"tester/one"}]`)
	})

	out, err := githubAPI("/user/repos?per_page=100&sort=updated",
		func(body []byte) (string, error) { return string(body), nil })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tester/one") {
		t.Fatalf("out = %q", out)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
	if len(*waits) != 2 || (*waits)[0] != 500*time.Millisecond ||
		(*waits)[1] != 1500*time.Millisecond {
		t.Fatalf("waits = %v, want [500ms 1.5s]", *waits)
	}
}

// When every try drops, the user gets one clean sentence —
// never the raw Go error with the URL and "unexpected EOF".
func TestGitHubAPIAllRetriesFailCleanError(t *testing.T) {
	recordRetryWaits(t)
	var calls atomic.Int32
	fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		dropConnection(w, r)
	})

	_, err := githubAPI("/user/repos?per_page=100&sort=updated",
		func(body []byte) (string, error) { return string(body), nil })
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), "could not reach GitHub") {
		t.Fatalf("err = %v, want the clean unreachable message", err)
	}
	for _, raw := range []string{"unexpected EOF", "api.github.com", "Get \""} {
		if strings.Contains(err.Error(), raw) {
			t.Fatalf("err leaks raw transport text %q: %v", raw, err)
		}
	}
	if calls.Load() != githubAttempts {
		t.Fatalf("calls = %d, want %d", calls.Load(), githubAttempts)
	}
}

// A temporary GitHub 5xx is retried; one that stays is a clean
// "GitHub is having trouble" message, not a bare status.
func TestGitHubAPIRetries5xx(t *testing.T) {
	recordRetryWaits(t)
	var calls atomic.Int32
	fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"message":"Service Unavailable"}`)
			return
		}
		fmt.Fprint(w, `{"login":"tester"}`)
	})

	out, err := githubAPI("/user",
		func(body []byte) (string, error) { return string(body), nil })
	if err != nil || !strings.Contains(out, "tester") {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
}

func TestGitHubAPI5xxFinalCleanError(t *testing.T) {
	recordRetryWaits(t)
	var calls atomic.Int32
	fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	})

	_, err := githubAPI("/user",
		func(body []byte) (string, error) { return string(body), nil })
	if err == nil || !strings.Contains(err.Error(), "having trouble") {
		t.Fatalf("err = %v, want the clean busy message", err)
	}
	if calls.Load() != githubAttempts {
		t.Fatalf("calls = %d, want %d", calls.Load(), githubAttempts)
	}
}

// Final answers are not retried: a 401 with no refresh token
// fails at once (the refresh-and-retry path is separate), and
// a 404 is asked once.
func TestGitHubAPINoRetryOnFinalStatus(t *testing.T) {
	recordRetryWaits(t)
	for _, status := range []int{401, 404, 422} {
		var calls atomic.Int32
		fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(status)
		})
		_, err := githubAPI("/user",
			func(body []byte) (string, error) { return string(body), nil })
		if err == nil {
			t.Fatalf("status %d: want an error", status)
		}
		if calls.Load() != 1 {
			t.Fatalf("status %d: calls = %d, want 1", status, calls.Load())
		}
	}
}

// Create-repo retries resend the whole body. And if the first
// try really created the repository but its answer was lost,
// the retry's 422 reuses that repository — no duplicate.
func TestCreateRepoRetryResendsBodyAndReuses(t *testing.T) {
	recordRetryWaits(t)
	var creates atomic.Int32
	var bodies []string
	fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == "POST" && r.URL.Path == "/user/repos":
			bodies = append(bodies, string(body))
			if creates.Add(1) == 1 {
				// Created on GitHub, answer lost on the way.
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
				return
			}
			w.WriteHeader(422)
			fmt.Fprint(w, `{"message":"name already exists"}`)
		case r.URL.Path == "/repos/tester/newrepo":
			fmt.Fprint(w, `{"clone_url":"https://github.com/tester/newrepo.git","private":true}`)
		default:
			w.WriteHeader(404)
		}
	})

	cloneURL, err := githubCreateRepo("newrepo", true)
	if err != nil {
		t.Fatal(err)
	}
	if cloneURL != "https://github.com/tester/newrepo.git" {
		t.Fatalf("cloneURL = %q", cloneURL)
	}
	if len(bodies) != 2 || bodies[0] != bodies[1] ||
		!strings.Contains(bodies[1], `"name":"newrepo"`) {
		t.Fatalf("bodies = %q, want the same whole body twice", bodies)
	}
}

// The OAuth form posts retry too, body resent whole — this is
// the sign-in and token-refresh path.
func TestOAuthPostRetriesDroppedConnection(t *testing.T) {
	recordRetryWaits(t)
	var calls atomic.Int32
	var forms []string
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			forms = append(forms, string(body))
			if calls.Add(1) < 3 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
				return
			}
			fmt.Fprint(w, `{"access_token":"newtoken","expires_in":28800}`)
		}))
	t.Cleanup(srv.Close)
	old := githubOAuthBaseURL
	githubOAuthBaseURL = srv.URL
	t.Cleanup(func() { githubOAuthBaseURL = old })

	var tok deviceTokenResponse
	err := oauthPost(&http.Client{Timeout: 5 * time.Second},
		"/login/oauth/access_token", url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {"oldrefresh"},
		}, &tok)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "newtoken" {
		t.Fatalf("token = %q", tok.AccessToken)
	}
	if len(forms) != 3 || forms[0] != forms[2] ||
		!strings.Contains(forms[2], "grant_type=refresh_token") {
		t.Fatalf("forms = %q, want the same whole form each try", forms)
	}
}

// A timed-out release lookup (the upgrade path) retries; the
// answer that finally arrives is used.
func TestFetchReleaseRetriesTimeout(t *testing.T) {
	recordRetryWaits(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				time.Sleep(400 * time.Millisecond)
			}
			fmt.Fprint(w, `{"tag_name":"v1.0.0","assets":[]}`)
		}))
	t.Cleanup(srv.Close)

	client := &http.Client{Timeout: 80 * time.Millisecond}
	release, err := fetchRelease(srv.URL, "", client)
	if err != nil {
		t.Fatal(err)
	}
	if release.TagName != "v1.0.0" || calls.Load() != 2 {
		t.Fatalf("release = %+v, calls = %d", release, calls.Load())
	}
}

// The small upgrade downloads retry a temporary 5xx and leave
// a final status alone.
func TestGetWithTokenRetries5xxOnly(t *testing.T) {
	recordRetryWaits(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, "checksum")
		}))
	t.Cleanup(srv.Close)

	u := &UpgradeCommand{}
	resp, err := u.getWithToken(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "checksum" || calls.Load() != 3 {
		t.Fatalf("body = %q, calls = %d", body, calls.Load())
	}

	calls.Store(0)
	missing := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
	t.Cleanup(missing.Close)
	resp, err = u.getWithToken(missing.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 || calls.Load() != 1 {
		t.Fatalf("status = %d, calls = %d, want 404 once",
			resp.StatusCode, calls.Load())
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestTransientNetworkError(t *testing.T) {
	transient := []error{
		io.EOF,
		io.ErrUnexpectedEOF,
		fmt.Errorf("Get \"https://api.github.com/user/repos\": unexpected EOF"),
		errors.New("read tcp: connection reset by peer"),
		errors.New("dial tcp: i/o timeout"),
		errors.New("Client.Timeout exceeded while awaiting headers"),
		timeoutError{},
		&net.DNSError{Err: "temporary failure in name resolution",
			IsTemporary: true},
		&net.DNSError{Err: "no such host"},
	}
	for _, err := range transient {
		if !transientNetworkError(err) {
			t.Errorf("transientNetworkError(%v) = false, want true", err)
		}
	}
	final := []error{
		nil,
		errors.New("authentication required"),
		x509.UnknownAuthorityError{},
		errors.New("x509: certificate signed by unknown authority"),
		errors.New("repository not found"),
	}
	for _, err := range final {
		if transientNetworkError(err) {
			t.Errorf("transientNetworkError(%v) = true, want false", err)
		}
	}
}

// A non-transient transport failure is asked once, and still
// comes back as the clean message.
func TestGitHubRequestNoRetryOnCertError(t *testing.T) {
	recordRetryWaits(t)
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(
		func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, x509.UnknownAuthorityError{}
		})}
	_, _, _, err := githubRequest(client, 1<<20, githubAttempts,
		func() (*http.Request, error) {
			return http.NewRequest("GET", "https://api.github.com/user", nil)
		})
	if !errors.Is(err, errGitHubUnreachable) {
		t.Fatalf("err = %v, want errGitHubUnreachable", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
