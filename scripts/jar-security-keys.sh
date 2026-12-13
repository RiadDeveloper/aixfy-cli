#!/bin/bash
# Jar-security key plumbing for aixfy-cli-go.
#
# The signing keys live OUTSIDE the repo, in a protected directory on the
# build machine (0700, files 0600). They are NEVER committed, and this
# script is the only place that knows where they are. Back the directory
# up encrypted offline in at least two places (same rule as the Android
# release keystore): losing them means new jars can never be signed with
# the same identity, and already-shipped binaries will reject jars
# signed with a replacement key unless they also pin the new key.
#
# Contents of the keys directory (created once, by hand):
#   ed25519-private.pem / ed25519-public.pem  — manifest signing keypair
#   hmac-secret.b64 / hmac-kid                — per-spawn token secret + key id
#
# The jarsigner keystore does NOT live here. It lives in the repo at
# signing/jar-sign-keystore/aixfy-signing.p12 (RSA 3072, alias aixfy),
# with its password in signing/jar-sign-keystore/keystore-pass — both
# gitignored, NEVER committed (see that directory's README.md). The
# password is read from the file, never hardcoded in a script.
#
# Override the location with AIXFY_KEY_DIR. Never print a secret value:
# the hmac-secret helper below is only ever piped into a generated file
# by a build script, never echoed to a log.
set -euo pipefail

KEY_DIR="${AIXFY_KEY_DIR:-$HOME/.config/aixfy/jar-security}"

# Jarsigner keystore (separate from KEY_DIR above): resolved from this
# script's own location, so it works wherever the repo is checked out.
# Override with AIXFY_JARSIGNER_KEYSTORE / AIXFY_JARSIGNER_PASSFILE.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(dirname "$SCRIPT_DIR")"
JARSIGN_KEYSTORE="${AIXFY_JARSIGNER_KEYSTORE:-$REPO_ROOT/signing/jar-sign-keystore/aixfy-signing.p12}"
JARSIGN_PASSFILE="${AIXFY_JARSIGNER_PASSFILE:-$REPO_ROOT/signing/jar-sign-keystore/keystore-pass}"

# XOR_KEY is an OBFUSCATION constant, not a secret: it only defeats
# `strings` on the shipped binaries/jars. Anyone who reads this repo
# knows it. The real secret is the HMAC secret itself, which never
# lives in the repo. Keep this value stable — changing it changes
# every generated embed file.
XOR_KEY="aixfy-v1-token-key"

jarsec_check_keys() {
  local missing=0
  for f in ed25519-private.pem ed25519-public.pem hmac-secret.b64 hmac-kid; do
    if [ ! -f "$KEY_DIR/$f" ]; then
      echo "jar-security: missing key file: $KEY_DIR/$f" >&2
      missing=1
    fi
  done
  for f in "$JARSIGN_KEYSTORE" "$JARSIGN_PASSFILE"; do
    if [ ! -f "$f" ]; then
      echo "jar-security: missing key file: $f" >&2
      missing=1
    fi
  done
  if [ "$missing" -eq 1 ]; then
    echo "jar-security: refusing to build without the signing keys (see docs/jar-security.md)" >&2
    return 1
  fi
}

# Manifest-only key check (C8R2-02): manifest signing
# (jarsec_sign_manifest) uses only the Ed25519 private key and
# verification (jarsec_verify_manifest) only the Ed25519 public
# key — the jarsigner keystore and the HMAC files are never
# touched by the manifest path. The manifest-generation gate
# (package.sh, scripts/regenerate-tools-manifest.sh) must use THIS
# check, not the full jarsec_check_keys above: on a machine with
# the Ed25519 keys but no keystore (a fresh clone — the keystore
# is gitignored and hand-copied separately from the keys) the full
# check refuses a step that would have succeeded. Keep the full
# check where jars are actually signed (jarsec_sign_jar,
# jarsec_generate_token_secret, jarsec_mint_token, and the
# rebuild-*.sh callers).
jarsec_check_manifest_keys() {
  local missing=0
  for f in ed25519-private.pem ed25519-public.pem; do
    if [ ! -f "$KEY_DIR/$f" ]; then
      echo "jar-security: missing key file: $KEY_DIR/$f" >&2
      missing=1
    fi
  done
  if [ "$missing" -eq 1 ]; then
    echo "jar-security: refusing to build without the signing keys (see docs/jar-security.md)" >&2
    return 1
  fi
}

