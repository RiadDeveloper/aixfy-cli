package commands

// One retry policy for every GitHub API call (account, repos,
// create repo, OAuth sign-in and refresh, release lookup).
// A phone network drops requests all the time — unexpected EOF,
// a reset connection, a DNS hiccup — and GitHub itself answers
// a temporary 5xx now and then. None of that means the action
// failed, so the request is sent again a couple of times with a
// short wait between tries before the user sees anything.
//
// Requests are rebuilt for every try (makeReq), so a body is
// always sent whole again. Retrying is safe for the calls that
// use this: reads change nothing, the OAuth posts only mint a
// fresh code/token pair, and a create-repo retry that finds the
// repository already created lands on the existing 422-reuse
// path instead of making a second repository.

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// githubAttempts is the total number of tries for one GitHub
// API request: the first try plus two retries.
const githubAttempts = 3

// githubRetryWaits is the pause before retry 1 and retry 2.
// Short, so a dropped request recovers quickly, but never a
// hammer on a struggling connection or on GitHub.
var githubRetryWaits = []time.Duration{
	500 * time.Millisecond,
	1500 * time.Millisecond,
}

// Test seam: tests record the waits instead of sleeping.
var githubRetrySleep = time.Sleep

// errGitHubUnreachable is the one message for a GitHub request
// that still failed after the retries. The raw transport error
// (a URL and "unexpected EOF") never reaches the user.
var errGitHubUnreachable = errors.New(
	"could not reach GitHub. Check the internet connection, then try again")

// githubBusyError is the message for a temporary GitHub 5xx
// that stayed after the retries.
func githubBusyError(status int) error {
	return fmt.Errorf("GitHub is having trouble right now (HTTP %d). "+
		"Wait a moment, then try again", status)
}

// retryableGitHubStatus reports whether GitHub's answer is the
// temporary kind: a server-side 5xx that a retry can outlive.
// Auth, not-found, validation and rate-limit answers are final
// here — the 401 refresh-and-retry lives with the callers, and
// retrying a rate limit only makes it worse.
func retryableGitHubStatus(status int) bool {
	switch status {
	case http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	}
	return false
}

// transientNetworkError reports whether a transport failure is
// the kind that goes away on its own: a dropped or reset
// connection, a timeout, a temporary DNS failure. Certificate
// and other configuration failures are not transient — retrying
// them changes nothing.
func transientNetworkError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.IsTemporary || dnsErr.IsTimeout ||
			strings.Contains(strings.ToLower(dnsErr.Err), "no such host") ||
			strings.Contains(strings.ToLower(dnsErr.Err), "server misbehaving")
	}
	// Some failures arrive flattened into a message by the
	// layers below (go-git, the TLS stack), so the words count
	// too. Certificate problems are deliberately absent.
	msg := strings.ToLower(err.Error())
	for _, word := range []string{
		"unexpected eof",
		"connection reset",
		"connection aborted",
		"connection refused",
		"broken pipe",
		"i/o timeout",
		"client.timeout exceeded",
		"tls handshake timeout",
		"temporary failure in name resolution",
		"no such host",
		"server misbehaving",
		"network is unreachable",
		"connection timed out",
		"eof",
	} {
		if strings.Contains(msg, word) {
			return true
		}
	}
	return false
}

// githubWaitBeforeRetry pauses before the next try. A short
// Retry-After from GitHub wins over the default wait; a long
// one is not slept through — the caller reports the failure
// and the user retries when ready.
func githubWaitBeforeRetry(attempt int, header http.Header) {
	wait := githubRetryWaits[min(attempt, len(githubRetryWaits)-1)]
	if header != nil {
		if secs, err := strconv.Atoi(
			strings.TrimSpace(header.Get("Retry-After"))); err == nil &&
			secs > 0 && secs <= 5 {
			wait = time.Duration(secs) * time.Second
		}
	}
	githubRetrySleep(wait)
}

// githubRequest sends one GitHub API request with the retry
// policy above and reads the whole answer (at most limit
// bytes) inside the retry loop, so a connection that drops
// mid-body is retried too. It returns the final status,
// headers and body; a transport failure that survives every
// try comes back as errGitHubUnreachable, never raw.
func githubRequest(client *http.Client, limit int64, attempts int,
	makeReq func() (*http.Request, error),
) (int, http.Header, []byte, error) {
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; ; attempt++ {
		req, err := makeReq()
		if err != nil {
			return 0, nil, nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			if attempt+1 < attempts && transientNetworkError(err) {
				githubWaitBeforeRetry(attempt, nil)
				continue
			}
			return 0, nil, nil, errGitHubUnreachable
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit))
		header := resp.Header
		status := resp.StatusCode
		resp.Body.Close()
		if readErr != nil {
			if attempt+1 < attempts && transientNetworkError(readErr) {
				githubWaitBeforeRetry(attempt, nil)
				continue
			}
			return 0, nil, nil, errGitHubUnreachable
		}
		if attempt+1 < attempts && retryableGitHubStatus(status) {
			githubWaitBeforeRetry(attempt, header)
			continue
		}
		return status, header, body, nil
	}
}
