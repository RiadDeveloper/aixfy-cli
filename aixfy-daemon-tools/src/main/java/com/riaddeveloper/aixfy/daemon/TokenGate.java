// TokenGate — the per-spawn token gate for the daemon-tools jar
// (docs/jar-security.md §2). Java mirror of the Kotlin TokenGate
// in aixfy-xtend-compiler (same format, same HMAC, same expiry
// rules), validating the one-time token the aixfy CLI mints for
// each spawn and each daemon request.
//
// Token format: v1.<kid>.<base64url(nonce 32B)>.<unix-exp>.<jar-id>
//   .<base64url(HMAC-SHA256)>; HMAC over
//   "aixfy-v1|<kid>|<nonce-b64>|<exp>|<jar-id>". Expiry is now +
//   300 s; a token is refused when exp <= now or exp > now + 360 s
//   (the 60 s is clock skew — the same rule as the Go verifier in
//   pkg/jarsecurity). Comparison is constant-time
//   (MessageDigest.isEqual). The token is never logged.
//
// Channel: one line from the FD named by AIXFY_TOKEN_FD (3 on
// Linux — the Go side passes an anonymous pipe there); else the
// AIXFY_TOKEN env var (Windows/macOS); else the "aixfy.token"
// system property. Channels are tried in that order and a
// candidate that fails validation falls through to the next one
// (FD 3 may be open to unrelated data in some environments);
// acceptance always requires a fully valid token. The system
// property is NOT a trust flag: the property only carries the
// token VALUE, and it is fully validated here (HMAC, expiry,
// jar-id) exactly like a token from FD/env. This jar has no
// in-JVM token consumer, so a token validated from FD or env is
// forgotten here, never left in the property. A consumer that
// validated FROM the property clears it, so it is single-use
// inside the JVM. The raw bytes are zeroed after use.
//
// This jar accepts three jar-ids — "javac-daemon", "d8-daemon"
// and "r8-daemon" — because it ships all three daemon mains in
// one jar: a token minted for one daemon cannot drive another,
// and none of the ids is accepted by any other jar.
// (The processor is the exception elsewhere: it also accepts
// "kotlin-driver", because it runs under kapt inside the aixfyc
// JVM on that JVM's token.)
//
// Kept READABLE in source on purpose: only the shipped jar is
// obfuscated.
package com.riaddeveloper.aixfy.daemon;

import java.io.ByteArrayOutputStream;
import java.io.FileInputStream;
import java.security.MessageDigest;
import java.util.Arrays;
import java.util.Base64;
import java.util.HashSet;
import java.util.Set;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;

final class TokenGate {
    private static final String TOKEN_FD_ENV = "AIXFY_TOKEN_FD";
    private static final String TOKEN_ENV = "AIXFY_TOKEN";
    private static final String TOKEN_PROP = "aixfy.token";
    private static final int DEFAULT_FD = 3;
    private static final long LIFETIME_SECS = 300L;
    private static final long SKEW_SECS = 60L;
    private static final int NONCE_BYTES = 32;
    // XOR obfuscation constant — NOT a secret (docs/jar-security.md).
    // It only defeats `strings`; the real secret never lives in the repo.
    private static final String XOR_KEY = "aixfy-v1-token-key";

    /** Generic refusal: never includes the token. */
    private static final String REFUSAL =
        "aixfy: refusing to run — this jar only runs under the aixfy CLI (no valid token)";

    private static final Set<String> ACCEPTED_JAR_IDS = new HashSet<>(Arrays.asList(
        "javac-daemon", "d8-daemon", "r8-daemon"));

    private enum Source { FD, ENV, PROP }

    /** Validates a token string without consuming any channel or touching the system property. Used by the daemons to check the per-request token the client mints for each compile. A validated token is checked here and forgotten. */
    static boolean isValidToken(String text) {
        try {
            validate(text);
            return true;
        } catch (IllegalStateException e) {
            return false;
        }
    }

