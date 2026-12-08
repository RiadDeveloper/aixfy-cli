package com.riaddeveloper.aixfy;

import android.content.Context;
import android.util.AttributeSet;
import android.widget.EditText;

/**
 * The editor text field: a plain {@link EditText} that reports cursor
 * moves. {@code EditText} has no selection listener, and the bracket
 * match + current-line highlight need one — hence this tiny subclass
 * instead of polling.
 */
public class CodeEditText extends EditText {

    /** Called on every cursor/selection move (including typing). */
    public interface OnSelectionChangedListener {
        void onSelectionChanged(int selStart, int selEnd);
    }

    private OnSelectionChangedListener selectionListener;

    public CodeEditText(Context context) {
        super(context);
    }

    public CodeEditText(Context context, AttributeSet attrs) {
        super(context, attrs);
    }

    public CodeEditText(Context context, AttributeSet attrs, int defStyleAttr) {
        super(context, attrs, defStyleAttr);
    }

    public void setOnSelectionChangedListener(OnSelectionChangedListener listener) {
        selectionListener = listener;
    }

    @Override
    protected void onSelectionChanged(int selStart, int selEnd) {
        super.onSelectionChanged(selStart, selEnd);
        if (selectionListener != null) {
            selectionListener.onSelectionChanged(selStart, selEnd);
        }
    }
}
