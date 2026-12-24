package utils

import (
	"crypto/x509"
	"net/http"
	"testing"
)

// Phone bug 2026-12-25: clone failed with only "Git failed" in
// the app; the CLI's HTTPS had no root pool on Android. The
// bundled Mozilla roots must parse and land on the default
// transport (go-git and the GitHub calls ride it).
func TestBundledRootCAs(t *testing.T) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(bundledCACerts) {
		t.Fatal("bundled cacerts.txt did not parse")
	}
	if got := RootCAPool(); got == nil {
		t.Fatal("RootCAPool returned nil")
	}
	InstallRootCAs()
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil ||
		transport.TLSClientConfig.RootCAs == nil {
		t.Fatal("default transport has no root pool after InstallRootCAs")
	}
	// Second call is a no-op, not a panic or a pool swap.
	before := transport.TLSClientConfig.RootCAs
	InstallRootCAs()
	if transport.TLSClientConfig.RootCAs != before {
		t.Fatal("InstallRootCAs replaced the pool on second call")
	}
}