# Release-manifest key check (C8R3-01): the release flow writes
# and signs the tools manifest (and the Android bundle manifest)
# but never signs a jar, so it needs the Ed25519 keypair plus the
# hmac-kid the manifest writer stamps as key_id — and nothing
# else. The plain manifest-only check above is NOT enough here:
# it omits hmac-kid, so jarsec_kid would fail at the writer
# instead. The full jarsec_check_keys is wrong here too: it also
# demands hmac-secret.b64 and the jarsigner keystore + passfile,
# three files the release flow never touches, so a machine with
# the Ed25519 keys + hmac-kid but no keystore could not release
# at all. scripts/release.sh gates on THIS check. Keep the full
# check where jars are actually signed (rebuild-*.sh,
# gen-jarsecurity-embed.sh).
jarsec_check_release_manifest_keys() {
  local missing=0
  for f in ed25519-private.pem ed25519-public.pem hmac-kid; do
    if [ ! -f "$KEY_DIR/$f" ]; then
      echo "jar-security: missing key file: $KEY_DIR/$f" >&2
      missing=1
    fi
  done
  if [ "$missing" -eq 1 ]; then
    echo "jar-security: refusing to build without the signing keys (see docs/jar-security.md)" >&2
    return 1
  fi
  # C8R4-01: the release manifest writer stamps the kid verbatim
  # into JSON ("key_id": "<kid>"), so a kid with a quote, a
  # backslash or a newline passes the existence-only check above
  # and ships a signed-but-unparseable manifest — signed over the
  # raw bytes, so sign/verify still pass, and the smoke test never
  # parses the key_id line. Reject unsafe kids here, with the same
  # charset guard jarsec_generate_token_secret / jarsec_mint_token
  # use ([A-Za-z0-9_.-]) — this gate already runs before either
  # writer, so both manifests are covered. An EMPTY kid stays
  # allowed: the Go verifier treats it as "verify against the
  # single embedded key", so it is not unsafe, only unusual.
  local kid
  kid="$(jarsec_kid)" || return 1
  case "$kid" in
    *[!A-Za-z0-9_.-]*)
      echo "jar-security: unsafe hmac-kid in $KEY_DIR/hmac-kid — use only letters, digits, '.', '_' and '-' (a quote, backslash or newline would ship an unparseable manifest)" >&2
      return 1
      ;;
  esac
}

# Raw Ed25519 public key (32 bytes), base64, no newlines.
# Ed25519 SPKI DER is 44 bytes: a 12-byte prefix + the 32-byte key.
# base64 via openssl, not the base64(1) tool: macOS base64 has no -w flag
# (and its -d differs), while openssl is already required by this file.
jarsec_pubkey_b64() {
  openssl pkey -in "$KEY_DIR/ed25519-private.pem" -pubout -outform DER 2>/dev/null \
    | tail -c 32 | openssl base64 -A
}

jarsec_kid() {
  cat "$KEY_DIR/hmac-kid"
}

# HMAC secret, base64, no newlines. NEVER echo the output to a log:
# pipe it straight into the generator that needs it.
jarsec_hmac_secret_b64() {
  tr -d '\n' < "$KEY_DIR/hmac-secret.b64"
}

# XOR-obscure the HMAC secret (base64 in, base64 out) with XOR_KEY.
# The Go generator and the jar rebuild scripts both use this so the
# two sides agree on the obscured form.
jarsec_hmac_secret_obscured_b64() {
  jarsec_hmac_secret_b64 | python3 -c "
import sys, base64
key = b'$XOR_KEY'
raw = base64.b64decode(sys.stdin.read())
out = bytes(b ^ key[i % len(key)] for i, b in enumerate(raw))
sys.stdout.write(base64.b64encode(out).decode())
"
}