    /**
     * Mints a fresh one-time token for jarId — the same format
     * and HMAC as the Go minter (pkg/jarsecurity): v1.<kid>.
     * <base64url(nonce 32B)>.<unix-exp>.<jar-id>.<base64url(HMAC)>.
     * Used by the javac daemon to hand the in-process annotation
     * processor its own token (see AixfyJavacDaemon): the daemon
     * holds the same secret this gate validates with, so minting
     * here is the same trust as the CLI minting. Never log a
     * minted token.
     */
    static String mintToken(String jarId) {
        byte[] nonce = new byte[NONCE_BYTES];
        new java.security.SecureRandom().nextBytes(nonce);
        String nonceB64 = Base64.getUrlEncoder().withoutPadding().encodeToString(nonce);
        long exp = System.currentTimeMillis() / 1000 + LIFETIME_SECS;
        String expStr = Long.toString(exp);
        String msg = "aixfy-v1|" + TokenSecret.KID + "|" + nonceB64 + "|" + expStr + "|" + jarId;
        byte[] secret = deobscuredSecret();
        byte[] mac;
        try {
            mac = hmacSha256(secret, msg);
        } finally {
            Arrays.fill(secret, (byte) 0);
        }
        String macB64 = Base64.getUrlEncoder().withoutPadding().encodeToString(mac);
        return "v1." + TokenSecret.KID + "." + nonceB64 + "." + expStr + "." + jarId + "." + macB64;
    }

    /** Validates the per-spawn token, or throws. Call first thing. */
    static void requireValidToken() {
        // Try each channel in order; a candidate that fails
        // validation falls through to the next channel. That
        // matters because FD 3 may be open to unrelated data in
        // some environments (a present-but-invalid candidate must
        // not mask a valid token on another channel). Acceptance
        // always requires a fully valid token, so falling through
        // is sound: a forged value fails the HMAC everywhere.
        for (Candidate c : readCandidates()) {
            String text = new String(c.raw, java.nio.charset.StandardCharsets.UTF_8).trim();
            Arrays.fill(c.raw, (byte) 0);
            boolean ok;
            try {
                validate(text);
                ok = true;
            } catch (IllegalStateException e) {
                ok = false;
            }
            if (ok) {
                // This jar has no in-JVM token consumer, so a
                // token validated from FD or env is forgotten,
                // never left in the property. One validated FROM
                // the property is still cleared, so it stays
                // single-use inside the JVM.
                if (c.source == Source.PROP) System.clearProperty(TOKEN_PROP);
                return;
            }
        }
        throw new IllegalStateException(REFUSAL);
    }

    private static final class Candidate {
        final byte[] raw;
        final Source source;
        Candidate(byte[] raw, Source source) { this.raw = raw; this.source = source; }
    }

    private static java.util.List<Candidate> readCandidates() {
        java.util.List<Candidate> out = new java.util.ArrayList<>();
        // FD first (Linux primary channel). The FD number comes
        // from AIXFY_TOKEN_FD (the Go side sets it to 3); default 3.
        int fd = DEFAULT_FD;
        try {
            String v = System.getenv(TOKEN_FD_ENV);
            if (v != null) fd = Integer.parseInt(v);
        } catch (NumberFormatException e) {
            // keep default
        }
        try (FileInputStream input = new FileInputStream("/proc/self/fd/" + fd)) {
            byte[] line = readLineBytes(input);
            if (line != null && line.length > 0) out.add(new Candidate(line, Source.FD));
        } catch (Exception e) {
            // No such FD (not Linux, or no pipe) — fall through.
        }
        String env = System.getenv(TOKEN_ENV);
        if (env != null && !env.isBlank()) {
            out.add(new Candidate(env.trim().getBytes(java.nio.charset.StandardCharsets.UTF_8), Source.ENV));
        }
        String prop = System.getProperty(TOKEN_PROP);
        if (prop != null && !prop.isBlank()) {
            out.add(new Candidate(prop.trim().getBytes(java.nio.charset.StandardCharsets.UTF_8), Source.PROP));
        }
        return out;
    }

