package jarsecurity

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Jar IDs, bound into every per-spawn token so a token minted for
// one jar cannot be replayed to another. The values are fixed by
// docs/jar-security.md; the Java side validates the same strings.
const (
	JarIDProcessor     = "processor"
	JarIDDesugar       = "desugar"
	JarIDRelocator     = "relocator"
	JarIDGradlePackage = "gradle-package"
	JarIDKotlinDriver  = "kotlin-driver"
	JarIDXtendDriver   = "xtend-driver"
	JarIDJavacDaemon   = "javac-daemon"
	JarIDD8Daemon      = "d8-daemon"
	JarIDR8Daemon      = "r8-daemon"
)

// validJarIDs is the full set MintToken accepts.
var validJarIDs = map[string]bool{
	JarIDProcessor:     true,
	JarIDDesugar:       true,
	JarIDRelocator:     true,
	JarIDGradlePackage: true,
	JarIDKotlinDriver:  true,
	JarIDXtendDriver:   true,
	JarIDJavacDaemon:   true,
	JarIDD8Daemon:      true,
	JarIDR8Daemon:      true,
}

// Token lifetime: 5 minutes from minting. Validation happens at
// child-process start, so a long build needs no long-lived token.
const tokenLifetime = 300 * time.Second

// tokenClockSkew is how far in the future a token's expiry may lie
// and still be accepted (a child whose clock runs ahead of the
// minter's). Minting never produces an expiry beyond now + 300s.
const tokenClockSkew = 60 * time.Second

// Manifest file names at the install root. The manifest itself is
// written by the upgrade flow (pkg/commands/upgrade_tools.go);
// the .sig is the detached Ed25519 signature over the exact
// manifest bytes, base64, one line.
const (
	manifestFileName    = ".aixfy-tools-manifest.json"
	manifestSigFileName = ".aixfy-tools-manifest.json.sig"
)

// Sentinels returned by VerifyJar for the "no signed manifest to
// check against" cases. Callers treat these as warn-and-proceed
// (a legacy / developer install has no manifest yet — see the
// policy note on VerifyJar); every other error fails the build.
// They are distinct errors, not a single boolean, so the caller
// can say exactly what was missing.
var (
	// ErrNoManifest: no manifest file exists at the install root.
	ErrNoManifest = errors.New("jar security: no signed tools manifest at the install root")
	// ErrNoManifestSignature: the manifest exists but its .sig
	// file does not (a release predating manifest signing). The
	// jar hash was still checked against the manifest itself.
	ErrNoManifestSignature = errors.New("jar security: tools manifest has no signature file (hash checked against the unsigned manifest)")
	// ErrNoManifestEntry: the jar is not listed in the manifest
	// (an unversioned fallback jar, or a jar outside the signed
	// tree such as a CacheBox fallback artifact).
	ErrNoManifestEntry = errors.New("jar security: jar is not listed in the signed tools manifest")
)

// manifest mirrors the release tools manifest
// (pkg/commands/upgrade_tools.go toolsManifest) plus the key id
// the signature was made with. The release manifest gains
// "key_id" when it is signed; older manifests carry no key id and
// verify against the single embedded key.
type manifest struct {
	Version string            `json:"version"`
	KeyID   string            `json:"key_id,omitempty"`
	Files   map[string]string `json:"files"`
}

// manifestCacheEntry is one verified manifest, cached per process
// per install root: the signature is verified once, then every
// jar hash is checked against the cached file list. A manifest
// replaced mid-process (by an upgrade running concurrently) is
// not re-read — the process keeps the manifest it started with,
// which is the safe direction for a running build.
type manifestCacheEntry struct {
	m     *manifest
	sigOK bool // a .sig file was present and verified
}

var (
	manifestCacheMu sync.Mutex
	manifestCache   = map[string]*manifestCacheEntry{}
)