# Generate the per-project TokenSecret.kt carrying the XOR-obscured
# HMAC secret + key id (docs/jar-security.md §2). The file is
# gitignored and regenerated on every jar rebuild, so a stale secret
# can never survive a key change; a missing key file fails loudly
# here, never silently. NEVER print the secret: the obscured value
# is only ever written to the output file, never echoed.
#   jarsec_generate_token_secret <kotlin-package> <output-file>
jarsec_generate_token_secret() {
  local pkg="$1" out="$2"
  [ -n "$pkg" ] && [ -n "$out" ] || { echo "jarsec_generate_token_secret: package and output file required" >&2; return 1; }
  jarsec_check_keys || return 1
  local kid obscured
  kid="$(jarsec_kid)" || return 1
  obscured="$(jarsec_hmac_secret_obscured_b64)" || return 1
  case "$kid" in ''|*[!A-Za-z0-9_.-]*) echo "jarsec_generate_token_secret: unsafe kid" >&2; return 1;; esac
  case "$obscured" in ''|*[!A-Za-z0-9+/=]*) echo "jarsec_generate_token_secret: bad obscured secret" >&2; return 1;; esac
  mkdir -p "$(dirname "$out")"
  {
    printf '%s\n' '// GENERATED by scripts/jar-security-keys.sh (jarsec_generate_token_secret).'
    printf '%s\n' '// Do not edit and do not commit: it carries the XOR-obscured HMAC'
    printf '%s\n' '// secret (docs/jar-security.md). Regenerated on every jar rebuild;'
    printf '%s\n' '// the build fails loudly when the key material is missing.'
    printf 'package %s\n\n' "$pkg"
    printf '%s\n' 'internal object TokenSecret {'
    printf '%s\n' '    /** Key id of the HMAC secret (rotation: a new kid means new jars). */'
    printf '    const val KID = "%s"\n' "$kid"
    printf '%s\n' '    /** HMAC secret, XOR-obscured with the public XOR key, base64. */'
    printf '    const val OBSCURED_B64 = "%s"\n' "$obscured"
    printf '%s\n' '}'
  } > "$out"
}

# Mint a one-time token for a smoke check or a manual jar run
# (docs/jar-security.md §2). The token is printed to stdout ONLY
# so the caller can capture it into a variable — never echo it to
# a log. Same format and HMAC as the Go minter (pkg/jarsecurity):
# v1.<kid>.<base64url(nonce 32B)>.<unix-exp>.<jar-id>.<base64url(HMAC)>.
#   jarsec_mint_token <jar-id>
jarsec_mint_token() {
  local jar_id="$1"
  case "$jar_id" in
    processor|desugar|relocator|gradle-package|kotlin-driver|xtend-driver|javac-daemon|d8-daemon|r8-daemon) ;;
    *) echo "jarsec_mint_token: unknown jar-id '$jar_id'" >&2; return 1 ;;
  esac
  jarsec_check_keys || return 1
  local kid
  kid="$(jarsec_kid)" || return 1
  case "$kid" in ''|*[!A-Za-z0-9_.-]*) echo "jarsec_mint_token: unsafe kid" >&2; return 1;; esac
  jarsec_hmac_secret_b64 | python3 -c "
import sys, base64, hashlib, hmac, os, time
kid = '$kid'
jar_id = '$jar_id'
secret = base64.b64decode(sys.stdin.read())
nonce = os.urandom(32)
nonce_b64 = base64.urlsafe_b64encode(nonce).rstrip(b'=').decode()
exp = int(time.time()) + 300
msg = 'aixfy-v1|' + kid + '|' + nonce_b64 + '|' + str(exp) + '|' + jar_id
mac = hmac.new(secret, msg.encode(), hashlib.sha256).digest()
mac_b64 = base64.urlsafe_b64encode(mac).rstrip(b'=').decode()
print('v1.' + kid + '.' + nonce_b64 + '.' + str(exp) + '.' + jar_id + '.' + mac_b64)
"
}

