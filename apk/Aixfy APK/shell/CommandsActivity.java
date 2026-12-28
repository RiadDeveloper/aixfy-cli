package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.Context;
import android.content.res.Configuration;
import android.content.Intent;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.Editable;
import android.text.TextWatcher;
import android.view.View;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.view.ViewGroup;
import android.widget.AdapterView;
import android.widget.BaseAdapter;
import android.widget.EditText;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.util.ArrayList;
import java.util.List;

/**
 * The Commands page (redesign item 6, Stitch Commands screen): a
 * toolbar (back + "Commands"), a search field, a "CLI REFERENCE"
 * label with the matching count, and one card per command — mono
 * teal command name, description, and a copy icon button (which
 * turns into a green check on copy). Every command from
 * {@link CommandCatalog} is kept, with the search filter; the
 * count beside the label is the catalogue size, never a
 * hardcoded number.
 *
 * <p>Data comes from {@link CommandCatalog} (curated from the CLI's
 * own help text — no invented commands). Tapping a row still inserts
 * the command into the terminal (result back to the terminal when
 * opened from it, otherwise pre-filled); the copy button copies the
 * example command to the clipboard instead. Every listed command
 * runs in the app.</p>
 */
public class CommandsActivity extends Activity {

    public static final String EXTRA_WORK_DIR = "com.riaddeveloper.aixfy.WORK_DIR";
    public static final String EXTRA_RETURN_RESULT = "com.riaddeveloper.aixfy.RETURN_RESULT";
    public static final String EXTRA_COMMAND = "com.riaddeveloper.aixfy.COMMAND";

    // Stitch palette.

    private File workDir;
    private boolean returnResult;
    private String themeAtCreate;
    private boolean nightAtCreate;
    private CommandsAdapter adapter;
    private TextView countView;
    private TextView emptyView;

    @Override
    protected void attachBaseContext(Context base) {
        super.attachBaseContext(AppSettings.wrapContext(base));
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        themeAtCreate = AppSettings.getTheme(this);
        nightAtCreate = AppSettings.isNight(this);

        String dir = getIntent().getStringExtra(EXTRA_WORK_DIR);
        workDir = dir != null ? new File(dir) : getFilesDir();
        returnResult = getIntent().getBooleanExtra(EXTRA_RETURN_RESULT, false);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));
        root.setBackgroundColor(Palette.bg);

        // Toolbar: back + Commands.
        LinearLayout toolbar = new LinearLayout(this);
        toolbar.setOrientation(LinearLayout.HORIZONTAL);
        toolbar.setGravity(android.view.Gravity.CENTER_VERTICAL);
        toolbar.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        toolbar.setPadding(dp(16), dp(12), dp(16), dp(8));
        ImageButton backButton = new ImageButton(this);
        backButton.setImageResource(R.drawable.ic_arrow_back);
        backButton.setContentDescription(getString(R.string.back));
        backButton.setBackground(rounded(Palette.card, 12, Palette.border));
        backButton.setColorFilter(Palette.text);
        LinearLayout.LayoutParams backParams =
                new LinearLayout.LayoutParams(dp(42), dp(42));
        backParams.rightMargin = dp(14);
        backButton.setLayoutParams(backParams);
        backButton.setOnClickListener(v -> finish());
        toolbar.addView(backButton);
        TextView title = new TextView(this);
        title.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        title.setText(R.string.commands_title);
        title.setTextSize(21);
        title.setTypeface(android.graphics.Typeface.create(
                "sans-serif-medium", android.graphics.Typeface.NORMAL));
        title.setTextColor(Palette.text);
        toolbar.addView(title);
        root.addView(toolbar);

        // Search field.
        LinearLayout searchRow = new LinearLayout(this);
        searchRow.setOrientation(LinearLayout.HORIZONTAL);
        searchRow.setGravity(android.view.Gravity.CENTER_VERTICAL);
        LinearLayout.LayoutParams searchParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        searchParams.leftMargin = dp(20);
        searchParams.rightMargin = dp(20);
        searchParams.topMargin = dp(6);
        searchRow.setLayoutParams(searchParams);
        searchRow.setBackground(rounded(Palette.card, 14, Palette.primary));
        searchRow.setPadding(dp(12), 0, dp(12), 0);
        ImageView searchIcon = new ImageView(this);
        searchIcon.setImageResource(R.drawable.ic_search);
