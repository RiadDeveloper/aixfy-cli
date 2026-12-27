package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.view.animation.AlphaAnimation;
import android.text.Editable;
import android.text.TextWatcher;
import android.view.animation.Animation;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;

/**
 * Small helpers for the source-control screen. The git work itself
 * runs inside the CLI ({@code aixfy git ...}, pure Go, no git binary
 * needed on the phone); the connected GitHub account lives in
 * {@link GitHubAccount}, its token encrypted with an Android
 * Keystore key and passed to the CLI through the environment only.
 */
public final class GitBridge {

    // Stitch palette, same as the screens and Dialogs.

    private GitBridge() {
    }

    /**
     * Folder name a clone of {@code url} would create: the last path
     * segment, minus a trailing {@code .git}. Returns null when no
     * usable name can be derived.
     */
    public static String deriveCloneName(String url) {
        if (url == null) {
            return null;
        }
        String trimmed = url.trim();
        while (trimmed.endsWith("/")) {
            trimmed = trimmed.substring(0, trimmed.length() - 1);
        }
        if (trimmed.isEmpty()) {
            return null;
        }
        int slash = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf(':'));
        String name = slash >= 0 ? trimmed.substring(slash + 1) : trimmed;
        if (name.endsWith(".git")) {
            name = name.substring(0, name.length() - 4);
        }
        if (name.isEmpty() || name.contains("..") || name.contains("/")) {
            return null;
        }
        return name;
    }

    /**
     * Clone input the CLI accepts: a full URL, the SSH form,
     * github.com/owner/repo, or owner/repo shorthand (the CLI
     * normalises all of these to https).
     */
    public static boolean isCloneInput(String text) {
        if (text == null) {
            return false;
        }
        String t = text.trim();
        if (hasEmbeddedCredentials(t)) {
            return false;
        }
        if (t.contains("://") || t.startsWith("git@")) {
            return deriveCloneName(t) != null;
        }
        String[] parts = t.split("/");
        if (parts.length == 2) {
            return !parts[0].isEmpty() && !parts[1].isEmpty()
                    && !parts[0].contains(".") && !t.contains(" ");
        }
        return parts.length >= 3 && parts[0].contains(".")
                && deriveCloneName(t) != null;
    }

    /**
     * True when a URL carries credentials in it
     * ({@code https://user:token@host/...} or
     * {@code https://token@host/...}). Those are rejected
     * everywhere: a credential in a remote URL would be saved
     * into .git/config in plain text. The SSH form
     * {@code git@github.com:owner/repo} is not a credential.
     */
    public static boolean hasEmbeddedCredentials(String text) {
        if (text == null) {
            return false;
        }
        String t = text.trim();
        int scheme = t.indexOf("://");
        if (scheme < 0) {
            // Shorthand forms never contain '@' legitimately,
            // except the SSH git@host:path form.
            return t.contains("@") && !t.startsWith("git@");
        }
        String rest = t.substring(scheme + 3);
        int slash = rest.indexOf('/');
        String authority = slash >= 0 ? rest.substring(0, slash) : rest;
        // ssh://git@host/path is the standard SSH form, not a
        // credential; any other userinfo (user:pass@, token@)
        // in an http(s) URL is.
        if (t.startsWith("ssh://") && authority.startsWith("git@")
                && !authority.contains(":")) {
            return false;
        }
        return authority.contains("@");
    }

    /**
     * Normalises a clone/connect input to the https URL that is
     * saved as the remote: {@code owner/repo} and
     * {@code github.com/owner/repo} become
     * {@code https://github.com/owner/repo}, the SSH forms
     * {@code git@github.com:owner/repo.git} and
     * {@code ssh://git@github.com/owner/repo} become the https
     * equivalent, and a full https URL is kept as typed
     * (trailing slash dropped). Returns null for input that is
     * not a usable repository reference or carries credentials.
     */
    public static String normalizeRemoteUrl(String text) {
        if (!isCloneInput(text)) {
            return null;
        }
        String t = text.trim();
        while (t.endsWith("/")) {
            t = t.substring(0, t.length() - 1);
        }
        if (t.startsWith("git@")) {
            int colon = t.indexOf(':');
            if (colon < 0) {
                return null;
            }
            String host = t.substring(4, colon);
            String path = t.substring(colon + 1);
            return "https://" + host + "/" + path;
        }
        if (t.startsWith("ssh://git@")) {
            return "https://" + t.substring("ssh://git@".length());
        }
        if (t.contains("://")) {
            return t;
        }
        String[] parts = t.split("/");
        if (parts.length == 2) {
            return "https://github.com/" + t;
        }
        return "https://" + t;
    }

    /** GitHub repository name: 1-100 of letters, digits, '.', '-', '_'. */
    public static boolean isValidRepoName(String name) {
        if (name == null) {
            return false;
        }
        String t = name.trim();
        if (t.isEmpty() || t.length() > 100 || t.equals(".")
                || t.equals("..") || t.endsWith(".git")) {
            return false;
        }
        for (int i = 0; i < t.length(); i++) {
            char c = t.charAt(i);
            if (!Character.isLetterOrDigit(c) && c != '.' && c != '-'
                    && c != '_') {
                return false;
            }
        }
        return true;
    }

    /** Branch name following git check-ref-format's main rules. */
    public static boolean isValidBranchName(String name) {
        if (name == null) {
            return false;
        }
        String t = name.trim();
        if (t.isEmpty() || t.length() > 200 || t.equals("@")
                || t.equals("HEAD") || t.startsWith("-")
                || t.startsWith("/") || t.endsWith("/")
                || t.startsWith(".") || t.endsWith(".")
                || t.endsWith(".lock") || t.contains("..")
                || t.contains("//") || t.contains("@{")
                || t.contains("/.") || t.contains(".lock/")) {
            return false;
        }
        for (int i = 0; i < t.length(); i++) {
            char c = t.charAt(i);
            if (c <= ' ' || c == 0x7f || "~^:?*[\\".indexOf(c) >= 0) {
                return false;
            }
        }
        return true;
    }

    /**
     * A git failure with the real reason on screen: the full CLI
     * output in a scrollable, selectable dialog with a Copy
     * button — never a bare "Git failed" toast hiding the cause
     * (phone report 2026-12-25).
     */
    public static void showGitError(Activity activity, String output) {
        String text = output == null ? "" : output.trim();
        if (text.isEmpty()) {
            text = activity.getString(R.string.git_failed_short);
        }
        TextView view = new TextView(activity);
        view.setText(text);
        view.setTextSize(13);
        view.setTypeface(Typeface.MONOSPACE);
        view.setTextColor(Palette.text);
        view.setTextIsSelectable(true);
        int pad = Math.round(16 * activity.getResources()
                .getDisplayMetrics().density);
        view.setPadding(pad, pad, pad, pad);
        ScrollView scroll = new ScrollView(activity);
        scroll.addView(view);
        final String copyText = text;
        new AlertDialog.Builder(activity)
                .setTitle(R.string.git_failed_title)
                .setView(scroll)
                .setPositiveButton(android.R.string.ok, null)
                .setNeutralButton(R.string.git_copy_output, (d, which) -> {
                    ClipboardManager clipboard = (ClipboardManager)
                            activity.getSystemService(Context.CLIPBOARD_SERVICE);
                    if (clipboard != null) {
                        clipboard.setPrimaryClip(
                                ClipData.newPlainText("git output", copyText));
                        Toasts.show(activity, R.string.git_copied,
                                Toast.LENGTH_SHORT);
                    }
                })
                .show();
    }


    public interface RepoPickListener {
        void onPick(String cloneUrl);
    }

    /**
     * My Repositories picker: skeleton cards shimmer while the
     * account's repositories load, then each repository is a card
     * (initial avatar, name, owner, Private/Public pill). Tapping
     * a card hands its clone URL to the caller (clone or connect).
     */
    public static void showRepoPicker(Activity activity, File workDir,
                                      RepoPickListener listener) {
        int pad = dp(activity, 16);
        LinearLayout body = new LinearLayout(activity);
        body.setOrientation(LinearLayout.VERTICAL);
        body.setPadding(pad, pad, pad, pad);

        EditText search = new EditText(activity);
        search.setHint(R.string.git_repos_search_hint);
        search.setSingleLine(true);
        search.setTextSize(15);
        search.setTextColor(Palette.text);
        search.setHintTextColor(Palette.muted);
        GradientDrawable searchBg = new GradientDrawable();
        searchBg.setColor(Palette.elevated);
        searchBg.setCornerRadius(dp(activity, 14));
        searchBg.setStroke(dp(activity, 1), Palette.border);
        search.setBackground(searchBg);
        search.setPadding(dp(activity, 16), dp(activity, 13),
                dp(activity, 16), dp(activity, 13));
        LinearLayout.LayoutParams searchParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        searchParams.bottomMargin = dp(activity, 12);
        search.setLayoutParams(searchParams);
        body.addView(search);

        TextView loading = new TextView(activity);
        loading.setText(R.string.git_repos_loading);
        loading.setTextSize(14);
        loading.setTextColor(Palette.muted);
        loading.setPadding(0, 0, 0, dp(activity, 12));
        body.addView(loading);

        LinearLayout skeleton = new LinearLayout(activity);
        skeleton.setOrientation(LinearLayout.VERTICAL);
        for (int i = 0; i < 5; i++) {
            skeleton.addView(skeletonCard(activity));
        }
        AlphaAnimation pulse = new AlphaAnimation(0.35f, 1f);
        pulse.setDuration(650);
        pulse.setRepeatMode(Animation.REVERSE);
        pulse.setRepeatCount(Animation.INFINITE);
        skeleton.startAnimation(pulse);
        body.addView(skeleton);

        LinearLayout list = new LinearLayout(activity);
        list.setOrientation(LinearLayout.VERTICAL);
        body.addView(list);

        // A failed load stays in this dialog with a clean
        // message and a Retry button, instead of dismissing
        // into a raw CLI error dialog.
        TextView error = new TextView(activity);
        error.setTextSize(14);
        error.setTextColor(Palette.error);
        error.setVisibility(View.GONE);
        body.addView(error);
        Button retry = new Button(activity);
        retry.setText(R.string.git_retry);
        retry.setTextColor(Palette.onPrimary);
        GradientDrawable retryBg = new GradientDrawable();
        retryBg.setColor(Palette.primary);
        retryBg.setCornerRadius(dp(activity, 14));
        retry.setBackground(retryBg);
        LinearLayout.LayoutParams retryParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(activity, 48));
        retryParams.topMargin = dp(activity, 12);
        retry.setLayoutParams(retryParams);
        retry.setVisibility(View.GONE);
        body.addView(retry);

        TextView noMatch = new TextView(activity);
        noMatch.setText(R.string.git_repos_no_match);
        noMatch.setTextSize(14);
        noMatch.setTextColor(Palette.muted);
        noMatch.setVisibility(View.GONE);
        body.addView(noMatch);

        // Cards paired with their full name, for the search box.
        final java.util.List<View> cards = new java.util.ArrayList<>();
        final java.util.List<String> cardNames = new java.util.ArrayList<>();
        search.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence t, int a, int b, int c) { }
            @Override public void onTextChanged(CharSequence t, int a, int b, int c) { }
            @Override public void afterTextChanged(Editable t) {
                String query = t.toString().trim()
                        .toLowerCase(java.util.Locale.ROOT);
                int shown = 0;
                for (int i = 0; i < cards.size(); i++) {
                    boolean match = query.isEmpty()
                            || cardNames.get(i).contains(query);
                    cards.get(i).setVisibility(
                            match ? View.VISIBLE : View.GONE);
                    if (match) {
                        shown++;
                    }
                }
                noMatch.setVisibility(!cards.isEmpty() && shown == 0
                        ? View.VISIBLE : View.GONE);
            }
        });

        ScrollView scroll = new ScrollView(activity);
        scroll.addView(body);
        AlertDialog dialog = new AlertDialog.Builder(activity)
                .setTitle(R.string.git_my_repos)
                .setView(scroll)
                .setNegativeButton(R.string.cancel, null)
                .create();
        dialog.show();

        // The CLI retries a dropped GitHub request itself;
        // this Retry is for when it still could not load, and
        // simply runs the same load again in this dialog.
        final Runnable[] load = new Runnable[1];
        load[0] = () -> {
            error.setVisibility(View.GONE);
            retry.setVisibility(View.GONE);
            list.removeAllViews();
            cards.clear();
            cardNames.clear();
            loading.setVisibility(View.VISIBLE);
            skeleton.setVisibility(View.VISIBLE);
            skeleton.startAnimation(pulse);
            CliBridge.runCli(activity, new String[]{"git", "repos"}, workDir,
                GitHubAccount.env(activity), new CliBridge.CliListener() {
                    private final java.util.List<String[]> repos =
                            new java.util.ArrayList<>();
                    private final StringBuilder out = new StringBuilder();

                    @Override public void onOutput(String line) {
                        out.append(line).append('\n');
                        if (line.startsWith("REPO ")) {
                            String[] parts = line.split(" ");
                            if (parts.length >= 4) {
                                repos.add(parts);
                            }
                        }
                    }

                    @Override public void onExit(int code) {
                        activity.runOnUiThread(() -> {
                            if (activity.isFinishing()
                                    || activity.isDestroyed()) {
                                return;
                            }
                            skeleton.clearAnimation();
                            skeleton.setVisibility(View.GONE);
                            loading.setVisibility(View.GONE);
                            if (code != 0) {
                                error.setText(cleanReposError(
                                        out.toString()));
                                error.setVisibility(View.VISIBLE);
                                retry.setVisibility(View.VISIBLE);
                                return;
                            }
                            if (repos.isEmpty()) {
                                TextView empty = new TextView(activity);
                                empty.setText(R.string.git_no_repos);
                                empty.setTextSize(14);
                                empty.setTextColor(Palette.muted);
                                list.addView(empty);
                                return;
                            }
                            for (String[] repo : repos) {
                                View card = repoCard(activity, repo,
                                        url -> {
                                            dialog.dismiss();
                                            listener.onPick(url);
                                        });
                                cards.add(card);
                                cardNames.add(repo[1]
                                        .toLowerCase(java.util.Locale.ROOT));
                                list.addView(card);
                            }
                            // Apply anything typed while loading.
                            search.setText(search.getText());
                        });
                    }
                });
        };
        retry.setOnClickListener(v -> load[0].run());
        load[0].run();
    }

    /**
     * The one clean line for a failed repository load. The CLI
     * already words its failures plainly (unreachable, sign-in
     * expired, GitHub busy); pick that line out of its output
     * and never show the raw transport text behind it.
     */
    private static String cleanReposError(String output) {
        if (output != null) {
            for (String line : output.split("\n")) {
                String text = line.trim();
                if (text.startsWith("Error: ")) {
                    text = text.substring("Error: ".length()).trim();
                }
                if (text.contains("could not reach GitHub")
                        || text.contains("sign-in has expired")
                        || text.contains("having trouble")
                        || text.contains("rate limit")
                        || text.contains("not connected")) {
                    return text;
                }
            }
        }
        return "Could not load your repositories. "
                + "Check the internet connection, then tap Retry.";
    }

    private static View skeletonCard(Activity activity) {
        LinearLayout card = card(activity);
        View avatar = new View(activity);
        avatar.setLayoutParams(new LinearLayout.LayoutParams(
                dp(activity, 40), dp(activity, 40)));
        avatar.setBackground(skeletonShape(activity, 20));
        card.addView(avatar);
        LinearLayout lines = new LinearLayout(activity);
        lines.setOrientation(LinearLayout.VERTICAL);
        lines.setPadding(dp(activity, 12), 0, 0, 0);
        lines.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        View title = new View(activity);
        title.setLayoutParams(new LinearLayout.LayoutParams(
                dp(activity, 150), dp(activity, 14)));
        title.setBackground(skeletonShape(activity, 7));
        lines.addView(title);
        View sub = new View(activity);
        LinearLayout.LayoutParams subParams = new LinearLayout.LayoutParams(
                dp(activity, 90), dp(activity, 11));
        subParams.topMargin = dp(activity, 8);
        sub.setLayoutParams(subParams);
        sub.setBackground(skeletonShape(activity, 6));
        lines.addView(sub);
        card.addView(lines);
        return card;
    }

    private static View repoCard(Activity activity, String[] repo,
                                 RepoPickListener listener) {
        String fullName = repo[1];
        String url = repo[2];
        boolean priv = "private".equals(repo[3]);
        String name = fullName.contains("/")
                ? fullName.substring(fullName.indexOf('/') + 1) : fullName;
        String owner = fullName.contains("/")
                ? fullName.substring(0, fullName.indexOf('/')) : "";

        LinearLayout card = card(activity);
        card.setOnClickListener(v -> listener.onPick(url));

        TextView avatar = new TextView(activity);
        avatar.setText(name.isEmpty() ? "?"
                : name.substring(0, 1).toUpperCase(java.util.Locale.ROOT));
        avatar.setTextSize(17);
        avatar.setTypeface(null, Typeface.BOLD);
        avatar.setGravity(Gravity.CENTER);
        avatar.setTextColor(Palette.onPrimary);
        avatar.setLayoutParams(new LinearLayout.LayoutParams(
                dp(activity, 40), dp(activity, 40)));
        GradientDrawable avatarBg = new GradientDrawable();
        avatarBg.setShape(GradientDrawable.OVAL);
        avatarBg.setColor(Palette.primary);
        avatar.setBackground(avatarBg);
        card.addView(avatar);

        LinearLayout texts = new LinearLayout(activity);
        texts.setOrientation(LinearLayout.VERTICAL);
        texts.setPadding(dp(activity, 12), 0, dp(activity, 8), 0);
        texts.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        TextView nameView = new TextView(activity);
        nameView.setText(name);
        nameView.setTextSize(15);
        nameView.setTypeface(null, Typeface.BOLD);
        nameView.setTextColor(Palette.text);
        nameView.setSingleLine(true);
        texts.addView(nameView);
        TextView ownerView = new TextView(activity);
        ownerView.setText(owner);
        ownerView.setTextSize(13);
        ownerView.setTextColor(Palette.muted);
        ownerView.setSingleLine(true);
        texts.addView(ownerView);
        card.addView(texts);

        TextView pill = new TextView(activity);
        pill.setText(priv ? R.string.git_repo_private_pill
                : R.string.git_repo_public_pill);
        pill.setTextSize(11);
        pill.setTypeface(null, Typeface.BOLD);
        pill.setTextColor(priv ? Palette.primary : Palette.success);
        pill.setPadding(dp(activity, 9), dp(activity, 4),
                dp(activity, 9), dp(activity, 4));
        GradientDrawable pillBg = new GradientDrawable();
        pillBg.setCornerRadius(dp(activity, 20));
        pillBg.setColor(priv ? Palette.primaryContainer : Palette.successContainer);
        pill.setBackground(pillBg);
        card.addView(pill);
        return card;
    }

    private static LinearLayout card(Activity activity) {
        LinearLayout card = new LinearLayout(activity);
        card.setOrientation(LinearLayout.HORIZONTAL);
        card.setGravity(Gravity.CENTER_VERTICAL);
        card.setPadding(dp(activity, 14), dp(activity, 12),
                dp(activity, 14), dp(activity, 12));
        GradientDrawable cardBg = new GradientDrawable();
        cardBg.setColor(Palette.elevated);
        cardBg.setCornerRadius(dp(activity, 18));
        cardBg.setStroke(dp(activity, 1), Palette.border);
        card.setBackground(cardBg);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.bottomMargin = dp(activity, 8);
        card.setLayoutParams(params);
        return card;
    }

    private static GradientDrawable skeletonShape(Activity activity,
                                                  int radiusDp) {
        GradientDrawable shape = new GradientDrawable();
        shape.setCornerRadius(dp(activity, radiusDp));
        shape.setColor(Palette.border);
        return shape;
    }

    private static int dp(Activity activity, int value) {
        return Math.round(value * activity.getResources()
                .getDisplayMetrics().density);
    }

    /** True when {@code dir} is (or is inside) a git working tree. */
    public static boolean isRepo(File dir) {
        if (dir == null || !dir.isDirectory()) {
            return false;
        }
        File current = dir;
        while (current != null) {
            if (new File(current, ".git").exists()) {
                return true;
            }
            current = current.getParentFile();
        }
        return false;
    }
}
