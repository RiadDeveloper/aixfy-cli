package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;
import android.os.Bundle;
import android.text.Editable;
import android.text.TextWatcher;
import android.view.View;
import android.view.ViewGroup;
import android.widget.AdapterView;
import android.widget.BaseAdapter;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.util.ArrayList;
import java.util.List;

/**
 * The Commands page (redesign item 6): every {@code aixfy} command
 * with what it does, its most useful flags and an example — the
 * replacement for the old bottom suggestion buttons in the terminal,
 * which the user explicitly did not want.
 *
 * <p>Data comes from {@link CommandCatalog} (curated from the CLI's
 * own help text — no invented commands). Tapping an enabled command
 * inserts it into the terminal input: when opened from the terminal
 * (with {@link #EXTRA_RETURN_RESULT}) the command is returned as the
 * activity result; otherwise the terminal opens with it pre-filled.
 * Disabled commands ({@code upgrade}, {@code uninstall}, {@code ide})
 * are shown greyed with the reason and cannot be picked.</p>
 */
public class CommandsActivity extends Activity {

    public static final String EXTRA_WORK_DIR = "com.riaddeveloper.aixfy.WORK_DIR";
    public static final String EXTRA_RETURN_RESULT = "com.riaddeveloper.aixfy.RETURN_RESULT";
    public static final String EXTRA_COMMAND = "com.riaddeveloper.aixfy.COMMAND";

    private File workDir;
    private boolean returnResult;
    private String themeAtCreate;
    private CommandsAdapter adapter;

