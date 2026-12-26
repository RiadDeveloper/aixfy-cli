package com.riaddeveloper.aixfy;

import android.content.Context;
import android.content.SharedPreferences;
import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;

import java.nio.charset.StandardCharsets;
import java.security.KeyStore;
import java.util.HashMap;
import java.util.Map;

import javax.crypto.Cipher;
import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;
import javax.crypto.spec.GCMParameterSpec;

/**
 * The app-level GitHub connection: one account for the whole app,
 * like VS Code. The personal access token is encrypted with a key
 * that never leaves the Android Keystore; only ciphertext + IV sit
 * in SharedPreferences. The token reaches the CLI only through the
 * process environment of a single git run, never a file, never a
 * remote URL, never a log line.
 */
public final class GitHubAccount {

    private static final String PREFS = "aixfy_github";
    private static final String KEY_USER = "user";
    private static final String KEY_NAME = "name";
    private static final String KEY_EMAIL = "email";
    private static final String KEY_TOKEN = "token_enc";
    private static final String KEY_IV = "token_iv";
    private static final String KEYSTORE_ALIAS = "aixfy_github_token";

    private GitHubAccount() {}

    // Decrypted once per process. The Keystore can answer
    // slowly or fail once right after an app update; without
    // this cache one failed read flips the whole app to
    // "not connected" even though nothing was lost.
    private static volatile String cachedToken;

    public static boolean isConnected(Context ctx) {
        return user(ctx) != null && token(ctx) != null;
    }

    /**
     * An account was connected before but its saved token can no
     * longer be read (Keystore key gone or ciphertext damaged).
     * The user is not "not connected" — they need to sign in
     * again, and the UI says exactly that.
     */
    public static boolean needsReconnect(Context ctx) {
        return user(ctx) != null && token(ctx) == null;
    }

    public static String user(Context ctx) {
        return prefs(ctx).getString(KEY_USER, null);
    }

    public static String displayName(Context ctx) {
        String name = prefs(ctx).getString(KEY_NAME, null);
        String user = user(ctx);
        if (name != null && !name.isEmpty()) {
            return name + " (@" + user + ")";
        }
        return user != null ? "@" + user : null;
    }

    /** Saves the account. Returns false when encryption failed. */
    public static boolean connect(Context ctx, String user, String name,
                                  String email, String token) {
        try {
            Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
            cipher.init(Cipher.ENCRYPT_MODE, secretKey());
            byte[] enc = cipher.doFinal(token.getBytes(StandardCharsets.UTF_8));
            prefs(ctx).edit()
                    .putString(KEY_USER, user)
                    .putString(KEY_NAME, name)
                    .putString(KEY_EMAIL, email)
                    .putString(KEY_TOKEN, android.util.Base64.encodeToString(enc, android.util.Base64.NO_WRAP))
                    .putString(KEY_IV, android.util.Base64.encodeToString(cipher.getIV(), android.util.Base64.NO_WRAP))
                    // commit, not apply: the connection must be
                    // on disk before anything can kill the app,
                    // an update install included.
                    .commit();
            cachedToken = token;
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    public static void disconnect(Context ctx) {
        cachedToken = null;
        prefs(ctx).edit().clear().commit();
        // Destroy the Keystore key too: any ciphertext copy left
        // anywhere becomes permanently unreadable, not just
        // forgotten. The key itself never leaves the Keystore
        // (hardware-backed where the phone supports it), so
        // decompiling the APK yields no token and no key.
        try {
            KeyStore store = KeyStore.getInstance("AndroidKeyStore");
            store.load(null);
            store.deleteEntry(KEYSTORE_ALIAS);
        } catch (Exception ignored) {
            // Already gone; prefs are cleared either way.
        }
    }

    /** Decrypted token, or null. Callers must never log or persist it. */
    public static String token(Context ctx) {
        if (cachedToken != null) {
            return cachedToken;
        }
        SharedPreferences prefs = prefs(ctx);
        String enc = prefs.getString(KEY_TOKEN, null);
        String iv = prefs.getString(KEY_IV, null);
        if (enc == null || iv == null) {
            return null;
        }
        // Reading never creates a key: a fresh key cannot open
        // the saved ciphertext, and creating one here would
        // hide whether the real key is still there. One retry
        // covers a Keystore that is still waking up after an
        // update or a reboot.
        for (int attempt = 0; attempt < 2; attempt++) {
            try {
                SecretKey key = existingKey();
                if (key == null) {
                    return null;
                }
                Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
                cipher.init(Cipher.DECRYPT_MODE, key,
                        new GCMParameterSpec(128, android.util.Base64.decode(iv, android.util.Base64.NO_WRAP)));
                byte[] plain = cipher.doFinal(android.util.Base64.decode(enc, android.util.Base64.NO_WRAP));
                cachedToken = new String(plain, StandardCharsets.UTF_8);
                return cachedToken;
            } catch (Exception e) {
                if (attempt == 0) {
                    try {
                        Thread.sleep(150);
                    } catch (InterruptedException ignored) {
                        Thread.currentThread().interrupt();
                        return null;
                    }
                }
            }
        }
        return null;
    }

    /** Environment for one CLI git run. Empty when not connected. */
    public static Map<String, String> env(Context ctx) {
        Map<String, String> env = new HashMap<>();
        String token = token(ctx);
        if (token == null) {
            return env;
        }
        env.put("AIXFY_GIT_TOKEN", token);
        String user = user(ctx);
        if (user != null) {
            env.put("AIXFY_GIT_USER", user);
            env.put("AIXFY_GIT_NAME", user);
            String email = prefs(ctx).getString(KEY_EMAIL, null);
            env.put("AIXFY_GIT_EMAIL", email != null && !email.isEmpty()
                    ? email : user + "@users.noreply.github.com");
        }
        return env;
    }

    private static SharedPreferences prefs(Context ctx) {
        return ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
    }

    /** The saved key, or null. Never creates one. */
    private static SecretKey existingKey() throws Exception {
        KeyStore store = KeyStore.getInstance("AndroidKeyStore");
        store.load(null);
        if (!store.containsAlias(KEYSTORE_ALIAS)) {
            return null;
        }
        return (SecretKey) store.getKey(KEYSTORE_ALIAS, null);
    }

    /** The saved key, created on first connect. */
    private static SecretKey secretKey() throws Exception {
        SecretKey existing = existingKey();
        if (existing != null) {
            return existing;
        }
        KeyGenerator gen = KeyGenerator.getInstance(
                KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore");
        gen.init(new KeyGenParameterSpec.Builder(KEYSTORE_ALIAS,
                KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                // The connection must survive app updates and
                // lock-screen changes; nothing here may
                // invalidate the key behind the user's back.
                .setInvalidatedByBiometricEnrollment(false)
                .build());
        return gen.generateKey();
    }
}
