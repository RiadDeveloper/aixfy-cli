package com.riaddeveloper.aixfy;

import android.content.Context;
import android.os.Handler;
import android.os.Looper;
import android.text.Editable;
import android.text.TextWatcher;
import android.view.View;
import android.widget.EditText;
import android.widget.TextView;

/**
 * Auto-save for the editor: when enabled (Settings, default ON), every
 * edit schedules a save after a short idle delay (Settings, default
 * 1s); typing again pushes the save out. The save itself is done by
 * the caller's {@link Saver} — this class only debounces and shows
 * the "Saved" indicator.
 *
 * <p>HOOK FOR THE EDITOR WORKER — wire this into EditorActivity:</p>
 * <pre>
 *   // field:
 *   private AutosaveHelper autosave;
 *
 *   // in onCreate(), after codeEdit is found (keep the existing
 *   // TextWatcher that marks dirty — AutosaveHelper adds its own):
 *   autosave = new AutosaveHelper(this, codeEdit,
 *           findViewById(R.id.txt_save_status),
 *           () -&gt; { saveOpenFile(); return !dirty; });
 *   autosave.attach();
 *
 *   // in saveOpenFile(), after a successful manual save:
 *   autosave.markSaved();
 *
 *   // in onPause(): autosave.saveNow();   // never lose the last keystrokes
 *   // in onDestroy(): autosave.detach();
 * </pre>
 * The {@code Saver} must return true when the file was actually
 * written. With auto-save on, the manual Save button can stay as a
 * fallback — or be hidden once the worker is happy the helper works.
 * When auto-save is off in Settings the helper is inert (edits only
 * mark the file dirty, exactly like today).
 */
public final class AutosaveHelper {

    /** Writes the current editor text to disk. @return true on success. */
    public interface Saver {
        boolean save();
    }

    /** How long the "Saved" pill stays visible after a save. */
    private static final long SAVED_INDICATOR_MS = 1500;

    private final Context context;
    private final EditText editText;
    private final TextView statusView; // nullable — no indicator without it
    private final Saver saver;
    private final Handler handler = new Handler(Looper.getMainLooper());

    private boolean enabled;
    private int delayMs;
    private boolean dirty;
    private boolean attached;

    private final TextWatcher watcher = new TextWatcher() {
        @Override public void beforeTextChanged(CharSequence s, int start, int count, int after) {}
        @Override public void onTextChanged(CharSequence s, int start, int before, int count) {}
        @Override public void afterTextChanged(Editable s) {
            dirty = true;
            hideStatus();
            scheduleSave();
        }
    };

    private final Runnable pendingSave = new Runnable() {
        @Override public void run() {
            saveNow();
        }
    };

    private final Runnable hideStatus = new Runnable() {
        @Override public void run() {
            hideStatus();
        }
    };

    public AutosaveHelper(Context context, EditText editText,
                          TextView statusView, Saver saver) {
        this.context = context;
        this.editText = editText;
        this.statusView = statusView;
        this.saver = saver;
        refreshFromSettings();
    }

    /** Re-reads the enabled flag + delay from Settings (call on resume). */
    public void refreshFromSettings() {
        enabled = AppSettings.getAutoSave(context);
        delayMs = AppSettings.getAutoSaveDelayMs(context);
    }

    /** Starts watching the editor. Call from onCreate. */
    public void attach() {
        if (!attached) {
            editText.addTextChangedListener(watcher);
            attached = true;
        }
    }

    /** Stops watching and drops any pending save. Call from onDestroy. */
    public void detach() {
        if (attached) {
            editText.removeTextChangedListener(watcher);
            handler.removeCallbacks(pendingSave);
            handler.removeCallbacks(hideStatus);
            attached = false;
        }
    }

    /** True when there are edits that have not been saved yet. */
    public boolean isDirty() {
        return dirty;
    }

    /**
     * Call after a manual save (the Save button) so the helper stops
     * treating the file as dirty and does not re-save it.
     */
    public void markSaved() {
        dirty = false;
        handler.removeCallbacks(pendingSave);
    }

    /**
     * The user discarded the edits: cancel any pending save and
     * forget the dirty flag, so a later saveNow() (onPause) does
     * not write the discarded text back to disk.
     */
    public void discardPending() {
        dirty = false;
        handler.removeCallbacks(pendingSave);
        hideStatus();
    }

    /**
     * A programmatic edit (undo/redo, replace) changed the text:
     * mark dirty and (re)schedule the autosave, exactly like a
     * typed edit would through the watcher.
     */
    public void notifyEdited() {
        dirty = true;
        hideStatus();
        scheduleSave();
    }

    /** Saves right now if there is anything unsaved. */
    public void saveNow() {
        handler.removeCallbacks(pendingSave);
        if (!dirty) {
            return;
        }
        if (!enabled) {
            return;
        }
        boolean ok = saver.save();
        if (ok) {
            dirty = false;
            showStatus(R.string.editor_saved);
        } else {
            showStatus(R.string.editor_save_failed);
        }
    }

    private void scheduleSave() {
        handler.removeCallbacks(pendingSave);
        if (enabled && dirty) {
            handler.postDelayed(pendingSave, delayMs);
        }
    }

    private void showStatus(int textRes) {
        if (statusView == null) {
            return;
        }
        statusView.setText(textRes);
        statusView.setVisibility(View.VISIBLE);
        handler.removeCallbacks(hideStatus);
        handler.postDelayed(hideStatus, SAVED_INDICATOR_MS);
    }

    private void hideStatus() {
        if (statusView != null) {
            statusView.setVisibility(View.GONE);
        }
        handler.removeCallbacks(hideStatus);
    }
}