searchIcon.setColorFilter(Palette.primary);
        searchRow.addView(searchIcon);
        final EditText filter = new EditText(this);
        LinearLayout.LayoutParams filterParams = new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        filterParams.leftMargin = dp(8);
        filter.setLayoutParams(filterParams);
        filter.setBackgroundColor(android.graphics.Color.TRANSPARENT);
        filter.setHint(R.string.commands_filter_hint);
        filter.setSingleLine(true);
        filter.setTextColor(Palette.text);
        filter.setHintTextColor(Palette.muted);
        filter.setTextSize(15);
        searchRow.addView(filter);
        root.addView(searchRow);

        // "CLI REFERENCE" label + mono count.
        LinearLayout labelRow = new LinearLayout(this);
        labelRow.setOrientation(LinearLayout.HORIZONTAL);
        labelRow.setGravity(android.view.Gravity.CENTER_VERTICAL);
        LinearLayout.LayoutParams labelParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        labelParams.leftMargin = dp(20);
        labelParams.rightMargin = dp(20);
        labelParams.topMargin = dp(16);
        labelParams.bottomMargin = dp(8);
        labelRow.setLayoutParams(labelParams);
        TextView label = new TextView(this);
        label.setText(R.string.commands_reference);
        label.setTextAppearance(this, R.style.Text_Aixfy_SectionHeader);
        label.setTextSize(14);
        label.setTextColor(Palette.muted);
        labelRow.addView(label);
        countView = new TextView(this);
        LinearLayout.LayoutParams countParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        countParams.leftMargin = dp(8);
        countView.setLayoutParams(countParams);
        countView.setTypeface(android.graphics.Typeface.MONOSPACE);
        countView.setTextSize(12);
countView.setTextColor(Palette.primary);
        labelRow.addView(countView);
        root.addView(labelRow);

        emptyView = new TextView(this);
        emptyView.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        emptyView.setPadding(dp(16), dp(16), dp(16), dp(16));
        emptyView.setText(R.string.commands_empty);
        emptyView.setTextSize(14);
