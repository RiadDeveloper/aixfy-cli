# Jar signing keystore

This directory holds the jarsigner keystore that signs Aixfy's own
jars (processor, desugar, relocator, Gradle launcher, Kotlin driver,
Xtend driver). The `.p12` file and the password file next to it are
**NEVER committed** — they are gitignored. Only this README is
committed. A committed key lives in git history forever, and this
repo family has been public before, so the keystore must never go
to GitHub. The safe copy is an encrypted offline backup in at
least two places (same rule as the Android release keystore).

## The keystore

- **File:** `aixfy-signing.p12` (PKCS12)
- **Alias:** `aixfy`
- **Algorithm:** RSA 3072, signature algorithm `SHA256withRSA`
- **Subject:** `CN=Aixfy, O=Riad Developer, C=BD`
- **Validity:** 2026-11-24 to 2051-11-18 (25 years)
- **SHA-256 fingerprint:**
  `8E:C6:DD:65:DF:6E:8D:80:58:6D:38:91:AC:1B:2C:C7:48:00:02:DD:00:14:65:9A:27:A6:F0:79:3E:E7:0A:16`
- **Default password:** `Android` (storepass and keypass — the same
  word for both). The password is read from the `keystore-pass`
  file next to the keystore, never hardcoded in a script.

## How jars are signed

`scripts/jar-security-keys.sh` (`jarsec_sign_jar`) signs each jar
with `jarsigner`, after shading and obfuscation (shade first, sign
last — shading breaks signatures):

```
jarsigner -keystore signing/jar-sign-keystore/aixfy-signing.p12 \
  -storepass:file signing/jar-sign-keystore/keystore-pass \
  -digestalg SHA-256 -sigalg SHA256withRSA \
  -signedjar <out.jar> <in.jar> aixfy
```

No TSA timestamp: the scripts try a TSA first (two URLs), and when
both are unreachable — an offline sandbox blocks Java TCP — they
sign WITHOUT a timestamp and say so loudly, never silently. An
untimestamped signature is still valid, but only until the
certificate expires (2051-11-18).

## How to verify

Plain `jarsigner -verify` passes. Plain `jarsigner -verify -strict`
does NOT pass — the cert is self-signed, so the default trust
store rejects the chain (PKIX error, exit 4); a TSA timestamp
would not fix that. Verify against the pinned cert instead, using
the keystore itself as the trust anchor (this is what
`jarsec_verify_jar` does):

```
jarsigner -verify -strict \
  -keystore signing/jar-sign-keystore/aixfy-signing.p12 \
  -storepass:file signing/jar-sign-keystore/keystore-pass \
  <jar>
```

The signer cert inside the jar must have the fingerprint above.
Check it with:

```
keytool -printcert -jarfile <jar>
```

## Renewal

Before 2051-11-18, create a new certificate and re-sign new
builds with it. Old signed jars cannot be re-signed with a new
cert — a new cert means new signatures on freshly built jars.
Keep the new keystore in this same directory (same file name),
update the fingerprint in this README and in
`docs/jar-security.md`, and re-sign all six own jars.