    /**
     * Reads one line (up to '\n' or EOF); null when EOF with no
     * bytes. Capped at 4 KB: a token is ~112 chars, so a longer
     * "line" is unrelated data on the FD, and the cap keeps a
     * garbage FD from being read unboundedly.
     */
    private static byte[] readLineBytes(FileInputStream input) throws java.io.IOException {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        while (out.size() < 4096) {
            int b = input.read();
            if (b == -1 || b == '\n') break;
            out.write(b);
        }
        byte[] bytes = out.toByteArray();
        return bytes.length == 0 ? null : bytes;
    }

    private static void validate(String text) {
        String[] parts = text.split("\\.", -1);
        if (parts.length != 6 || !"v1".equals(parts[0])) throw new IllegalStateException(REFUSAL);
        String kid = parts[1];
        String nonceB64 = parts[2];
        String expStr = parts[3];
        String jarId = parts[4];
        String macB64 = parts[5];
        if (!TokenSecret.KID.equals(kid)) throw new IllegalStateException(REFUSAL);
        if (!ACCEPTED_JAR_IDS.contains(jarId)) throw new IllegalStateException(REFUSAL);
        byte[] nonce = b64UrlDecode(nonceB64);
        if (nonce == null || nonce.length != NONCE_BYTES) throw new IllegalStateException(REFUSAL);
        long exp;
        try {
            exp = Long.parseLong(expStr);
        } catch (NumberFormatException e) {
            throw new IllegalStateException(REFUSAL);
        }
        long now = System.currentTimeMillis() / 1000;
        if (exp <= now || exp - now > LIFETIME_SECS + SKEW_SECS) throw new IllegalStateException(REFUSAL);
        byte[] secret = deobscuredSecret();
        byte[] expectedMac;
        try {
            expectedMac = hmacSha256(secret, "aixfy-v1|" + kid + "|" + nonceB64 + "|" + expStr + "|" + jarId);
        } finally {
            Arrays.fill(secret, (byte) 0);
        }
        byte[] gotMac = b64UrlDecode(macB64);
        if (gotMac == null || !MessageDigest.isEqual(expectedMac, gotMac)) throw new IllegalStateException(REFUSAL);
    }

    /** base64url, tolerating both padded and unpadded input. */
    private static byte[] b64UrlDecode(String s) {
        if (s == null || s.isEmpty()) return null;
        String std = s.replace('-', '+').replace('_', '/');
        int rem = std.length() % 4;
        if (rem == 1) return null;
        String padded = rem == 0 ? std : std + "=".repeat(4 - rem);
        try {
            return Base64.getDecoder().decode(padded);
        } catch (IllegalArgumentException e) {
            return null;
        }
    }

    private static byte[] deobscuredSecret() {
        byte[] obscured;
        try {
            obscured = Base64.getDecoder().decode(TokenSecret.OBSCURED_B64);
        } catch (IllegalArgumentException e) {
            throw new IllegalStateException(REFUSAL);
        }
        byte[] key = XOR_KEY.getBytes(java.nio.charset.StandardCharsets.UTF_8);
        byte[] out = new byte[obscured.length];
        for (int i = 0; i < obscured.length; i++) {
            out[i] = (byte) (obscured[i] ^ key[i % key.length]);
        }
        return out;
    }

    private static byte[] hmacSha256(byte[] secret, String msg) {
        try {
            Mac mac = Mac.getInstance("HmacSHA256");
            mac.init(new SecretKeySpec(secret, "HmacSHA256"));
            return mac.doFinal(msg.getBytes(java.nio.charset.StandardCharsets.UTF_8));
        } catch (Exception e) {
            throw new IllegalStateException(REFUSAL);
        }
    }
}
