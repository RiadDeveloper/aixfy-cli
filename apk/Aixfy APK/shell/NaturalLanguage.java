package com.riaddeveloper.aixfy;

import java.util.Collection;
import java.util.Locale;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Lightweight natural-language → {@code aixfy} command matcher.
 * Pure Java, no AI backend, no network — just normalised keyword
 * phrases, checked in priority order. Unit-testable on a plain JVM.
 *
 * <p>How matching works:</p>
 * <ol>
 *   <li>Lower-case, collapse whitespace, strip trailing {@code ?!.}
 *       and leading fillers ("please", "can you", "i want to",
 *       "i wanna", "i need to", "help me", "let me").</li>
 *   <li>If what is left starts with a real command word (the caller
 *       passes the CLI's command names), a local word
 *       ({@code clear}, {@code exit}, {@code cd}) or {@code aixfy},
 *       it is usually a literal command, not prose — unless the rest
 *       of the line contains a plain-English word that can never be
 *       a CLI argument ("build this extension", "check my setup"),
 *       in which case it is prose after all. This is the
 *       never-guess-wrong rule: prose matching only fires on input
 *       that is NOT a plausible CLI invocation.</li>
 *   <li>Otherwise try the intents below, most specific first, by
 *       word-boundary substring match on the space-padded text.</li>
 * </ol>
 *
 * <p>Supported intents (English first; a small Bengali set where it
 * costs one keyword each — see the rule table): create, build, apk,
 * check, size, diff, retrace, clean, sync, doctor, test, version,
 * help, add, classes, copy, deps, ci, jetify, migrate, completion,
 * upgrade (disabled in the app — matching it only shows the disabled
 * message), uninstall (same). "update the tool" maps to upgrade on
 * purpose: in-app upgrades are disabled, so the user gets that
 * message instead of a wrong command.</p>
 *
 * <p>Bengali covered: বিল্ড / কম্পাইল → build, এপিকে → apk, চেক →
 * check, সাইজ → size, নতুন প্রজেক্ট / নতুন এক্সটেনশন → create,
 * পরিষ্কার → clean, ভার্সন → version, সাহায্য / হেল্প → help,
 * আপডেট → upgrade (disabled message). Mixed Bengali-English
 * ("এটা build করো") works when the English keyword is present —
 * the matcher looks for keywords, not full sentences.</p>
 *
 * <p>NOT supported: full sentences with no keyword ("do the thing"),
 * multi-command requests ("build and then make an apk" runs only
 * the first match — apk wins over build by rule order), arguments
 * beyond a name after "called"/"named" for create/add, and any
 * phrasing that also reads as a literal command.</p>
 */
public final class NaturalLanguage {

    private NaturalLanguage() {}

    /** A matched intent: the args to run (without the leading "aixfy"). */
    public static final class Match {
        public final String[] args;
        /** Display form, e.g. "aixfy build". */
        public final String display;

        public Match(String[] args) {
            this.args = args;
            StringBuilder out = new StringBuilder("aixfy");
            for (String arg : args) {
                out.append(' ').append(arg);
            }
            this.display = out.toString();
        }
    }

    private static final String[] FILLERS = {
            "please ", "can you ", "could you ", "would you ",
            "i want to ", "i wanna ", "i need to ", "i would like to ",
            "help me ", "let me ", "i want ", "i need ",
    };

    /** First words that mean "this is already a command, run it literally". */
    private static final String[] LOCAL_WORDS = {"clear", "exit", "cd", "aixfy"};

    /**
     * Plain-English words that can never be a CLI argument. When the
     * text starts with a command word but the rest contains one of
     * these ("build this extension", "check my setup"), the line is
     * prose, not a command — a real invocation never has them
     * ("check out/foo.aix", "create MyExt" stay literal).
     */
    private static final String[] PROSE_WORDS = {
            "a", "an", "the", "my", "this", "that", "it", "its", "me",
            "for", "to", "please", "up", "and", "then", "with", "of",
            "is", "in", "on", "want", "wanna", "need", "should",
    };

    private static final Pattern NAME_AFTER_CALLED = Pattern.compile(
            "(?:called|named)\\s+([A-Za-z][A-Za-z0-9_]*)",
            Pattern.CASE_INSENSITIVE);
    private static final Pattern WORD_CHARS = Pattern.compile("[a-z0-9_]+");

    /**
     * Matches prose to a command, or null when the input is a literal
     * command, blank, or matches no intent. {@code literalFirstWords}
     * is the CLI's command-name list (from CliBridge) — any input
     * starting with one of those is literal.
     */
    public static Match match(String input, Collection<String> literalFirstWords) {
        if (input == null) {
            return null;
        }
        String text = normalize(input);
        if (text.isEmpty()) {
            return null;
        }
        // Literal guard: text starting with a command word is a real
        // invocation — unless the rest reads as prose (see PROSE_WORDS).
        // The guard runs AFTER filler stripping, so "I want to build
        // this extension" is judged on "build this extension", not on "I".
        if (isLiteralCommand(text, literalFirstWords)) {
            return null;
        }
        String padded = " " + text + " ";

        // Most specific first — "build an apk" must win as apk, not build,
        // and "check my setup" must win as doctor, not check.
        if (containsAny(padded, "apk", "test apk", "এপিকে")) {
            return new Match(new String[]{"apk"});
        }
        if (containsAny(padded, "retrace", "deobfuscat", "stack trace")) {
            return new Match(new String[]{"retrace"});
        }
        if (containsAny(padded, "doctor", "check my setup", "check the setup",
                "diagnose", "diagnosis", "what is wrong", "whats wrong",
                "something is wrong", "fix my setup")) {
            return new Match(new String[]{"doctor"});
        }
        if (containsAny(padded, "create a new", "create new", "new project",
                "new extension", "start a new project", "make a new project",
                "make a new extension", "scaffold", "নতুন প্রজেক্ট",
                "নতুন এক্সটেনশন")) {
            return new Match(withName(input, "create"));
        }
        if (containsAny(padded, "add a component", "add component",
                "new component", "add a new component")) {
            return new Match(withName(input, "add"));
        }
        if (containsAny(padded, "size", "how big", "how large", "size of",
                "সাইজ")) {
            return new Match(new String[]{"size"});
        }
        if (containsAny(padded, "diff", "compare", "difference between")) {
            return new Match(new String[]{"diff"});
        }
        if (containsAny(padded, "clean", "delete build", "remove build",
                "পরিষ্কার")) {
            return new Match(new String[]{"clean"});
        }
        if (containsAny(padded, "update dependencies", "download dependencies",
                "fetch dependencies", "sync")) {
            return new Match(new String[]{"sync"});
        }
        if (containsAny(padded, "run the tests", "run tests", "run test",
                "test my extension", "test this")) {
            return new Match(new String[]{"test"});
        }
        if (containsAny(padded, "list classes", "show classes",
                "what classes", "list the classes")) {
            return new Match(new String[]{"classes"});
        }
        if (containsAny(padded, "copy blocks", "copy the blocks",
                "copy my blocks")) {
            return new Match(new String[]{"copy"});
        }
        if (containsAny(padded, "outdated", "list dependencies",
                "show dependencies", "my dependencies", "the dependencies")) {
            return new Match(new String[]{"deps", "tree"});
        }
        if (containsAny(padded, "github actions", "ci workflow", "workflow")) {
            return new Match(new String[]{"ci"});
        }
        if (containsAny(padded, "jetify", "androidx", "migrate to androidx")) {
            return new Match(new String[]{"jetify"});
        }
        if (containsAny(padded, "migrate", "convert")) {
            return new Match(migrateArgs(padded));
        }
        if (containsAny(padded, "completion", "autocompletion",
                "shell completion")) {
            return new Match(new String[]{"completion"});
        }
        if (containsAny(padded, "update the tool", "update aixfy",
                "upgrade aixfy", "new version of aixfy", "আপডেট")) {
            // Disabled in the app — the caller shows the disabled
            // message instead of running it.
            return new Match(new String[]{"upgrade"});
        }
        if (containsAny(padded, "what version", "which version",
                "show version", "version of", "ভার্সন")) {
            return new Match(new String[]{"version"});
        }
        if (containsAny(padded, "check", "validate", "verify", "চেক")) {
            return new Match(new String[]{"check"});
        }
        if (containsAny(padded, "build", "compile", "rebuild", "make this",
                "make it", "বিল্ড", "কম্পাইল")) {
            return new Match(new String[]{"build"});
        }
        if (containsAny(padded, "what can you do", "what commands",
                "show me the commands", "list the commands", "how do i",
                "সাহায্য", "হেল্প")) {
            return new Match(new String[]{"help"});
        }
        return null;
    }

    /** Normalises prose for matching; also used by the unit tests. */
    static String normalize(String input) {
        String text = input.toLowerCase(Locale.ROOT).trim();
        text = text.replaceAll("\\s+", " ");
        // Strip one trailing ? ! . (kept singular so "v1.0.0" survives).
        while (text.endsWith("?") || text.endsWith("!") || text.endsWith(".")) {
            text = text.substring(0, text.length() - 1).trim();
        }
        boolean stripped = true;
        while (stripped) {
            stripped = false;
            for (String filler : FILLERS) {
                if (text.startsWith(filler)) {
                    text = text.substring(filler.length()).trim();
                    stripped = true;
                    break;
                }
            }
        }
        return text;
    }

    /**
     * True when the text is a literal CLI invocation: it starts with a
     * command/local word and the rest is empty, flags, or bare CLI
     * arguments (names, paths, files). False when the rest contains a
     * prose word — then the line is English that happens to start with
     * a command word ("build this extension").
     */
    private static boolean isLiteralCommand(String text,
                                            Collection<String> literalFirstWords) {
        String first = firstWord(text);
        if (!isLiteralFirstWord(first, literalFirstWords)) {
            return false;
        }
        String rest = text.substring(first.length()).trim();
        if (rest.isEmpty() || rest.startsWith("-")) {
            return true;
        }
        for (String token : rest.split("\\s+")) {
            for (String prose : PROSE_WORDS) {
                if (prose.equals(token)) {
                    return false;
                }
            }
        }
        return true;
    }

    private static boolean isLiteralFirstWord(String first,
                                              Collection<String> literalFirstWords) {
        if (first == null) {
            return false;
        }
        for (String local : LOCAL_WORDS) {
            if (local.equals(first)) {
                return true;
            }
        }
        if (literalFirstWords != null) {
            for (String name : literalFirstWords) {
                if (name != null && name.equals(first)) {
                    return true;
                }
            }
        }
        // Paths and flags are literal commands, never prose.
        return first.startsWith("/") || first.startsWith("./")
                || first.startsWith("-");
    }

    private static String firstWord(String text) {
        int space = text.indexOf(' ');
        return space < 0 ? text : text.substring(0, space);
    }

    private static boolean containsAny(String padded, String... phrases) {
        for (String phrase : phrases) {
            if (containsPhrase(padded, phrase)) {
                return true;
            }
        }
        return false;
    }

    /**
     * Word-boundary substring match. Single words must match whole
     * words ("build" must not fire inside "rebuild" — that is its own
     * phrase); multi-word phrases match as written. Bengali words
     * have no ASCII word characters, so they match as plain substrings
     * inside the padded text.
     */
    private static boolean containsPhrase(String padded, String phrase) {
        if (phrase.isEmpty()) {
            return false;
        }
        if (WORD_CHARS.matcher(phrase).matches()) {
            return padded.contains(" " + phrase + " ");
        }
        return padded.contains(phrase);
    }

    /**
     * "create ... called Foo" → [create, Foo]; otherwise just [command].
     * Reads the original input (not the lower-cased text) so the name
     * keeps its case.
     */
    private static String[] withName(String input, String command) {
        Matcher m = NAME_AFTER_CALLED.matcher(input);
        if (m.find()) {
            return new String[]{command, m.group(1)};
        }
        return new String[]{command};
    }

    /** "migrate a rush project" → [migrate, rush]; plain "migrate" → [migrate]. */
    private static String[] migrateArgs(String padded) {
        if (padded.contains(" rush ")) {
            return new String[]{"migrate", "rush"};
        }
        if (padded.contains(" fast ")) {
            return new String[]{"migrate", "fast"};
        }
        if (padded.contains(" ai2 ")) {
            return new String[]{"migrate", "ai2"};
        }
        if (padded.contains(" template ")) {
            return new String[]{"migrate", "template"};
        }
        return new String[]{"migrate"};
    }
}