// embeddedPublicKeys is the key-id → public-key map the manifest
// signature is verified against. One entry today. Rotation is NOT
// yet supported: the token side (MintToken, and the jars'
// TokenGate) validates against the single embeddedKeyID, and both
// generator scripts emit exactly one keypair — so a second const
// pair here alone would not make a rotation work. See
// docs/jar-security.md §1.
//
// publicKeysFunc is the indirection tests use to substitute test
// keys: in-package tests may replace it and must restore it with
// defer. Production code never touches it.
func embeddedPublicKeys() (map[string][]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(embeddedPublicKeyB64)
	if err != nil {
		return nil, fmt.Errorf("jar security: embedded manifest public key is not valid base64: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("jar security: embedded manifest public key is %d bytes, want %d", len(raw), ed25519.PublicKeySize)
	}
	return map[string][]byte{embeddedKeyID: raw}, nil
}

var publicKeysFunc = embeddedPublicKeys

// VerifyManifestSignature verifies a detached Ed25519 signature
// (base64) over the exact manifest bytes, using the embedded
// public-key map. The manifest's "key_id" selects the key; a
// manifest without one verifies against the single embedded key
// (backwards compatibility with unsigned-era manifests). A bad
// signature, an unknown key id, or malformed input is an error —
// never a silent pass.
func VerifyManifestSignature(manifestBytes []byte, sigB64 string) error {
	var m manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return fmt.Errorf("jar security: tools manifest is not valid JSON: %w", err)
	}
	return verifyManifestSignature(manifestBytes, m.KeyID, sigB64)
}

func verifyManifestSignature(manifestBytes []byte, keyID, sigB64 string) error {
	keys, err := publicKeysFunc()
	if err != nil {
		return err
	}
	var pub []byte
	if keyID == "" {
		if len(keys) != 1 {
			return errors.New("jar security: manifest carries no key_id but several keys are embedded — cannot choose one")
		}
		for _, k := range keys {
			pub = k
		}
	} else {
		var ok bool
		pub, ok = keys[keyID]
		if !ok {
			return fmt.Errorf("jar security: manifest key_id %q is not known to this binary", keyID)
		}
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil {
		return fmt.Errorf("jar security: manifest signature is not valid base64: %w", err)
	}
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("jar security: manifest signature is %d bytes, want %d", len(sig), ed25519.SignatureSize)
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), manifestBytes, sig) {
		return errors.New("jar security: tools manifest signature is INVALID — the manifest was tampered with or signed with another key")
	}
	return nil
}

// canonicalSpelling resolves p (already absolute) to its canonical
// spelling: every symlink in the path resolved. A path that cannot
// be resolved (missing, dangling link) keeps its absolute spelling,
// and the caller then fails exactly as before — canonicalization
// never turns a missing path into a different one.
func canonicalSpelling(p string) string {
	if canon, err := filepath.EvalSymlinks(p); err == nil {
		return canon
	}
	return p
}

// canonicalInstallRoot collapses spelling variants of one install
// root to a single path, so the manifest cache holds one entry per
// root. filepath.Abs alone leaves symlinked spellings distinct
// (D-P2-1 absolutized, but /tmp/link-root and /tmp/real-root are
// both absolute), so the same root loaded twice got two entries —
// and after a mid-process manifest replacement the two spellings
// could verify jars against different manifests. A root that
// cannot be resolved (missing, dangling link) falls back to the
// cleaned absolute path, and the manifest read below then fails
// with ErrNoManifest exactly as before.
func canonicalInstallRoot(installRoot string) string {
	abs, err := filepath.Abs(installRoot)
	if err != nil {
		return installRoot
	}
	return canonicalSpelling(abs)
}

// loadVerifiedManifest reads and signature-checks the manifest at
// installRoot, caching the verified result per process. It returns
// the manifest and whether a valid .sig was present. A missing
// manifest file yields ErrNoManifest; a present-but-bad signature
// yields an error (never proceed). A manifest with no .sig file
// is returned with sigOK=false and no error — the caller decides
// the policy (VerifyJar checks the jar hash against it anyway and
// reports ErrNoManifestSignature).
func loadVerifiedManifest(installRoot string) (*manifest, bool, error) {
	installRoot = canonicalInstallRoot(installRoot)
	manifestCacheMu.Lock()
	if e, ok := manifestCache[installRoot]; ok {
		manifestCacheMu.Unlock()
		return e.m, e.sigOK, nil
	}
	manifestCacheMu.Unlock()

	data, err := os.ReadFile(filepath.Join(installRoot, manifestFileName))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, ErrNoManifest
		}
		return nil, false, fmt.Errorf("jar security: cannot read tools manifest: %w", err)
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, false, fmt.Errorf("jar security: tools manifest is not valid JSON: %w", err)
	}
	if len(m.Files) == 0 {
		return nil, false, errors.New("jar security: tools manifest lists no files")
	}
	sigBytes, err := os.ReadFile(filepath.Join(installRoot, manifestSigFileName))
	if err != nil {
		if os.IsNotExist(err) {
			// No signature file: old release. Cache the
			// unsigned manifest — the hash check still runs.
			manifestCacheMu.Lock()
			manifestCache[installRoot] = &manifestCacheEntry{m: &m, sigOK: false}
			manifestCacheMu.Unlock()
			return &m, false, nil
		}
		return nil, false, fmt.Errorf("jar security: cannot read tools manifest signature: %w", err)
	}
	if err := verifyManifestSignature(data, m.KeyID, string(sigBytes)); err != nil {
		return nil, false, err
	}
	manifestCacheMu.Lock()
	manifestCache[installRoot] = &manifestCacheEntry{m: &m, sigOK: true}
	manifestCacheMu.Unlock()
	return &m, true, nil
}

