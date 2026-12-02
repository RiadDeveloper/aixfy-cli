package jarsecurity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// All keys in this file are generated fresh per test run, EXCEPT
// TestVerifyJarRealEmbeddedKey: that one verifies a committed
// fixture signed with the real key against the embedded public key
// in keys.go (public, not a secret — see testdata/real-key/README.md).
// No test here ever reads the real private key, and no secret value
// is ever printed.

func testSecret(t *testing.T) []byte {
	t.Helper()
	secret := make([]byte, 32)
	for i := range secret {
		secret[i] = byte(i*7 + 3)
	}
	return secret
}

func TestMintTokenFormat(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tok, err := mintTokenWithSecret(JarIDProcessor, "test-kid", testSecret(t), now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 6 {
		t.Fatalf("token has %d parts, want 6: %q", len(parts), tok)
	}
	if parts[0] != "v1" || parts[1] != "test-kid" || parts[4] != JarIDProcessor {
		t.Fatalf("token fields wrong: %v", parts)
	}
	nonce, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(nonce) != 32 {
		t.Fatalf("nonce is not 32 raw bytes: %q (%v)", parts[2], err)
	}
	if parts[3] != "1800000300" {
		t.Fatalf("exp = %q, want 1800000300 (now+300s)", parts[3])
	}
	if err := verifyTokenWithSecret(tok, JarIDProcessor, "test-kid", testSecret(t), now); err != nil {
		t.Fatalf("fresh token did not verify: %v", err)
	}
}

func TestMintTokenUnknownJarID(t *testing.T) {
	if _, err := mintTokenWithSecret("not-a-jar", "test-kid", testSecret(t), time.Now()); err == nil {
		t.Fatal("minted a token for an unknown jar-id, want an error")
	}
}

func TestVerifyTokenWrongJarID(t *testing.T) {
	now := time.Now()
	tok, err := mintTokenWithSecret(JarIDDesugar, "test-kid", testSecret(t), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyTokenWithSecret(tok, JarIDProcessor, "test-kid", testSecret(t), now); err == nil {
		t.Fatal("desugar token verified as a processor token, want an error")
	}
}

func TestVerifyTokenTamperedHMAC(t *testing.T) {
	now := time.Now()
	tok, err := mintTokenWithSecret(JarIDRelocator, "test-kid", testSecret(t), now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	// Flip the FIRST character of the HMAC (keep it valid base64url).
	// The first char carries 6 data bits, so the decoded HMAC always
	// changes. Flipping the LAST char was a flake: a 32-byte HMAC
	// encodes to 43 base64url chars whose last char holds only 4 data
	// bits plus 2 zero padding bits, and an A<->B flip touches only
	// the lowest (padding) bit — the tampered token then still
	// verified whenever the last char happened to be 'A' or 'B'.
	hmac := parts[5]
	if hmac[0] == 'A' {
		hmac = "B" + hmac[1:]
	} else {
		hmac = "A" + hmac[1:]
	}
	parts[5] = hmac
	if err := verifyTokenWithSecret(strings.Join(parts, "."), JarIDRelocator, "test-kid", testSecret(t), now); err == nil {
		t.Fatal("tampered token verified, want an error")
	}
}

func TestVerifyTokenTamperedPayload(t *testing.T) {
	now := time.Now()
	tok, err := mintTokenWithSecret(JarIDRelocator, "test-kid", testSecret(t), now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	parts[4] = JarIDDesugar // rebind the payload without re-signing
	if err := verifyTokenWithSecret(strings.Join(parts, "."), JarIDDesugar, "test-kid", testSecret(t), now); err == nil {
		t.Fatal("re-bound token verified, want an error")
	}
}

func TestVerifyTokenExpiry(t *testing.T) {
	secret := testSecret(t)
	now := time.Now()
	tok, err := mintTokenWithSecret(JarIDProcessor, "test-kid", secret, now)
	if err != nil {
		t.Fatal(err)
	}
	// Expired: 301s later the token is dead.
	if err := verifyTokenWithSecret(tok, JarIDProcessor, "test-kid", secret, now.Add(301*time.Second)); err == nil {
		t.Fatal("expired token verified, want an error")
	}
	// Still valid 299s later.
	if err := verifyTokenWithSecret(tok, JarIDProcessor, "test-kid", secret, now.Add(299*time.Second)); err != nil {
		t.Fatalf("token valid at +299s did not verify: %v", err)
	}
	// An expiry absurdly far in the future is rejected even if the
	// HMAC is valid (a forged long-lived token).
	future, err := mintTokenWithSecret(JarIDProcessor, "test-kid", secret, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyTokenWithSecret(future, JarIDProcessor, "test-kid", secret, now); err == nil {
		t.Fatal("token expiring a day out verified, want an error")
	}
}

func TestVerifyTokenMalformedAndUnknownKid(t *testing.T) {
	secret := testSecret(t)
	now := time.Now()
	for _, bad := range []string{"", "v1", "v1.a.b.c", "v2.kid.aaaa.123.processor.aaaa", "v1.kid.!!!.123.processor.aaaa"} {
		if err := verifyTokenWithSecret(bad, JarIDProcessor, "test-kid", secret, now); err == nil {
			t.Fatalf("malformed token %q verified, want an error", bad)
		}
	}
	tok, err := mintTokenWithSecret(JarIDProcessor, "test-kid", secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyTokenWithSecret(tok, JarIDProcessor, "other-kid", secret, now); err == nil {
		t.Fatal("token verified under an unknown kid, want an error")
	}
	// A different secret must not verify the same token.
	other := make([]byte, 32)
	for i := range other {
		other[i] = byte(255 - i)
	}
	if err := verifyTokenWithSecret(tok, JarIDProcessor, "test-kid", other, now); err == nil {
		t.Fatal("token verified under a different secret, want an error")
	}
}

// TestMintVerifyRoundTrip exercises the real generated key material
// (keys.go): a token minted with the embedded secret verifies
// under the same secret. It prints no key material.
func TestMintVerifyRoundTrip(t *testing.T) {
	tok, err := MintToken(JarIDKotlinDriver)
	if err != nil {
		t.Fatalf("MintToken with embedded keys: %v", err)
	}
	if err := VerifyToken(tok, JarIDKotlinDriver); err != nil {
		t.Fatalf("embedded token did not verify: %v", err)
	}
	if err := VerifyToken(tok, JarIDXtendDriver); err == nil {
		t.Fatal("kotlin-driver token verified as xtend-driver, want an error")
	}
}

func TestTokenChildSetupLinuxPipe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("pipe channel is Linux-only")
	}
	token := "v1.test.fake-token"
	extraFiles, env, cleanup, err := TokenChildSetup(token)
	if err != nil {
		t.Fatalf("TokenChildSetup: %v", err)
	}
	defer cleanup()
	if len(extraFiles) != 1 {
		t.Fatalf("extraFiles = %d, want 1 (the pipe read end)", len(extraFiles))
	}
	if len(env) != 1 || env[0] != "AIXFY_TOKEN_FD=3" {
		t.Fatalf("env = %v, want [AIXFY_TOKEN_FD=3]", env)
	}
	data, err := io.ReadAll(extraFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != token+"\n" {
		t.Fatalf("pipe carried %q, want %q", string(data), token+"\n")
	}
}

// testInstallRoot builds a fake install root with a signed manifest
// covering one jar. The manifest is signed with a fresh test
// Ed25519 key, and publicKeysFunc is swapped to trust it.
func testInstallRoot(t *testing.T, jarRel, jarContent string, sign bool) (root string, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	jarPath := filepath.Join(root, filepath.FromSlash(jarRel))
	if err := os.MkdirAll(filepath.Dir(jarPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jarPath, []byte(jarContent), 0644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(jarContent))
	m := manifest{
		Version: "v1.0.0",
		KeyID:   "test-kid",
		Files:   map[string]string{jarRel: hex.EncodeToString(sum[:])},
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, manifestFileName), data, 0644); err != nil {
		t.Fatal(err)
	}
	if sign {
		sig := ed25519.Sign(priv, data)
		if err := os.WriteFile(filepath.Join(root, manifestSigFileName), []byte(base64.StdEncoding.EncodeToString(sig)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	old := publicKeysFunc
	publicKeysFunc = func() (map[string][]byte, error) {
		return map[string][]byte{"test-kid": []byte(pub)}, nil
	}
	t.Cleanup(func() { publicKeysFunc = old })
	return root, priv
}

func TestVerifyJarGoodSignature(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	if err := VerifyJar(root, filepath.Join(root, "tools", "aixfy-processor.jar")); err != nil {
		t.Fatalf("good jar did not verify: %v", err)
	}
}

func TestVerifyJarBadSignature(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	// Corrupt the manifest after signing: the signature must fail.
	manifestPath := filepath.Join(root, manifestFileName)
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, ' ')
	if err := os.WriteFile(manifestPath, data, 0644); err != nil {
		t.Fatal(err)
	}
	err = VerifyJar(root, filepath.Join(root, "tools", "aixfy-processor.jar"))
	if err == nil {
		t.Fatal("tampered manifest verified, want an error")
	}
	if strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered manifest failed at the hash step, want the signature error: %v", err)
	}
}

func TestVerifyJarTamperedJar(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-desugar.jar", "desugar-bytes", true)
	jarPath := filepath.Join(root, "tools", "aixfy-desugar.jar")
	if err := os.WriteFile(jarPath, []byte("desugar-bytes!"), 0644); err != nil {
		t.Fatal(err)
	}
	err := VerifyJar(root, jarPath)
	if err == nil {
		t.Fatal("tampered jar verified, want an error")
	}
	if !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered jar error does not name the hash check: %v", err)
	}
	if !strings.Contains(err.Error(), jarPath) {
		t.Fatalf("tampered jar error does not name the jar: %v", err)
	}
}

func TestVerifyJarMissingEntry(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	other := filepath.Join(root, "tools", "other.jar")
	if err := os.WriteFile(other, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	err := VerifyJar(root, other)
	if !errors.Is(err, ErrNoManifestEntry) {
		t.Fatalf("unlisted jar error = %v, want ErrNoManifestEntry", err)
	}
}

func TestVerifyJarMissingManifest(t *testing.T) {
	root := t.TempDir()
	jarPath := filepath.Join(root, "tools", "a.jar")
	if err := os.MkdirAll(filepath.Dir(jarPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jarPath, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	err := VerifyJar(root, jarPath)
	if !errors.Is(err, ErrNoManifest) {
		t.Fatalf("no-manifest error = %v, want ErrNoManifest", err)
	}
}

func TestVerifyJarUnsignedManifestStillChecksHash(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", false)
	jarPath := filepath.Join(root, "tools", "aixfy-processor.jar")
	// Hash matches, .sig absent: warn-and-proceed sentinel.
	if err := VerifyJar(root, jarPath); !errors.Is(err, ErrNoManifestSignature) {
		t.Fatalf("unsigned manifest error = %v, want ErrNoManifestSignature", err)
	}
	// Hash mismatch with no .sig: still a hard failure, not the
	// unsigned-manifest sentinel.
	if err := os.WriteFile(jarPath, []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	err := VerifyJar(root, jarPath)
	if err == nil || errors.Is(err, ErrNoManifestSignature) {
		t.Fatalf("tampered jar under unsigned manifest error = %v, want a hash error", err)
	}
}

func TestVerifyManifestSignatureKeyID(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"version":"v1.0.0","key_id":"test-kid","files":{}}`)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, data))
	old := publicKeysFunc
	pub := priv.Public().(ed25519.PublicKey)
	publicKeysFunc = func() (map[string][]byte, error) {
		return map[string][]byte{"test-kid": []byte(pub)}, nil
	}
	defer func() { publicKeysFunc = old }()
	if err := VerifyManifestSignature(data, sig); err != nil {
		t.Fatalf("good signature did not verify: %v", err)
	}
	if err := VerifyManifestSignature(data, base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte("other")))); err == nil {
		t.Fatal("signature over other bytes verified, want an error")
	}
	// Unknown kid.
	data2 := []byte(`{"version":"v1.0.0","key_id":"no-such-kid","files":{}}`)
	if err := VerifyManifestSignature(data2, sig); err == nil {
		t.Fatal("unknown kid verified, want an error")
	}
}

// TestVerifyJarRealEmbeddedKey (R-06, 2026-12-02): CI never verified
// the REAL embedded Ed25519 public key against the REAL signing
// key — the dry-run signs with throwaway keys (kid ci-test-kid)
// and every unit test swaps in test keys. A rotation slip or a
// typo in the CI secret would pass CI green and surface only after
// release as a hard VerifyJar failure at the first jar spawn.
//
// testdata/real-key is a manifest signed with the real private key
// (see its README.md — the signature is public-safe; the private
// key never leaves the build machine). This test deliberately does
// NOT swap publicKeysFunc: it verifies against the embedded key in
// keys.go, so in CI — where keys.go is generated from the repo
// secrets — it fails if the secret and the signing key ever
// disagree. Each sub-case gets its own copy of the fixture: the
// verified manifest is cached per install root per process, so
// mutating one copy must not leak into the next case.
func TestVerifyJarRealEmbeddedKey(t *testing.T) {
	copyFixture := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		if err := os.CopyFS(root, os.DirFS(filepath.Join("testdata", "real-key"))); err != nil {
			t.Fatal(err)
		}
		return root
	}

	// Good fixture: the signature over the exact manifest bytes
	// verifies against the real embedded key, and the jar hash
	// matches — the full VerifyJar path, end to end.
	root := copyFixture(t)
	// Guard (CI run 46814299198): the manifest is signed over its
	// exact bytes, so a CRLF checkout (Windows core.autocrlf=true)
	// breaks the signature and VerifyJar fails with a misleading
	// "signature is INVALID". Check the bytes first and fail with
	// the real cause; the .gitattributes eol=lf rule on this
	// fixture is what prevents it.
	manifestBytes, err := os.ReadFile(filepath.Join(root, manifestFileName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(manifestBytes, []byte("\r")) {
		t.Fatal("real-key fixture manifest contains CR bytes: the checkout converted its line endings to CRLF (e.g. Windows core.autocrlf=true), which changes the signed bytes and breaks the signature — .gitattributes must force eol=lf for pkg/jarsecurity/testdata/real-key/")
	}
	jarPath := filepath.Join(root, "tools", "fixture.jar")
	if err := VerifyJar(root, jarPath); err != nil {
		t.Fatalf("real-key fixture did not verify against the embedded key: %v", err)
	}
	// Same check at the signature level, without the hash step.
	data, err := os.ReadFile(filepath.Join(root, manifestFileName))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile(filepath.Join(root, manifestSigFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyManifestSignature(data, string(sig)); err != nil {
		t.Fatalf("real-key fixture signature did not verify against the embedded key: %v", err)
	}

	// Tampered jar: the hash check must actually run, not just
	// the signature.
	root = copyFixture(t)
	jarPath = filepath.Join(root, "tools", "fixture.jar")
	if err := os.WriteFile(jarPath, []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyJar(root, jarPath); err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered fixture jar error = %v, want a hash error", err)
	}

	// Tampered signature: a bad .sig must fail, never pass.
	root = copyFixture(t)
	jarPath = filepath.Join(root, "tools", "fixture.jar")
	if err := os.WriteFile(filepath.Join(root, manifestSigFileName), []byte(base64.StdEncoding.EncodeToString(make([]byte, 64))), 0644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyJar(root, jarPath); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("bad-signature fixture error = %v, want a signature error", err)
	}
}

// TestVerifyJarRelativeRoot (D-P2-1): a relative installRoot used to
// make filepath.Rel fail, so VerifyJar returned ErrNoManifestEntry
// and the caller warned-and-proceeded — the hash check never ran.
// A relative root must verify exactly like an absolute one.
func TestVerifyJarRelativeRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "install")
	jarRel := "tools/aixfy-processor.jar"
	jarPath := filepath.Join(root, filepath.FromSlash(jarRel))
	if err := os.MkdirAll(filepath.Dir(jarPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jarPath, []byte("processor-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("processor-bytes"))
	m := manifest{
		Version: "v1.0.0",
		KeyID:   "test-kid",
		Files:   map[string]string{jarRel: hex.EncodeToString(sum[:])},
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, manifestFileName), data, 0644); err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(priv, data)
	if err := os.WriteFile(filepath.Join(root, manifestSigFileName), []byte(base64.StdEncoding.EncodeToString(sig)), 0644); err != nil {
		t.Fatal(err)
	}
	old := publicKeysFunc
	publicKeysFunc = func() (map[string][]byte, error) {
		return map[string][]byte{"test-kid": []byte(pub)}, nil
	}
	t.Cleanup(func() { publicKeysFunc = old })

	t.Chdir(parent)

	// Good jar, relative root and relative jar path: must verify.
	if err := VerifyJar("install", filepath.Join("install", "tools", "aixfy-processor.jar")); err != nil {
		t.Fatalf("relative root did not verify good jar: %v", err)
	}
	// Tampered jar, relative root: the hash check must actually run.
	if err := os.WriteFile(jarPath, []byte("processor-bytes!"), 0644); err != nil {
		t.Fatal(err)
	}
	err = VerifyJar("install", filepath.Join("install", "tools", "aixfy-processor.jar"))
	if err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered jar under relative root error = %v, want a hash error", err)
	}
}

// NEW-19: VerifyJar's Rel mapping used the uncanonicalized root,
// so a root spelled through a symlink with a real-path jar
// spelling failed the containment check — even though the manifest
// itself loaded fine (D-P2-38 canonicalized the cache key). The
// mismatch runs in both directions, and both must verify.
func TestVerifyJarSymlinkedRootRealJar(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	link := filepath.Join(t.TempDir(), "link-root")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	// Symlinked root, real-path jar spelling.
	if err := VerifyJar(link, filepath.Join(root, "tools", "aixfy-processor.jar")); err != nil {
		t.Fatalf("symlinked root + real-path jar did not verify: %v", err)
	}
}

func TestVerifyJarRealRootSymlinkedJar(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	link := filepath.Join(t.TempDir(), "link-root")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	// Real-path root, jar spelled through the symlinked dir.
	if err := VerifyJar(root, filepath.Join(link, "tools", "aixfy-processor.jar")); err != nil {
		t.Fatalf("real root + symlinked jar spelling did not verify: %v", err)
	}
}

// NEW-19: a tampered jar must still be refused when the root is
// spelled through a symlink — canonicalization must not skip the
// hash check.
func TestVerifyJarTamperedJarSymlinkedRoot(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	link := filepath.Join(t.TempDir(), "link-root")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	jarPath := filepath.Join(root, "tools", "aixfy-processor.jar")
	if err := os.WriteFile(jarPath, []byte("processor-bytes!"), 0644); err != nil {
		t.Fatal(err)
	}
	err := VerifyJar(link, jarPath)
	if err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered jar under symlinked root error = %v, want a hash error", err)
	}
}

// NEW-19: a jar inside the root that is itself a symlink to a file
// outside the root must be refused, even when the outside file's
// bytes match the manifest entry for the inside path. Before the
// fix, Rel saw only the inside spelling and the outside file
// verified as an inside jar.
func TestVerifyJarSymlinkEscapeStillRefused(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// The outside file carries exactly the bytes the manifest
	// hash expects for the inside path.
	outside := filepath.Join(t.TempDir(), "evil.jar")
	if err := os.WriteFile(outside, []byte("evil-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	jarLink := filepath.Join(root, "tools", "evil.jar")
	if err := os.MkdirAll(filepath.Dir(jarLink), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, jarLink); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("evil-bytes"))
	m := manifest{Version: "v1.0.0", KeyID: "test-kid", Files: map[string]string{"tools/evil.jar": hex.EncodeToString(sum[:])}}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, manifestFileName), data, 0644); err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(priv, data)
	if err := os.WriteFile(filepath.Join(root, manifestSigFileName), []byte(base64.StdEncoding.EncodeToString(sig)), 0644); err != nil {
		t.Fatal(err)
	}
	old := publicKeysFunc
	publicKeysFunc = func() (map[string][]byte, error) {
		return map[string][]byte{"test-kid": []byte(pub)}, nil
	}
	t.Cleanup(func() { publicKeysFunc = old })
	if err := VerifyJar(root, jarLink); err == nil || !errors.Is(err, ErrNoManifestEntry) {
		t.Fatalf("symlink-escape jar error = %v, want ErrNoManifestEntry", err)
	}
}

// D-P2-38: the manifest cache was keyed by the install root exactly
// as passed, so the same root reached through a symlink got a second
// entry — and after a mid-process manifest replacement the two
// spellings could verify jars against different manifests. Spelling
// variants must share one entry.
func TestManifestCacheSpellingVariantsShareEntry(t *testing.T) {
	root, priv := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	if _, _, err := loadVerifiedManifest(root); err != nil {
		t.Fatalf("load via real root: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link-root")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	// Replace the manifest on disk with a re-signed one listing a
	// different hash for the same jar.
	sum := sha256.Sum256([]byte("other-bytes"))
	m := manifest{Version: "v1.0.0", KeyID: "test-kid", Files: map[string]string{"tools/aixfy-processor.jar": hex.EncodeToString(sum[:])}}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, manifestFileName), data, 0644); err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(priv, data)
	if err := os.WriteFile(filepath.Join(root, manifestSigFileName), []byte(base64.StdEncoding.EncodeToString(sig)), 0644); err != nil {
		t.Fatal(err)
	}
	// The symlinked spelling must see the CACHED manifest (the
	// original hash), not the replaced one on disk.
	got, _, err := loadVerifiedManifest(link)
	if err != nil {
		t.Fatalf("load via symlinked root: %v", err)
	}
	want := sha256.Sum256([]byte("processor-bytes"))
	if got.Files["tools/aixfy-processor.jar"] != hex.EncodeToString(want[:]) {
		t.Fatal("symlinked root saw the replaced manifest, not the cached one — the cache key is not canonicalized")
	}
}
