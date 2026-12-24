package utils

// TLS root certificates for the pure-Go binary.
//
// On desktop Go finds the OS trust store by itself. On Android
// it cannot: there is no /etc/ssl/certs and no resolv.conf-style
// pointer to /system/etc/security/cacerts, and the app never set
// SSL_CERT_FILE, so every HTTPS call the CLI made on the phone
// (git clone, GitHub login/repos, upgrade download) failed with
// "x509: certificate signed by unknown authority" — surfacing in
// the app only as "Git failed" (phone report 2026-12-25).
//
// Fix: ship the Mozilla root bundle inside the binary and add it
// to the default transport's pool, on top of whatever system
// pool exists. http.DefaultTransport is what go-git, the GitHub
// API calls and the downloader all use, so one install at
// startup covers every HTTPS path. Verification stays fully on;
// this only supplies the roots Android does not expose.

import (
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"net/http"
	"sync"
)

//go:embed cacerts.txt
var bundledCACerts []byte

var installRootCAsOnce sync.Once

// RootCAPool returns a pool holding the system roots (when the
// OS exposes any) plus the bundled Mozilla roots.
func RootCAPool() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(bundledCACerts)
	return pool
}

// InstallRootCAs points http.DefaultTransport at RootCAPool.
// Safe to call more than once; only the first call acts.
func InstallRootCAs() {
	installRootCAsOnce.Do(func() {
		transport, ok := http.DefaultTransport.(*http.Transport)
		if !ok || transport == nil {
			return
		}
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		if transport.TLSClientConfig.RootCAs == nil {
			transport.TLSClientConfig.RootCAs = RootCAPool()
		}
	})
}