emptyView.setTextColor(Palette.muted);
        emptyView.setVisibility(View.GONE);
        root.addView(emptyView);

        ListView list = new ListView(this);
        LinearLayout.LayoutParams listParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f);
        list.setLayoutParams(listParams);
        list.setDivider(null);
        list.setDividerHeight(0);
        list.setPadding(dp(20), 0, dp(20), dp(20));
        list.setClipToPadding(false);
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
                    Toasts.show(CommandsActivity.this,
                            entry.disabledReason, Toast.LENGTH_LONG);
                    return;
                }
                pick(entry.exampleCommand());
            }
        });
        root.addView(list);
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
                refreshCount();
            }
        });

        setContentView(root);
        refreshCount();
    }

    @Override
    public void onConfigurationChanged(Configuration newConfig) {
        super.onConfigurationChanged(newConfig);
        // System dark/light toggled while running: uiMode is in
        // configChanges, so Android hands it here instead of
        // destroying the screen under the user.
        AppSettings.onUiModeChanged(this, nightAtCreate, newConfig);
    }

    @Override
    protected void onResume() {
        super.onResume();
        AppSettings.recreateIfThemeChanged(this, themeAtCreate);
    }

    private void refreshCount() {
        int count = adapter.commandCount();
        countView.setText(String.valueOf(count));
        emptyView.setVisibility(count == 0 ? View.VISIBLE : View.GONE);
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

    private GradientDrawable rounded(int color, int radiusDp, int strokeColor) {
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(color);
        bg.setCornerRadius(dp(radiusDp));
        bg.setStroke(dp(1), strokeColor);
        return bg;
    }

    /** Two row types: a group header, or one command card. */
    private static final class CommandsAdapter extends BaseAdapter {

        private static final int TYPE_HEADER = 0;
        private static final int TYPE_COMMAND = 1;

        private final Context context;
        private final List<CommandCatalog.Entry> entries;
        /** Flattened rows (headers as String, commands as Entry). */
        private final List<Object> rows = new ArrayList<>();
        private String filter = "";
        /** Rows that start / end a group card (rounded corners). */
        private final java.util.Set<Integer> groupFirst = new java.util.HashSet<>();
        private final java.util.Set<Integer> groupLast = new java.util.HashSet<>();
        /** Position whose copy button currently shows the green check. */
        private int copiedPosition = -1;
        private final Handler handler = new Handler(Looper.getMainLooper());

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

        int commandCount() {
            int count = 0;
            for (Object row : rows) {
                if (row instanceof CommandCatalog.Entry) {
                    count++;
                }
            }
            return count;
        }

        private void rebuild() {
            rows.clear();
            groupFirst.clear();
            groupLast.clear();
            String lastGroup = null;
            for (CommandCatalog.Entry entry : entries) {
                if (!matches(entry)) {
                    continue;
                }
                if (!entry.group.equals(lastGroup)) {
                    if (!rows.isEmpty()) {
                        groupLast.add(rows.size() - 1);
                    }
                    rows.add(entry.group);
                    groupFirst.add(rows.size());
                    lastGroup = entry.group;
                }
                rows.add(entry);
            }
            if (!rows.isEmpty()) {
                groupLast.add(rows.size() - 1);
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
        public View getView(final int position, View convertView, ViewGroup parent) {
            Object row = rows.get(position);
            if (row instanceof String) {
                TextView header;
                if (convertView instanceof TextView) {
                    header = (TextView) convertView;
                } else {
                    header = new TextView(context);
                    header.setPadding(dp(2), dp(18), dp(0), dp(8));
                    header.setTextSize(14);
                }
                header.setTextAppearance(context, R.style.Text_Aixfy_SectionHeader);
                header.setTextColor(Palette.muted);
                header.setText((String) row);
                return header;
            }
            final CommandCatalog.Entry entry = (CommandCatalog.Entry) row;
            // Cards are rebuilt (no convertView reuse): the copy button
            // carries per-row state and the list is small.
            LinearLayout layout = new LinearLayout(context);
            layout.setOrientation(LinearLayout.VERTICAL);
            // One card per group: only the end rows get round corners.
            GradientDrawable cardBg = new GradientDrawable();
            cardBg.setColor(Palette.card);
            float r = dp(18);
            boolean first = groupFirst.contains(position);
            boolean last = groupLast.contains(position);
            cardBg.setCornerRadii(new float[]{
                    first ? r : 0, first ? r : 0, first ? r : 0, first ? r : 0,
                    last ? r : 0, last ? r : 0, last ? r : 0, last ? r : 0});
            cardBg.setStroke(dp(1), Palette.border);
            layout.setBackground(cardBg);
            layout.setPadding(dp(16), dp(13), dp(12), dp(13));
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT);
            layout.setLayoutParams(params);

            LinearLayout top = new LinearLayout(context);
            top.setOrientation(LinearLayout.HORIZONTAL);
            top.setGravity(android.view.Gravity.CENTER_VERTICAL);
            top.setLayoutParams(new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT));
            layout.addView(top);
            ImageView icon = new ImageView(context);
            icon.setImageResource(groupIcon(entry.group));
            icon.setColorFilter(entry.disabledInApp ? Palette.muted : Palette.primary);
            LinearLayout.LayoutParams iconParams =
                    new LinearLayout.LayoutParams(dp(21), dp(21));
            iconParams.rightMargin = dp(13);
            icon.setLayoutParams(iconParams);
            top.addView(icon);
            TextView nameView = new TextView(context);
            nameView.setLayoutParams(new LinearLayout.LayoutParams(0,
                    ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
            nameView.setTypeface(Typeface.create(
                    "sans-serif-medium", Typeface.NORMAL));
            nameView.setTextSize(15);
            nameView.setText("aixfy " + entry.name);
            nameView.setTextColor(entry.disabledInApp ? Palette.muted : Palette.text);
            top.addView(nameView);
            ImageButton copyButton = new ImageButton(context);
            boolean copied = position == copiedPosition;
            copyButton.setImageResource(copied
                    ? R.drawable.ic_check_circle : R.drawable.ic_copy);
            copyButton.setBackgroundColor(android.graphics.Color.TRANSPARENT);
            copyButton.setColorFilter(copied ? Palette.success : Palette.muted);
            copyButton.setContentDescription(context.getString(copied
                    ? R.string.commands_copied : R.string.commands_copy));
            copyButton.setOnClickListener(new View.OnClickListener() {
                @Override
                public void onClick(View v) {
                    if (entry.disabledInApp) {
                        Toasts.show(context, entry.disabledReason,
                                Toast.LENGTH_LONG);
                        return;
                    }
                    CliBridge.copyToClipboard(context, entry.exampleCommand());
                    copiedPosition = position;
                    notifyDataSetChanged();
                    Toasts.show(context, R.string.commands_copied,
                            Toast.LENGTH_SHORT);
                    handler.postDelayed(new Runnable() {
                        @Override
                        public void run() {
                            if (copiedPosition == position) {
                                copiedPosition = -1;
                                notifyDataSetChanged();
                            }
                        }
                    }, 1500);
                }
            });
            top.addView(copyButton);

            TextView descView = new TextView(context);
            descView.setTextSize(13);
            descView.setText(entry.description);
            descView.setTextColor(Palette.muted);
            LinearLayout.LayoutParams descParams = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT);
            descParams.leftMargin = dp(34);
            descParams.topMargin = dp(3);
            descView.setLayoutParams(descParams);
            layout.addView(descView);
            String detail = entry.disabledInApp
                    ? entry.disabledReason
                    : "e.g. " + entry.exampleCommand()
                    + (entry.flags.isEmpty() ? "" : "\n" + entry.flags);
            TextView flagsView = new TextView(context);
            flagsView.setTypeface(android.graphics.Typeface.MONOSPACE);
            flagsView.setTextSize(12);
            flagsView.setText(detail);
            flagsView.setTextColor(Palette.primary);
            flagsView.setAlpha(entry.disabledInApp ? 0.5f : 0.75f);
            LinearLayout.LayoutParams flagsParams = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT);
            flagsParams.leftMargin = dp(34);
            flagsParams.topMargin = dp(4);
            flagsView.setLayoutParams(flagsParams);
            layout.addView(flagsView);
            layout.setAlpha(entry.disabledInApp ? 0.6f : 1f);
            if (!last) {
                View divider = new View(context);
                LinearLayout.LayoutParams dividerParams =
                        new LinearLayout.LayoutParams(
                                ViewGroup.LayoutParams.MATCH_PARENT, dp(1));
                dividerParams.leftMargin = dp(34);
                dividerParams.topMargin = dp(13);
                divider.setLayoutParams(dividerParams);
                divider.setBackgroundColor(Palette.border);
                layout.addView(divider);
            }
            return layout;
        }

        private int groupIcon(String group) {
            if (CommandCatalog.GROUP_BUILD.equals(group)) {
                return R.drawable.ic_play;
            }
            if (CommandCatalog.GROUP_PROJECT.equals(group)) {
                return R.drawable.ic_folder;
            }
            if (CommandCatalog.GROUP_TOOLING.equals(group)) {
                return R.drawable.ic_tune;
            }
            return R.drawable.ic_terminal;
        }

        private int dp(int value) {
            float density = context.getResources().getDisplayMetrics().density;
            return Math.round(value * density);
        }
    }
}