// VerifyJar SHA-256-hashes the jar at jarPath and compares it to
// the signed tools manifest at installRoot.
//
// Policy (decided for this round, see docs/jar-security.md):
//   - Manifest present and signed, jar listed, hash matches → nil.
//   - Manifest present and signed, jar listed, hash MISMATCHES →
//     error naming the jar. The jar is never run.
//   - Manifest present, signature BAD → error, never proceed.
//   - Manifest present but its .sig ABSENT → the hash is still
//     checked; on a match VerifyJar returns
//     ErrNoManifestSignature (hash verified, signature missing)
//     so the caller can warn loudly and proceed — old releases
//     shipped no .sig, and the download itself was
//     checksum-verified by the upgrade flow.
//   - Manifest ABSENT, or jar NOT LISTED in it → ErrNoManifest /
//     ErrNoManifestEntry; the caller warns and proceeds (a
//     developer checkout or a CacheBox fallback jar has no signed
//     manifest entry; failing those would break every build that
//     predates manifest signing). An attacker who can delete the
//     manifest or plant a fallback jar is outside this design's
//     threat model, as the design doc states.
//
// jarPath must be absolute; it is mapped back to a manifest key
// (slash-separated, install-root-relative) via installRoot. A jar
// outside the install root is not manifest-covered and yields
// ErrNoManifestEntry. installRoot and jarPath are canonicalized
// first (Abs + EvalSymlinks, same rule as D-P2-38's manifest cache
// key): a relative root used to make filepath.Rel fail, so VerifyJar
// returned ErrNoManifestEntry and the caller warned-and-proceeded —
// the hash check never ran at all (D-P2-1). A root that cannot be
// resolved fails loudly instead of silently skipping verification.
//
// NEW-19 (decision): canonicalize the root the same way as D-P2-38
// — and the jar path too — rather than making the Rel mapping
// symlink-tolerant. The manifest cache key already uses the
// canonical root, so a tolerant Rel would leave two spellings of
// the root in play (one for the cache, one for containment), and
// the mismatch runs in BOTH directions: a symlinked root with a
// real-path jar fails, and a real-path root with a symlink-spelled
// jar fails the same way. Canonicalizing both sides fixes both
// directions with one rule, and it also closes a hole the tolerant
// form would keep: a jar inside the root that is itself a symlink
// to a file outside the root used to verify against the manifest
// entry for its inside path (Rel saw only the inside spelling),
// so an outside file whose bytes matched the manifest hash passed
// as an inside jar. After canonicalization its real path is
// outside the root and the containment check refuses it.
func VerifyJar(installRoot, jarPath string) error {
	if strings.TrimSpace(installRoot) == "" {
		return errors.New("jar security: install root is empty")
	}
	absRoot, err := filepath.Abs(installRoot)
	if err != nil {
		return fmt.Errorf("jar security: cannot resolve install root %s: %w", installRoot, err)
	}
	absRoot = canonicalSpelling(absRoot)
	abs, err := filepath.Abs(jarPath)
	if err != nil {
		return fmt.Errorf("jar security: cannot resolve jar path %s: %w", jarPath, err)
	}
	abs = canonicalSpelling(abs)
	m, sigOK, err := loadVerifiedManifest(absRoot)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absRoot, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%w: %s is outside the install root", ErrNoManifestEntry, jarPath)
	}
	key := filepath.ToSlash(rel)
	want, ok := m.Files[key]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNoManifestEntry, jarPath)
	}
	// Memo hit: this exact jar file (canonical path + size +
	// mtime) already produced a verdict against this exact
	// manifest entry (want + sigOK) in this process — return
	// the same verdict without re-hashing the whole jar. A
	// build resolves the same tool jars over and over (sync
	// check, warm check, fingerprint, each spawn), and without
	// the memo every resolve re-hashed tens of MB: a single
	// Xtend+R8 build hashed ~140 MB (Xtend jar x2, d8.jar x4+,
	// Kotlin jar x2-3), including on paths that never run the
	// jar. The residual hole is the one the daemon fingerprint
	// cache already accepts: content replaced with preserved
	// size+mtime is missed — but tool jars are replaced by
	// upgrade (new mtime), never edited in place, and the
	// verify-then-exec TOCTOU window already existed between
	// the hash and the spawn. Only deterministic verdicts are
	// memoized (match, mismatch, unsigned-match); a hash I/O
	// error is not, so a transient read failure (permissions
	// fixed mid-process, say) is retried on the next resolve
	// instead of sticking for the process. The stored verdict
	// is an outcome, not the error value, so the error is
	// rebuilt naming the jarPath spelling this caller passed.
	memoKey, memoizable := verifyMemoKeyFor(absRoot, abs, want, sigOK)
	if memoizable {
		verifyMemoMu.Lock()
		verdict, hit := verifyMemo[memoKey]
		verifyMemoMu.Unlock()
		if hit {
			return verdict.errorFor(jarPath, want)
		}
		// Persisted verdict from an earlier process (see
		// verify_disk_cache.go): same identity rule, so an
		// unchanged tool jar is never re-hashed build after
		// build. Seed the in-process memo too.
		if verdict, hit := verifyDiskLookup(absRoot, key, memoKey); hit {
			verifyMemoMu.Lock()
			verifyMemo[memoKey] = verdict
			verifyMemoMu.Unlock()
			return verdict.errorFor(jarPath, want)
		}
	}
	got, err := hashFileSHA256(abs)
	if err != nil {
		return fmt.Errorf("jar security: cannot hash %s: %w", jarPath, err)
	}
	if !strings.EqualFold(got, strings.TrimSpace(want)) {
		// The bundle manifests hash jar contents, not the
		// container bytes (see canonical.go): a jar the phone
		// setup rebuilt from the compressed payload has
		// different bytes but the same entries.
		if canonical, cerr := CanonicalFileHash(abs); cerr == nil &&
			strings.EqualFold(canonical, strings.TrimSpace(want)) {
			got = canonical
		}
	}
	var verdict verifyVerdict
	switch {
	case !strings.EqualFold(got, strings.TrimSpace(want)):
		verdict = verifyVerdict{kind: verifyHashMismatch, got: got}
	case !sigOK:
		verdict = verifyVerdict{kind: verifyUnsignedMatch}
	default:
		verdict = verifyVerdict{kind: verifyMatch}
	}
	if memoizable {
		verifyMemoMu.Lock()
		verifyMemo[memoKey] = verdict
		verifyMemoMu.Unlock()
		verifyDiskStore(absRoot, key, memoKey, verdict)
	}
	return verdict.errorFor(jarPath, want)
}