    @Override
    protected void attachBaseContext(Context base) {
        super.attachBaseContext(AppSettings.wrapContext(base));
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        themeAtCreate = AppSettings.getTheme(this);

        String dir = getIntent().getStringExtra(EXTRA_WORK_DIR);
        workDir = dir != null ? new File(dir) : getFilesDir();
        returnResult = getIntent().getBooleanExtra(EXTRA_RETURN_RESULT, false);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));

        TextView title = new TextView(this);
        title.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        int pad = dp(16);
        title.setPadding(pad, pad, pad, dp(4));
        title.setText(R.string.commands_title);
        title.setTextSize(22);
        root.addView(title);

        TextView hint = new TextView(this);
        hint.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        hint.setPadding(pad, 0, pad, dp(8));
        hint.setText(R.string.commands_hint);
        hint.setTextSize(14);
        root.addView(hint);

        final EditText filter = new EditText(this);
        filter.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        filter.setHint(R.string.commands_filter_hint);
        filter.setSingleLine(true);
        filter.addTextChangedListener(new TextWatcher() {
            @Override
            public void beforeTextChanged(CharSequence s, int start, int count, int after) {
            }

            @Override
            public void onTextChanged(CharSequence s, int start, int before, int count) {
            }

            @Override
            public void afterTextChanged(Editable s) {
                adapter.setFilter(s.toString());
            }
        });
        root.addView(filter);

        ListView list = new ListView(this);
        list.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        adapter = new CommandsAdapter(this, CommandCatalog.all());
        list.setAdapter(adapter);
        list.setOnItemClickListener(new AdapterView.OnItemClickListener() {
            @Override
            public void onItemClick(AdapterView<?> parent, View view,
                                    int position, long id) {
                Object item = adapter.getItem(position);
                if (!(item instanceof CommandCatalog.Entry)) {
                    return; // group header — not tappable
                }
                CommandCatalog.Entry entry = (CommandCatalog.Entry) item;
                if (entry.disabledInApp) {
                    Toast.makeText(CommandsActivity.this,
                            entry.disabledReason, Toast.LENGTH_LONG).show();
                    return;
                }
                pick(entry.exampleCommand());
            }
        });
        root.addView(list);

        setContentView(root);
    }

    @Override
    protected void onResume() {
        super.onResume();
        AppSettings.recreateIfThemeChanged(this, themeAtCreate);
    }

    /** Hands the picked command back to the terminal (or opens it). */
    private void pick(String command) {
        if (returnResult) {
            Intent result = new Intent();
            result.putExtra(EXTRA_COMMAND, command);
            setResult(RESULT_OK, result);
            finish();
        } else {
            TerminalActivity.startWithPrefill(this, workDir, command);
        }
    }

    private int dp(int value) {
        float density = getResources().getDisplayMetrics().density;
        return Math.round(value * density);
    }

    /** Two row types: a group header, or one command entry. */
    private static final class CommandsAdapter extends BaseAdapter {

        private static final int TYPE_HEADER = 0;
        private static final int TYPE_COMMAND = 1;

        private final Context context;
        private final List<CommandCatalog.Entry> entries;
        /** Flattened rows (headers as String, commands as Entry). */
        private final List<Object> rows = new ArrayList<>();
        private String filter = "";

        CommandsAdapter(Context context, List<CommandCatalog.Entry> entries) {
            this.context = context;
            this.entries = entries;
            rebuild();
        }

        void setFilter(String query) {
            filter = query == null ? "" : query.trim().toLowerCase(java.util.Locale.ROOT);
            rebuild();
            notifyDataSetChanged();
        }

        private void rebuild() {
            rows.clear();
            String lastGroup = null;
            for (CommandCatalog.Entry entry : entries) {
                if (!matches(entry)) {
                    continue;
                }
                if (!entry.group.equals(lastGroup)) {
                    rows.add(entry.group);
                    lastGroup = entry.group;
                }
                rows.add(entry);
            }
        }

        private boolean matches(CommandCatalog.Entry entry) {
            if (filter.isEmpty()) {
                return true;
            }
            String haystack = (entry.name + " " + entry.description + " "
                    + entry.example).toLowerCase(java.util.Locale.ROOT);
            return haystack.contains(filter);
        }

        @Override
        public int getCount() {
            return rows.size();
        }

        @Override
        public Object getItem(int position) {
            return rows.get(position);
        }

        @Override
        public long getItemId(int position) {
            return position;
        }

        @Override
        public int getViewTypeCount() {
            return 2;
        }

        @Override
        public int getItemViewType(int position) {
            return rows.get(position) instanceof String ? TYPE_HEADER : TYPE_COMMAND;
        }

        @Override
        public boolean isEnabled(int position) {
            return rows.get(position) instanceof CommandCatalog.Entry;
        }

        @Override
        public View getView(int position, View convertView, ViewGroup parent) {
            Object row = rows.get(position);
            if (row instanceof String) {
                TextView header;
                if (convertView instanceof TextView) {
                    header = (TextView) convertView;
                } else {
                    header = new TextView(context);
                    header.setPadding(dp(16), dp(16), dp(16), dp(4));
                    header.setTextSize(13);
                    header.setAllCaps(true);
                }
                header.setText((String) row);
                return header;
            }
            CommandCatalog.Entry entry = (CommandCatalog.Entry) row;
            LinearLayout layout;
            TextView nameView;
            TextView descView;
            TextView flagsView;
            if (convertView instanceof LinearLayout) {
                layout = (LinearLayout) convertView;
                nameView = (TextView) layout.getChildAt(0);
                descView = (TextView) layout.getChildAt(1);
                flagsView = (TextView) layout.getChildAt(2);
            } else {
                layout = new LinearLayout(context);
                layout.setOrientation(LinearLayout.VERTICAL);
                layout.setPadding(dp(16), dp(8), dp(16), dp(8));
                nameView = new TextView(context);
                nameView.setTypeface(android.graphics.Typeface.MONOSPACE);
                nameView.setTextSize(16);
                layout.addView(nameView);
                descView = new TextView(context);
                descView.setTextSize(14);
                layout.addView(descView);
                flagsView = new TextView(context);
                flagsView.setTypeface(android.graphics.Typeface.MONOSPACE);
                flagsView.setTextSize(13);
                layout.addView(flagsView);
            }
            nameView.setText("aixfy " + entry.name);
            nameView.setAlpha(entry.disabledInApp ? 0.5f : 1f);
            descView.setText(entry.description);
            descView.setAlpha(entry.disabledInApp ? 0.5f : 1f);
            String detail = entry.disabledInApp
                    ? entry.disabledReason
                    : "e.g. " + entry.exampleCommand()
                    + (entry.flags.isEmpty() ? "" : "\n" + entry.flags);
            flagsView.setText(detail);
            flagsView.setAlpha(entry.disabledInApp ? 0.5f : 0.8f);
            return layout;
        }

        private int dp(int value) {
            float density = context.getResources().getDisplayMetrics().density;
            return Math.round(value * density);
        }
    }
}
