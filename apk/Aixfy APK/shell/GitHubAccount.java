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
    private static final String KEY_REFRESH = "refresh_enc";
    private static final String KEY_REFRESH_IV = "refresh_iv";
    private static final String KEY_EXPIRY = "token_expiry";
    private static final String KEYSTORE_ALIAS = "aixfy_github_token";

    private GitHubAccount() {}

    // Decrypted once per process. The Keystore can answer
    // slowly or fail once right after an app update; without
    // this cache one failed read flips the whole app to
    // "not connected" even though nothing was lost.
    private static volatile String cachedToken;
    private static volatile String cachedRefresh;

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

    /**
     * Saves the account. GitHub access tokens now expire after
     * eight hours, so the refresh token (six months) is saved
     * beside it, encrypted the same way; the CLI trades it for
     * a fresh pair when the access token dies. A pasted
     * personal access token has no refresh token (null).
     * Returns false when encryption failed.
     */
    public static boolean connect(Context ctx, String user, String name,
                                  String email, String token,
                                  String refresh, long expiryMillis) {
        try {
            SharedPreferences.Editor edit = prefs(ctx).edit()
                    .putString(KEY_USER, user)
                    .putString(KEY_NAME, name)
                    .putString(KEY_EMAIL, email)
                    .putLong(KEY_EXPIRY, expiryMillis);
            putEncrypted(edit, KEY_TOKEN, KEY_IV, token);
            if (refresh != null && !refresh.isEmpty()) {
                putEncrypted(edit, KEY_REFRESH, KEY_REFRESH_IV, refresh);
            } else {
                edit.remove(KEY_REFRESH).remove(KEY_REFRESH_IV);
            }
            // commit, not apply: the connection must be
            // on disk before anything can kill the app,
            // an update install included.
            edit.commit();
            cachedToken = token;
            cachedRefresh = refresh;
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    /**
     * Stores a rotated token pair the CLI refreshed during a
     * git run. The account itself does not change.
     */
    public static void updateTokens(Context ctx, String token,
                                    String refresh, long expiryMillis) {
        if (user(ctx) == null || token == null || token.isEmpty()) {
            return;
        }
        try {
            SharedPreferences.Editor edit = prefs(ctx).edit()
                    .putLong(KEY_EXPIRY, expiryMillis);
            putEncrypted(edit, KEY_TOKEN, KEY_IV, token);
            if (refresh != null && !refresh.isEmpty()) {
                putEncrypted(edit, KEY_REFRESH, KEY_REFRESH_IV, refresh);
                cachedRefresh = refresh;
            }
            edit.commit();
            cachedToken = token;
        } catch (Exception ignored) {
            // The old pair stays; the next run tries again.
        }
    }

    private static void putEncrypted(SharedPreferences.Editor edit,
                                     String key, String ivKey,
                                     String value) throws Exception {
        Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
        cipher.init(Cipher.ENCRYPT_MODE, secretKey());
        byte[] enc = cipher.doFinal(value.getBytes(StandardCharsets.UTF_8));
        edit.putString(key, android.util.Base64.encodeToString(
                        enc, android.util.Base64.NO_WRAP))
                .putString(ivKey, android.util.Base64.encodeToString(
                        cipher.getIV(), android.util.Base64.NO_WRAP));
    }

    public static void disconnect(Context ctx) {
        cachedToken = null;
        cachedRefresh = null;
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
        cachedToken = decrypt(ctx, KEY_TOKEN, KEY_IV);
        return cachedToken;
    }

    /** Decrypted refresh token, or null. Same care as token(). */
    public static String refreshToken(Context ctx) {
        if (cachedRefresh != null) {
            return cachedRefresh;
        }
        cachedRefresh = decrypt(ctx, KEY_REFRESH, KEY_REFRESH_IV);
        return cachedRefresh;
    }

    private static String decrypt(Context ctx, String key, String ivKey) {
        SharedPreferences prefs = prefs(ctx);
        String enc = prefs.getString(key, null);
        String iv = prefs.getString(ivKey, null);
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
                SecretKey secret = existingKey();
                if (secret == null) {
                    return null;
                }
                Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
                cipher.init(Cipher.DECRYPT_MODE, secret,
                        new GCMParameterSpec(128, android.util.Base64.decode(iv, android.util.Base64.NO_WRAP)));
                byte[] plain = cipher.doFinal(android.util.Base64.decode(enc, android.util.Base64.NO_WRAP));
                return new String(plain, StandardCharsets.UTF_8);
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
        String refresh = refreshToken(ctx);
        if (refresh != null) {
            env.put("AIXFY_GIT_REFRESH_TOKEN", refresh);
            long expiry = prefs(ctx).getLong(KEY_EXPIRY, 0);
            if (expiry > 0) {
                env.put("AIXFY_GIT_TOKEN_EXPIRES",
                        String.valueOf(expiry / 1000));
            }
            // The CLI may refresh mid-run; it prints the
            // rotated pair for CliBridge to capture and store.
            // Only app runs set this, never the terminal.
            env.put("AIXFY_GIT_TOKEN_CAPTURE", "1");
        }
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