# Sign a manifest file with the Ed25519 private key.
# Writes <manifest>.sig (base64, one line) next to it.
jarsec_sign_manifest() {
  local manifest="$1"
  [ -f "$manifest" ] || { echo "jar-security: no such manifest: $manifest" >&2; return 1; }
  # Sign to a temp file first, and check both the signer and the
  # output. The pipeline's status is base64's unless the caller's
  # shell has pipefail set, so a failing signer used to leave an
  # empty .sig behind that still printed "signed ...". The subshell
  # sets pipefail for the pipeline itself, and the non-empty check
  # catches a signer that exits 0 with no output. The .sig only
  # appears by rename once it is known good.
  local tmp_sig
  tmp_sig="$(mktemp "${manifest}.sig.tmp.XXXXXX")" || return 1
  if ! (set -o pipefail; openssl pkeyutl -sign -inkey "$KEY_DIR/ed25519-private.pem" -rawin \
      -in "$manifest" 2>/dev/null | openssl base64 -A > "$tmp_sig"); then
    rm -f "$tmp_sig"
    echo "jar-security: failed to sign $manifest" >&2
    return 1
  fi
  if [ ! -s "$tmp_sig" ]; then
    rm -f "$tmp_sig"
    echo "jar-security: signer produced an empty signature for $manifest" >&2
    return 1
  fi
  mv "$tmp_sig" "$manifest.sig"
  echo "signed $manifest -> $manifest.sig"
}

# Verify a manifest signature (CI gate).
jarsec_verify_manifest() {
  local manifest="$1"
  [ -f "$manifest.sig" ] || { echo "jar-security: no signature file: $manifest.sig" >&2; return 1; }
  local sig_tmp
  sig_tmp="$(mktemp)"
  # C8-01: both commands below used to run bare with the failure
  # captured afterwards (`local rc=$?`), which is dead code under
  # `set -e` — a failing simple command exits the shell immediately,
  # so the INVALID message never printed and the temp file leaked.
  # Each failure is now a tested context that prints the diagnosis
  # and cleans up before returning.
  if ! openssl base64 -d -A -in "$manifest.sig" -out "$sig_tmp" 2>/dev/null; then
    rm -f "$sig_tmp"
    echo "jar-security: manifest signature INVALID: $manifest" >&2
    return 1
  fi
  if ! openssl pkeyutl -verify -pubin -inkey "$KEY_DIR/ed25519-public.pem" -rawin \
      -in "$manifest" -sigfile "$sig_tmp" >/dev/null 2>&1; then
    rm -f "$sig_tmp"
    echo "jar-security: manifest signature INVALID: $manifest" >&2
    return 1
  fi
  rm -f "$sig_tmp"
  echo "manifest signature OK: $manifest"
}

# jarsigner binary (JDK 17 in this environment; JAVA_HOME or PATH).
jarsec_jarsigner() {
  if [ -x "${JAVA_HOME:-}/bin/jarsigner" ]; then
    echo "${JAVA_HOME}/bin/jarsigner"
  elif command -v jarsigner >/dev/null 2>&1; then
    command -v jarsigner
  else
    echo "jar-security: jarsigner not found (need a JDK)" >&2
    return 1
  fi
}

