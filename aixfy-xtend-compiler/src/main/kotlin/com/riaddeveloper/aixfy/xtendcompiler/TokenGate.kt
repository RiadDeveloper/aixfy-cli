package com.riaddeveloper.aixfy.xtendcompiler

import java.io.ByteArrayOutputStream
import java.io.FileInputStream
import java.security.MessageDigest
import java.util.Base64
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

/**
 * Per-spawn token gate (docs/jar-security.md §2). Validates the
 * one-time token the aixfy CLI mints for this spawn, FIRST thing
 * at startup, before any work. Without a valid token the jar
 * refuses to run.
 *
 * Token format: v1.<kid>.<base64url(nonce 32B)>.<unix-exp>.<jar-id>
 *   .<base64url(HMAC-SHA256)>; HMAC over
 *   "aixfy-v1|<kid>|<nonce-b64>|<exp>|<jar-id>". Expiry is now +
 *   300 s; a token is refused when exp <= now or exp > now + 360 s
 *   (the 60 s is clock skew — the same rule as the Go verifier in
 *   pkg/jarsecurity). Comparison is constant-time
 *   (MessageDigest.isEqual). The token is never logged.
 *
 * Channel: one line from the FD named by AIXFY_TOKEN_FD (3 on
 * Linux — the Go side passes an anonymous pipe there); else the
 * AIXFY_TOKEN env var (Windows/macOS); else the "aixfy.token"
 * system property. Channels are tried in that order and a candidate
 * that fails validation falls through to the next one (FD 3 may be
 * open to unrelated data in some environments); acceptance always
 * requires a fully valid token. The system property is NOT a trust
 * flag: the property only
 * carries the token VALUE, and it is fully validated here (HMAC,
 * expiry, jar-id) exactly like a token from FD/env. It exists for
 * one case only: this processor running under kapt inside the
 * aixfyc JVM, where FD 3 was already consumed by aixfyc's own
 * validation and no env token exists. A forged property value
 * fails the HMAC and is refused, so passing -Daixfy.token=... to
 * a standalone javac buys nothing without a genuinely valid
 * token. This jar has no in-JVM consumer, so a token validated
 * from FD or env is forgotten here, never left in the property
 * (only the kotlin-driver sets it, for the kapt handoff to the
 * in-JVM processor). A consumer that validated FROM the property
 * clears it, so it is single-use inside the JVM. The raw bytes
 * are zeroed after use.
 *
 * This jar accepts only tokens bound to its own jar-id ("xtend-driver").
 * (The processor is the exception: it also accepts
 * "kotlin-driver", because it runs under kapt inside the aixfyc
 * JVM on that JVM's token.)
 *
 * Kept READABLE in source on purpose: only the shipped jar is
 * obfuscated. Duplicated per project (small, no cross-project
 * deps) so each jar validates its own jar-id only.
 */
object TokenGate {
    private const val TOKEN_FD_ENV = "AIXFY_TOKEN_FD"
    private const val TOKEN_ENV = "AIXFY_TOKEN"
    private const val TOKEN_PROP = "aixfy.token"
    private const val DEFAULT_FD = 3
    private const val LIFETIME_SECS = 300L
    private const val SKEW_SECS = 60L
    private const val NONCE_BYTES = 32
    // XOR obfuscation constant — NOT a secret (docs/jar-security.md).
    // It only defeats `strings`; the real secret never lives in the repo.
    private const val XOR_KEY = "aixfy-v1-token-key"

    /** Generic refusal: never includes the token. */
    private const val REFUSAL =
        "aixfy: refusing to run — this jar only runs under the aixfy CLI (no valid token)"

    private val ACCEPTED_JAR_IDS = setOf("xtend-driver")

    private enum class Source { FD, ENV, PROP }

    /** Validates a token string without consuming any channel or touching the system property. Used by the Xtend daemon to check the per-request token its client mints for each compile (one token per compile, like the cold path's one token per spawn). This jar has no in-JVM token consumer, so a validated token is never put into the system property — it is checked here and forgotten. */
    fun isValidToken(text: String): Boolean {
        return try {
            validate(text)
            true
        } catch (_: IllegalStateException) {
            false
        }
    }

    /** Validates the per-spawn token, or throws. Call first thing. */
    fun requireValidToken() {
        // Try each channel in order; a candidate that fails
        // validation falls through to the next channel. That
        // matters because FD 3 may be open to unrelated data in
        // some environments (a present-but-invalid candidate must
        // not mask a valid token on another channel). Acceptance
        // always requires a fully valid token, so falling through
        // is sound: a forged value fails the HMAC everywhere.
        for ((raw, source) in readCandidates()) {
            val text = String(raw, Charsets.UTF_8).trim()
            raw.fill(0)
            val ok = try {
                validate(text)
                true
            } catch (_: IllegalStateException) {
                false
            }
            if (ok) {
                // FIMP-17: only the kotlin-driver hands the token on
                // to an in-JVM consumer (the kapt handoff); this jar
                // has no such consumer, so a token validated from FD
                // or env is forgotten, never left in the property.
                // One validated FROM the property is still cleared,
                // so it stays single-use inside the JVM.
                if (source == Source.PROP) System.clearProperty(TOKEN_PROP)
                return
            }
        }
        throw IllegalStateException(REFUSAL)
    }

