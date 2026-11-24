// Package jarsecurity is the Go side of the jar-security design
// (docs/jar-security.md): signed tools-manifest verification and the
// per-spawn token handshake for the tool's own jars.
//
// It depends on the standard library only, so the manifest check and
// the token minting never pull in a third-party library and never
// change the tool's dependency set.
//
// Key material lives in the generated file keys.go (see
// scripts/gen-jarsecurity-embed.sh, run via `go generate`): the
// Ed25519 manifest public key, the key id, and the XOR-obscured
// HMAC token secret. keys.go is gitignored and never committed; a
// build without it fails at compile time — that is the loud
// failure, never a silent bypass or a committed test key.
//
// Threat model (from the design doc): this stops casual reuse of a
// copied jar and makes tampering detectable. It is not DRM — a
// determined attacker with the binary and the jars can extract the
// obscured secret and patch a jar-side check out. Never describe
// it as unbreakable.
package jarsecurity

//go:generate ../../scripts/gen-jarsecurity-embed.sh