# Sign a final jar (shade first, sign last — shading breaks signatures).
# Tries the TSA first (two URLs); when both are unreachable — e.g. an
# offline sandbox where Java TCP is blocked — signs WITHOUT a
# timestamp and says so LOUDLY (never a silent skip). A timestamp
# only proves WHEN the signature was made; without one the
# signature is still valid, but only until the certificate expires
# (2051-11-18 for the Aixfy cert). A TSA timestamp would NOT make
# plain `jarsigner -verify -strict` pass for this self-signed cert
# — see jarsec_verify_jar: the strict failure is the untrusted
# chain, not the timestamp.
jarsec_sign_jar() {
  local jar="$1"
  [ -f "$jar" ] || { echo "jar-security: no such jar: $jar" >&2; return 1; }
  local signer signed_tmp
  signer="$(jarsec_jarsigner)" || return 1
  signed_tmp="${jar}.signed"
  local tsa
  for tsa in http://timestamp.digicert.com http://timestamp.sectigo.com; do
    if "$signer" -keystore "$JARSIGN_KEYSTORE" \
        -storepass:file "$JARSIGN_PASSFILE" \
        -tsa "$tsa" -digestalg SHA-256 -sigalg SHA256withRSA \
        -signedjar "$signed_tmp" "$jar" aixfy >/dev/null 2>&1; then
      mv "$signed_tmp" "$jar"
      echo "signed $jar (tsa $tsa)"
      return 0
    fi
    echo "jar-security: TSA $tsa failed, retrying with the next one" >&2
    rm -f "$signed_tmp"
  done
  echo "jar-security: WARNING: all TSA requests failed — signing $jar WITHOUT a timestamp (offline sandbox?)." >&2
  echo "jar-security: WARNING: an untimestamped signature is valid only until the certificate expires (2051-11-18)." >&2
  if "$signer" -keystore "$JARSIGN_KEYSTORE" \
      -storepass:file "$JARSIGN_PASSFILE" \
      -digestalg SHA-256 -sigalg SHA256withRSA \
      -signedjar "$signed_tmp" "$jar" aixfy >/dev/null 2>&1; then
    mv "$signed_tmp" "$jar"
    echo "signed $jar (NO TSA timestamp — valid until cert expiry 2051-11-18)"
    return 0
  fi
  rm -f "$signed_tmp"
  echo "jar-security: signing failed even without a TSA — refusing to ship an unsigned jar: $jar" >&2
  return 1
}

# CI gate: strict jarsigner verification against the PINNED cert.
# The Aixfy cert is self-signed, so plain `jarsigner -verify
# -strict` (default trust store) always fails with a PKIX chain
# error ("jar verified, with signer errors", exit 4) — a TSA
# timestamp would not change that, because the failure is the
# untrusted chain, not the timestamp. The keystore holding the
# signing cert is the trust anchor here: -verify -strict
# -keystore <p12> checks the jar's signature chain against the
# pinned cert. That is the honest check for a self-signed signer
# cert, and it is what the release flow relies on. Do NOT weaken
# this to plain -verify (which skips chain validation entirely).
jarsec_verify_jar() {
  local jar="$1"
  local signer
  signer="$(jarsec_jarsigner)" || return 1
  "$signer" -verify -strict -keystore "$JARSIGN_KEYSTORE" \
    -storepass:file "$JARSIGN_PASSFILE" "$jar" >/dev/null 2>&1 || {
    echo "jar-security: jarsigner -verify -strict (pinned cert) FAILED: $jar" >&2
    return 1
  }
  echo "jarsigner OK: $jar"
}

# Print the jarsigner public cert fingerprint (SHA-256) for reference.
# The Go tool pins the Ed25519 manifest key, not this cert; this is
# only for a human checking which key signed a jar. The cert is
# exported from the keystore (it is public — the same cert is inside
# every signed jar), never stored as a separate file.
jarsec_cert_fingerprint() {
  local keytool_bin
  if [ -x "${JAVA_HOME:-}/bin/keytool" ]; then
    keytool_bin="${JAVA_HOME}/bin/keytool"
  elif command -v keytool >/dev/null 2>&1; then
    keytool_bin="$(command -v keytool)"
  else
    echo "jar-security: keytool not found (need a JDK)" >&2
    return 1
  fi
  "$keytool_bin" -exportcert -alias aixfy -keystore "$JARSIGN_KEYSTORE" \
    -storepass:file "$JARSIGN_PASSFILE" -rfc 2>/dev/null \
    | openssl x509 -noout -fingerprint -sha256 2>/dev/null
}
