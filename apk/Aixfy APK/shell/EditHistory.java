package com.riaddeveloper.aixfy;

import java.util.ArrayDeque;
import java.util.Deque;

/**
 * Undo / redo for the editor, as whole-text snapshots. The stock
 * {@code EditText} undo is unreliable on touch keyboards and has no UI,
 * so the editor keeps its own stacks behind the Undo / Redo buttons.
 *
 * <p>Bounded: at most {@link #MAX_STATES} states, and snapshots stop
 * entirely above {@link #MAX_TEXT_CHARS} (a 1 MB file would otherwise
 * eat memory on every keystroke). The editor disables the buttons when
 * the history is empty or capped out.</p>
 */
public final class EditHistory {

    /** How many undo steps are kept. */
    public static final int MAX_STATES = 50;
    /** Above this text size no snapshots are kept at all. */
    public static final int MAX_TEXT_CHARS = 200_000;

    /** One saved editor state: the text plus where the cursor was. */
    public static final class State {
        public final String text;
        public final int selection;

        public State(String text, int selection) {
            this.text = text;
            this.selection = selection;
        }
    }

    private final Deque<State> undoStack = new ArrayDeque<>();
    private final Deque<State> redoStack = new ArrayDeque<>();
    private boolean capped;

    /** Records the state the editor is about to leave. Call before an edit. */
    public void push(String text, int selection) {
        if (capped || text.length() > MAX_TEXT_CHARS) {
            capped = text.length() > MAX_TEXT_CHARS;
            return;
        }
        if (!undoStack.isEmpty()) {
            State top = undoStack.peek();
            if (top != null && top.text.equals(text)) {
                return; // no change since the last snapshot
            }
        }
        undoStack.push(new State(text, selection));
        while (undoStack.size() > MAX_STATES) {
            undoStack.removeLast();
        }
        redoStack.clear();
    }

    public boolean canUndo() {
        return !undoStack.isEmpty();
    }

    public boolean canRedo() {
        return !redoStack.isEmpty();
    }

    /** True while the file is too big for snapshots. */
    public boolean isCapped() {
        return capped;
    }

    /**
     * Pops the last state onto the redo stack and returns it, or null
     * when there is nothing to undo. The caller restores the text.
     */
    public State undo(String currentText, int currentSelection) {
        if (undoStack.isEmpty()) {
            return null;
        }
        redoStack.push(new State(currentText, currentSelection));
        return undoStack.pop();
    }

    public State redo(String currentText, int currentSelection) {
        if (redoStack.isEmpty()) {
            return null;
        }
        undoStack.push(new State(currentText, currentSelection));
        return redoStack.pop();
    }

    public void clear() {
        undoStack.clear();
        redoStack.clear();
        capped = false;
    }
}
