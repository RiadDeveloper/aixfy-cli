package com.riaddeveloper.aixfy;

import java.io.File;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;

/**
 * The bridge between build output and the editor's Problems panel.
 *
 * <p>The editor cannot see the terminal's CLI output directly — the
 * build runs in {@code TerminalActivity}, the panel lives in
 * {@code EditorActivity}. This tiny static store is the hook between
 * them:</p>
 *
 * <pre>
 * // HOOK FOR THE TERMINAL WORKER — in TerminalActivity, when a
 * // build/check command exits, collect its output and publish it:
 * List&lt;ProblemParser.Problem&gt; problems =
 *         ProblemParser.parse(collectedOutput, workDir);
 * ProblemStore.publish(workDir, problems);
 * </pre>
 *
 * <p>{@code EditorActivity} subscribes in {@code onResume} and shows
 * the panel whenever problems arrive for its project. Publishing an
 * empty list clears the panel (a clean build). Until the terminal
 * worker wires the call in, the panel is fed by the editor's own
 * Check button (which runs {@code aixfy check} on the built .aix) —
 * the parser and panel work either way.</p>
 */
public final class ProblemStore {

    private ProblemStore() {}

    /** Called when new problems are published for a project. */
    public interface Listener {
        void onProblems(File projectDir, List<ProblemParser.Problem> problems);
    }

    private static final List<Listener> LISTENERS = new CopyOnWriteArrayList<>();
    private static File lastProjectDir;
    private static List<ProblemParser.Problem> lastProblems = Collections.emptyList();

    /** Publish the problems from one finished command run. */
    public static void publish(File projectDir, List<ProblemParser.Problem> problems) {
        lastProjectDir = projectDir;
        lastProblems = problems != null
                ? new ArrayList<>(problems) : Collections.<ProblemParser.Problem>emptyList();
        for (Listener listener : LISTENERS) {
            listener.onProblems(projectDir, lastProblems);
        }
    }

    /** The most recent problems for a project (empty when none published). */
    public static List<ProblemParser.Problem> getLast(File projectDir) {
        if (projectDir == null || lastProjectDir == null
                || !lastProjectDir.equals(projectDir)) {
            return Collections.emptyList();
        }
        return new ArrayList<>(lastProblems);
    }

    /** True when a result (even an empty/clean one) was published for this project. */
    public static boolean hasLast(File projectDir) {
        return projectDir != null && lastProjectDir != null
                && lastProjectDir.equals(projectDir);
    }

    public static void addListener(Listener listener) {
        if (listener != null && !LISTENERS.contains(listener)) {
            LISTENERS.add(listener);
        }
    }

    public static void removeListener(Listener listener) {
        LISTENERS.remove(listener);
    }
}