    private fun readCandidates(): List<Pair<ByteArray, Source>> {
        val out = ArrayList<Pair<ByteArray, Source>>()
        // FD first (Linux primary channel). The FD number comes
        // from AIXFY_TOKEN_FD (the Go side sets it to 3); default 3.
        val fd = System.getenv(TOKEN_FD_ENV)?.toIntOrNull() ?: DEFAULT_FD
        try {
            FileInputStream("/proc/self/fd/$fd").use { input ->
                val line = readLineBytes(input)
                if (line != null && line.isNotEmpty()) out.add(Pair(line, Source.FD))
            }
        } catch (_: Exception) {
            // No such FD (not Linux, or no pipe) — fall through.
        }
        val env = System.getenv(TOKEN_ENV)
        if (!env.isNullOrBlank()) out.add(Pair(env.trim().toByteArray(Charsets.UTF_8), Source.ENV))
        val prop = System.getProperty(TOKEN_PROP)
        if (!prop.isNullOrBlank()) out.add(Pair(prop.trim().toByteArray(Charsets.UTF_8), Source.PROP))
        return out
    }

    /**
     * Reads one line (up to '\n' or EOF); null when EOF with no
     * bytes. Capped at 4 KB: a token is ~112 chars, so a longer
     * "line" is unrelated data on the FD, and the cap keeps a
     * garbage FD from being read unboundedly.
     */
    private fun readLineBytes(input: FileInputStream): ByteArray? {
        val out = ByteArrayOutputStream()
        while (out.size() < 4096) {
            val b = input.read()
            if (b == -1 || b == '\n'.code) break
            out.write(b)
        }
        val bytes = out.toByteArray()
        return if (bytes.isEmpty()) null else bytes
    }

    private fun validate(text: String) {
        val parts = text.split(".")
        if (parts.size != 6 || parts[0] != "v1") throw IllegalStateException(REFUSAL)
        val kid = parts[1]
        val nonceB64 = parts[2]
        val expStr = parts[3]
        val jarId = parts[4]
        val macB64 = parts[5]
        if (kid != TokenSecret.KID) throw IllegalStateException(REFUSAL)
        if (!ACCEPTED_JAR_IDS.contains(jarId)) throw IllegalStateException(REFUSAL)
        val nonce = b64UrlDecode(nonceB64) ?: throw IllegalStateException(REFUSAL)
        if (nonce.size != NONCE_BYTES) throw IllegalStateException(REFUSAL)
        val exp = expStr.toLongOrNull() ?: throw IllegalStateException(REFUSAL)
        val now = System.currentTimeMillis() / 1000
        if (exp <= now || exp - now > LIFETIME_SECS + SKEW_SECS) throw IllegalStateException(REFUSAL)
        val secret = deobscuredSecret()
        val expectedMac = try {
            hmacSha256(secret, "aixfy-v1|$kid|$nonceB64|$expStr|$jarId")
        } finally {
            secret.fill(0)
        }
        val gotMac = b64UrlDecode(macB64) ?: throw IllegalStateException(REFUSAL)
        if (!MessageDigest.isEqual(expectedMac, gotMac)) throw IllegalStateException(REFUSAL)
    }

    /** base64url, tolerating both padded and unpadded input. */
    private fun b64UrlDecode(s: String): ByteArray? {
        if (s.isEmpty()) return null
        val std = s.replace('-', '+').replace('_', '/')
        val rem = std.length % 4
        if (rem == 1) return null
        val padded = if (rem == 0) std else std + "=".repeat(4 - rem)
        return try {
            Base64.getDecoder().decode(padded)
        } catch (_: IllegalArgumentException) {
            null
        }
    }

    private fun deobscuredSecret(): ByteArray {
        val obscured = try {
            Base64.getDecoder().decode(TokenSecret.OBSCURED_B64)
        } catch (_: IllegalArgumentException) {
            throw IllegalStateException(REFUSAL)
        }
        val key = XOR_KEY.toByteArray(Charsets.UTF_8)
        val out = ByteArray(obscured.size)
        for (i in obscured.indices) out[i] = (obscured[i].toInt() xor key[i % key.size].toInt()).toByte()
        return out
    }

    private fun hmacSha256(secret: ByteArray, msg: String): ByteArray {
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(secret, "HmacSHA256"))
        return mac.doFinal(msg.toByteArray(Charsets.UTF_8))
    }
}
