# testdata/real-key — manifest signed with the REAL Ed25519 key

R-06 (2026-12-02): CI never verified the real embedded public key
against the real signing key — the release dry-run signs with
throwaway keys and every unit test swaps in test keys. This fixture
closes that gap: `TestVerifyJarRealEmbeddedKey` verifies it against
the embedded key in `pkg/jarsecurity/keys.go` with no test-key swap,
so in CI (where keys.go is generated from the repo secrets) the test
fails if the secret and the signing key ever disagree.

Contents:

- `.aixfy-tools-manifest.json` — `{"version": "fixture", "key_id":
  "k1", "files": {"tools/fixture.jar": "<sha256>"}}`.
- `.aixfy-tools-manifest.json.sig` — base64 Ed25519 signature over
  the exact manifest bytes, made with the real private key.
- `tools/fixture.jar` — 27 bytes of fixed text; only its hash
  matters (VerifyJar hashes it, never executes it).

The `.sig` is public-safe — a signature reveals nothing about the
private key — but the fixture is only valid while the real keypair
is `k1`. After a key rotation, regenerate it (below); until then,
NEVER re-sign it with a throwaway key to "fix" a failure — a
failure means the embedded key and the signing key disagree, and
that is exactly what the test exists to catch.

Regenerate (on the build machine holding the keys, never in CI):

```sh
# 1. Edit the manifest if the fixture jar changed, keeping key_id "k1".
# 2. Sign it:
source scripts/jar-security-keys.sh
jarsec_sign_manifest pkg/jarsecurity/testdata/real-key/.aixfy-tools-manifest.json
jarsec_verify_manifest pkg/jarsecurity/testdata/real-key/.aixfy-tools-manifest.json
# 3. Run the test:
go test ./pkg/jarsecurity/ -run TestVerifyJarRealEmbeddedKey -v
```