// verifyVerdictKind is one memoized VerifyJar outcome.
type verifyVerdictKind int

const (
	verifyMatch verifyVerdictKind = iota
	verifyUnsignedMatch
	verifyHashMismatch
)

// verifyVerdict is a memoized VerifyJar outcome; got carries
// the computed hash for the mismatch message.
type verifyVerdict struct {
	kind verifyVerdictKind
	got  string
}

// errorFor rebuilds the VerifyJar error for this verdict,
// naming the jarPath spelling the current caller passed (the
// memo key holds the canonical path, which may differ).
func (v verifyVerdict) errorFor(jarPath, want string) error {
	switch v.kind {
	case verifyHashMismatch:
		return fmt.Errorf("jar security: %s failed manifest hash check: manifest wants %s, file is %s — the jar was tampered with or replaced; refusing to run it", jarPath, strings.ToLower(want), v.got)
	case verifyUnsignedMatch:
		return fmt.Errorf("%w: %s", ErrNoManifestSignature, jarPath)
	default:
		return nil
	}
}

// verifyMemoKey identifies one memoized verdict: the canonical
// install root and jar path, the jar file's size + mtime (the
// fingerprint cache's identity rule), and the manifest entry
// the verdict was reached against (want + sigOK), so a verdict
// is never replayed against a different manifest expectation.
type verifyMemoKey struct {
	root       string
	jar        string
	size       int64
	mtimeNanos int64
	want       string
	sigOK      bool
}

var (
	verifyMemoMu sync.Mutex
	verifyMemo   = map[verifyMemoKey]verifyVerdict{}
)

// verifyMemoKeyFor builds the memo key for a jar, reporting
// false when the jar cannot be stat'ed as a regular file —
// then VerifyJar hashes (and errors) exactly as before the
// memo existed.
func verifyMemoKeyFor(absRoot, abs, want string, sigOK bool) (verifyMemoKey, bool) {
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return verifyMemoKey{}, false
	}
	return verifyMemoKey{
		root:       absRoot,
		jar:        abs,
		size:       info.Size(),
		mtimeNanos: info.ModTime().UnixNano(),
		want:       strings.ToLower(strings.TrimSpace(want)),
		sigOK:      sigOK,
	}, true
}

// jarHashCount counts whole-jar SHA-256 hashes VerifyJar has
// actually computed in this process. It exists so tests (and
// future debug output) can prove repeat resolves hit the memo
// instead of re-hashing; the atomic increment is negligible
// next to hashing a multi-MB jar.
var jarHashCount atomic.Int64

func hashFileSHA256(path string) (string, error) {
	jarHashCount.Add(1)
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// deobscuredHMACSecret XORs the embedded obscured secret back to
// plaintext. The caller must zero the returned bytes after use —
// MintToken does so with defer. The secret is obscured, not
// secret (see the package doc): this only defeats `strings`.
func deobscuredHMACSecret() ([]byte, error) {
	obscured, err := base64.StdEncoding.DecodeString(obscuredHMACSecretB64)
	if err != nil {
		return nil, fmt.Errorf("jar security: embedded HMAC secret is not valid base64: %w", err)
	}
	key := []byte(xorKeyConst)
	if len(key) == 0 {
		return nil, errors.New("jar security: XOR key is empty")
	}
	secret := make([]byte, len(obscured))
	for i, b := range obscured {
		secret[i] = b ^ key[i%len(key)]
	}
	return secret, nil
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// MintToken mints a fresh one-time token for one spawn of one jar:
//
//	v1.<kid>.<base64url(nonce 32B)>.<unix-exp>.<jar-id>.<base64url(HMAC-SHA256)>
//
// exp is now + 300s. The HMAC-SHA256 is over the domain-separated
// string "aixfy-v1|<kid>|<nonce-b64>|<exp>|<jar-id>" with the
// de-obscured secret; the plaintext secret bytes are zeroed after
// use. Mint a fresh token per spawn, never reuse one across
// spawns. Never log a minted token.
func MintToken(jarID string) (string, error) {
	secret, err := deobscuredHMACSecret()
	if err != nil {
		return "", err
	}
	defer zeroBytes(secret)
	return mintTokenWithSecret(jarID, embeddedKeyID, secret, time.Now())
}

func mintTokenWithSecret(jarID, kid string, secret []byte, now time.Time) (string, error) {
	if !validJarIDs[jarID] {
		return "", fmt.Errorf("jar security: unknown jar-id %q for token minting", jarID)
	}
	if kid == "" {
		return "", errors.New("jar security: embedded key id is empty")
	}
	if len(secret) == 0 {
		return "", errors.New("jar security: HMAC secret is empty")
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("jar security: cannot draw token nonce: %w", err)
	}
	nonceB64 := base64.RawURLEncoding.EncodeToString(nonce)
	exp := now.Add(tokenLifetime).Unix()
	expStr := strconv.FormatInt(exp, 10)
	mac := hmacSHA256(secret, "aixfy-v1|"+kid+"|"+nonceB64+"|"+expStr+"|"+jarID)
	return "v1." + kid + "." + nonceB64 + "." + expStr + "." + jarID + "." + base64.RawURLEncoding.EncodeToString(mac), nil
}

func hmacSHA256(secret []byte, msg string) []byte {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(msg))
	return mac.Sum(nil)
}

// VerifyToken is the Go mirror of the Java-side token validation
// (docs/jar-security.md §2): strict parse, known kid, jar-id
// matches the expected jar, expiry in the future and no more than
// tokenLifetime + tokenClockSkew ahead, HMAC recomputed and
// compared in constant time. The Java side is the enforcement
// point at runtime; this exists so the handshake is testable from
// Go and reusable if a Go-side check is ever needed. It never
// logs or returns the token itself.
func VerifyToken(token, wantJarID string) error {
	secret, err := deobscuredHMACSecret()
	if err != nil {
		return err
	}
	defer zeroBytes(secret)
	// NOTE: no publicKeysFunc() call here — token verification
	// uses only the HMAC secret. The embedded public keys are
	// validated by verifyManifestSignature, which runs before any
	// jar spawn (and therefore before any token is verified).
	return verifyTokenWithSecret(token, wantJarID, embeddedKeyID, secret, time.Now())
}

func verifyTokenWithSecret(token, wantJarID, kid string, secret []byte, now time.Time) error {
	parts := strings.Split(token, ".")
	if len(parts) != 6 || parts[0] != "v1" {
		return errors.New("jar security: malformed token")
	}
	tokKid, nonceB64, expStr, jarID, macB64 := parts[1], parts[2], parts[3], parts[4], parts[5]
	if tokKid == "" || tokKid != kid {
		return errors.New("jar security: token key id is unknown")
	}
	if jarID != wantJarID {
		return fmt.Errorf("jar security: token is bound to jar %q, not %q", jarID, wantJarID)
	}
	nonce, err := base64.RawURLEncoding.DecodeString(nonceB64)
	if err != nil || len(nonce) != 32 {
		return errors.New("jar security: token nonce is malformed")
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return errors.New("jar security: token expiry is malformed")
	}
	if exp <= now.Unix() {
		return errors.New("jar security: token has expired")
	}
	if exp-now.Unix() > int64((tokenLifetime+tokenClockSkew)/time.Second) {
		return errors.New("jar security: token expiry is too far in the future")
	}
	wantMAC := hmacSHA256(secret, "aixfy-v1|"+tokKid+"|"+nonceB64+"|"+expStr+"|"+jarID)
	gotMAC, err := base64.RawURLEncoding.DecodeString(macB64)
	if err != nil {
		return errors.New("jar security: token HMAC is malformed")
	}
	if subtle.ConstantTimeCompare(gotMAC, wantMAC) != 1 {
		return errors.New("jar security: token HMAC mismatch")
	}
	return nil
}

// TokenChildSetup prepares the channel a minted token travels on.
// On Linux the token goes over an anonymous pipe on extra FD 3:
// the returned read end belongs in the child's ExtraFiles (it
// becomes FD 3 there), and AIXFY_TOKEN_FD=3 tells the jar where
// to read it. The write end is written and closed inside this
// call — the child reads one line, so it never waits on EOF.
// On Windows and macOS FD inheritance for java/javac is not
// reliable, so the token travels in the environment instead
// (AIXFY_TOKEN) — the same token format, documented as the weaker
// path. The token is never a command-line argument or a -D
// property (both are visible via ps).
//
// The caller must run cleanup after the child has started (the
// ProcessRunner token method does this): it closes the parent's
// copy of the read end. Closing it before Start would break the
// child; never closing it leaks one fd per spawn.
//
// FP2-22: on Linux a pipe failure FAILS the spawn (non-nil err)
// instead of downgrading to an env-var token. The env channel is
// the documented weaker path for Windows/macOS, where FD
// inheritance is unreliable — but on Linux the pipe is the whole
// point of FD-3, and a silent downgrade would leave the token in
// the child's environment (readable via /proc/<pid>/environ)
// exactly when the machine is already under fd pressure.
func TokenChildSetup(token string) (extraFiles []*os.File, env []string, cleanup func(), err error) {
	noop := func() {}
	if runtime.GOOS != "linux" {
		return nil, []string{"AIXFY_TOKEN=" + token}, noop, nil
	}
	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		return nil, nil, noop, fmt.Errorf("jar security: cannot create the token pipe on Linux — refusing to downgrade to an env-var token: %w", pipeErr)
	}
	_, _ = w.Write([]byte(token + "\n"))
	_ = w.Close()
	return []*os.File{r}, []string{"AIXFY_TOKEN_FD=3"}, func() { _ = r.Close() }, nil
}
