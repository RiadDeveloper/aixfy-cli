package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.Context;
import android.content.res.Configuration;
import android.content.Intent;
import android.net.Uri;
import android.os.Bundle;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.util.TypedValue;
import android.view.View;
import android.widget.Button;
import android.widget.ProgressBar;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.text.DecimalFormat;
import java.util.Locale;

/**
 * Migrate screen (Stitch Migrate Project, 2026-12-09): pick a project
 * ZIP, show the detected format (aixfy / Rush / Fast), conversion
 * progress with a step checklist, and a success card with "Open
 * project". The migration itself is unchanged — it reuses
 * {@link ProjectImport} (unzip + detect + direct import) and the
 * CLI's {@code migrate} for Rush / Fast / AI2 / template, exactly as
 * the old homepage flow did; only the UI around it is new.
 *
 * <p>Format grid: the detected format is highlighted; template/AI2
 * highlight none of the three (they are not aixfy/Rush/Fast) and the
 * detected marker file ("build.xml") shows on the right instead.</p>
 */
public class MigrateActivity extends Activity {

    private String themeAtCreate;
    private boolean nightAtCreate;

    public static final String EXTRA_PROJECTS_DIR = "com.riaddeveloper.aixfy.PROJECTS_DIR";

    private static final int REQ_MIGRATE_PICK = 2001;

    /** Opens the Migrate screen for the projects folder. */
    public static void start(Context context, File projectsDir) {
        Intent intent = new Intent(context, MigrateActivity.class);
        intent.putExtra(EXTRA_PROJECTS_DIR, projectsDir.getAbsolutePath());
        context.startActivity(intent);
    }

    // Stitch palette.

    private File projectsDir;
    private TextView archiveNameView;
    private TextView archiveSizeView;
    private TextView detectedFileView;
    private Button formatAixfyButton;
    private Button formatRushButton;
    private Button formatFastButton;
    private TextView percentView;
    private ProgressBar progressBar;
    private TextView step1View;
    private TextView step2View;
    private TextView step3View;
    private View successCard;
    private TextView savedToView;
    private File destProjectDir;
    /** Picker already launched (survives recreation — see onCreate). */
    private boolean pickerLaunched;
    /** One migration at a time, whatever the taps do. */
    private final java.util.concurrent.atomic.AtomicBoolean migrating =
            new java.util.concurrent.atomic.AtomicBoolean(false);
    private static final long MAX_ZIP_BYTES = 200L * 1024 * 1024;

    @Override
    protected void attachBaseContext(Context base) {
        super.attachBaseContext(AppSettings.wrapContext(base));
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

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        themeAtCreate = AppSettings.getTheme(this);
        nightAtCreate = AppSettings.isNight(this);
        String dirPath = getIntent().getStringExtra(EXTRA_PROJECTS_DIR);
        if (dirPath == null || dirPath.isEmpty()) {
            Toasts.show(this, R.string.migrate_failed, Toast.LENGTH_LONG);
            finish();
            return;
        }
        projectsDir = new File(dirPath);
        setContentView(R.layout.activity_migrate);
        archiveNameView = findViewById(R.id.txt_archive_name);
        archiveSizeView = findViewById(R.id.txt_archive_size);
        detectedFileView = findViewById(R.id.txt_detected_file);
        formatAixfyButton = findViewById(R.id.btn_format_aixfy);
        formatRushButton = findViewById(R.id.btn_format_rush);
        formatFastButton = findViewById(R.id.btn_format_fast);
        percentView = findViewById(R.id.txt_convert_percent);
        progressBar = findViewById(R.id.progress_convert);
        step1View = findViewById(R.id.txt_step_1);
        step2View = findViewById(R.id.txt_step_2);
        step3View = findViewById(R.id.txt_step_3);
        successCard = findViewById(R.id.card_success);
        savedToView = findViewById(R.id.txt_saved_to);
        findViewById(R.id.btn_back).setOnClickListener(v -> finish());
        findViewById(R.id.btn_change_archive).setOnClickListener(v -> openPicker());
        findViewById(R.id.btn_open_project).setOnClickListener(v -> {
            if (destProjectDir != null) {
                EditorActivity.start(this, destProjectDir);
                finish();
            }
        });
        styleCards();
        setConvertProgress(0);
        // Recreation guard: a process death while the picker (or
        // the migration) is in flight recreates this activity;
        // launching the picker again would stack a second one
        // and lose the first result. Restore the finished state
        // when there is one, and only auto-open the picker on a
        // genuinely fresh start.
        if (savedInstanceState != null) {
            pickerLaunched = savedInstanceState.getBoolean("pickerLaunched");
            String dest = savedInstanceState.getString("destProjectDir");
            if (dest != null) {
                destProjectDir = new File(dest);
                savedToView.setText(getString(R.string.migrate_saved_to,
                        destProjectDir.getName()));
                successCard.setVisibility(View.VISIBLE);
                setConvertProgress(100);
            }
        }
        if (!pickerLaunched && destProjectDir == null) {
            openPicker();
        }
    }

    @Override
    protected void onSaveInstanceState(Bundle outState) {
        super.onSaveInstanceState(outState);
        outState.putBoolean("pickerLaunched", pickerLaunched);
        if (destProjectDir != null) {
            outState.putString("destProjectDir",
                    destProjectDir.getAbsolutePath());
        }
    }

    /** Rounded dark cards, amber note, big teal Open button. */
    private void styleCards() {
        findViewById(R.id.card_archive)
                .setBackground(rounded(Palette.card, 18, Palette.border));
        findViewById(R.id.card_steps)
                .setBackground(rounded(Palette.card, 18, Palette.border));
        successCard.setBackground(rounded(Palette.card, 18, Palette.border));
        findViewById(R.id.txt_migrate_note)
                .setBackground(rounded(Palette.warningContainer, 16, Palette.warning));
        Button change = findViewById(R.id.btn_change_archive);
        change.setBackground(rounded(Palette.elevated, 999, Palette.border));
        change.setTextColor(Palette.primary);
        change.setAllCaps(false);
        Button open = findViewById(R.id.btn_open_project);
        open.setBackground(rounded(Palette.primary, 16, Palette.primary));
        open.setTextColor(Palette.onPrimary);
        open.setTextSize(TypedValue.COMPLEX_UNIT_SP, 16);
        open.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        open.setAllCaps(false);
        open.setMinHeight(dp(56));
    }

    private GradientDrawable rounded(int color, int radiusDp, int strokeColor) {
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(color);
        bg.setCornerRadius(dp(radiusDp));
        bg.setStroke(dp(1), strokeColor);
        return bg;
    }

    private int dp(int value) {
        return Math.round(TypedValue.applyDimension(
                TypedValue.COMPLEX_UNIT_DIP, value,
                getResources().getDisplayMetrics()));
    }

    private void openPicker() {
        if (migrating.get()) {
            Toasts.show(this, R.string.migrate_running_wait,
                    Toast.LENGTH_SHORT);
            return;
        }
        pickerLaunched = true;
        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        // ZIPs arrive with many MIME labels depending on the
        // app that saved them; accept the whole family.
        intent.setType("*/*");
        intent.putExtra(Intent.EXTRA_MIME_TYPES, new String[]{
                "application/zip",
                "application/x-zip-compressed",
                "application/x-zip",
                "multipart/x-zip"});
        startActivityForResult(intent, REQ_MIGRATE_PICK);
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == REQ_MIGRATE_PICK) {
            if (resultCode == RESULT_OK && data != null && data.getData() != null) {
                runMigrate(data.getData());
            } else if (destProjectDir == null && !migrating.get()) {
                finish();
            }
            // Cancelling a re-pick after a success stays on the
            // success screen instead of closing it.
        }
    }

    /** Runs the import on a background thread, driving the checklist. */
    private void runMigrate(final Uri zipUri) {
        if (!migrating.compareAndSet(false, true)) {
            Toasts.show(this, R.string.migrate_running_wait,
                    Toast.LENGTH_SHORT);
            return;
        }
        resetUiForRun();
        final StringBuilder migrateOutput = new StringBuilder();
        new Thread(() -> {
            String error = null;
            File tmpZip = null;
            File stageDir = null;
            File destDir = null;
            File importedDir = null;
            ProjectImport.Format format = null;
            try {
                tmpZip = new File(getCacheDir(),
                        "aixfy-migrate-" + System.currentTimeMillis() + ".zip");
                try (InputStream in = getContentResolver().openInputStream(zipUri);
                     OutputStream out = new FileOutputStream(tmpZip)) {
                    if (in == null) {
                        throw new IOException("Could not read the picked file.");
                    }
                    byte[] buf = new byte[8192];
                    int n;
                    long copied = 0;
                    while ((n = in.read(buf)) > 0) {
                        copied += n;
                        if (copied > MAX_ZIP_BYTES) {
                            throw new IOException(
                                    getString(R.string.migrate_too_big));
                        }
                        out.write(buf, 0, n);
                    }
                }
                final String zipName = zipUri.getLastPathSegment();
                final long zipBytes = tmpZip.length();
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) {
                        return;
                    }
                    archiveNameView.setText(zipName != null ? zipName : "project.zip");
                    archiveSizeView.setText(formatBytes(zipBytes) + " · "
                            + getString(R.string.migrate_ready));
                });
                stageDir = new File(getCacheDir(),
                        "aixfy-migrate-" + System.currentTimeMillis());
                ProjectImport.unzip(tmpZip, stageDir);
                setStepDone(step1View, true);
                setConvertProgress(33);
                File root = ProjectImport.unwrapSingleTopDir(stageDir);
                ProjectImport.Detection detection = ProjectImport.detect(root);
                format = detection.format;
                final ProjectImport.Format doneFormat = format;
                runOnUiThread(() -> {
                    if (!isFinishing() && !isDestroyed()) {
                        showFormat(doneFormat);
                    }
                });
                if (format == ProjectImport.Format.UNKNOWN) {
                    error = detection.reason;
                } else {
                    String name = ProjectImport.suggestName(root, format);
                    destDir = ProjectImport.uniqueDir(projectsDir, name);
                    if (format == ProjectImport.Format.AIXFY) {
                        error = ProjectImport.importAixfy(root, destDir);
                        if (error == null) {
                            importedDir = destDir;
                            destDir = null; // imported — keep it
                            setStepDone(step2View, true);
                            setStepDone(step3View, true);
                            setConvertProgress(100);
                        }
                    } else if (format == ProjectImport.Format.SOURCE_TREE) {
                        error = ProjectImport.importSourceTree(root, destDir, name);
                        if (error == null) {
                            importedDir = destDir;
                            destDir = null; // imported — keep it
                            setStepDone(step2View, true);
                            setStepDone(step3View, true);
                            setConvertProgress(100);
                        }
                    } else {
                        // Rush / Fast / AI2 / template: stage the tree
                        // as the project, then let the CLI convert it
                        // in place (runCliMigrate blocks until it exits).
                        setStepText(step2View, R.string.migrate_stage);
                        if (!ProjectImport.moveDir(root, destDir)) {
                            error = getString(R.string.migrate_failed);
                        } else {
                            final File projectDir = destDir;
                            importedDir = destDir;
                            destDir = null; // owned by the migrate run now
                            setStepDone(step2View, true);
                            setConvertProgress(66);
                            String migrateError = runCliMigrate(format, projectDir,
                                    line -> migrateOutput.append(line).append('\n'));
                            if (migrateError != null) {
                                ProjectImport.deleteTree(projectDir);
                                error = migrateError;
                            } else {
                                setStepDone(step3View, true);
                                setConvertProgress(100);
                            }
                        }
                    }
                    if (error == null) {
                        // The exact folder uniqueDir picked (it may
                        // have suffixed the name) — kept directly,
                        // never re-guessed by prefix + newest mtime,
                        // which could name somebody else's project.
                        destProjectDir = importedDir;
                    }
                }
            } catch (IOException | RuntimeException e) {
                error = e.getMessage() != null ? e.getMessage()
                        : getString(R.string.migrate_failed);
            } finally {
                if (tmpZip != null) {
                    tmpZip.delete();
                }
                if (stageDir != null) {
                    ProjectImport.deleteTree(stageDir);
                }
                if (destDir != null) {
                    // A failed direct import leaves a half-written
                    // project behind — remove it, the ZIP is untouched.
                    ProjectImport.deleteTree(destDir);
                }
            }
            final String failure = error;
            final ProjectImport.Format doneFormat = format;
            migrating.set(false);
            runOnUiThread(() -> {
                if (isFinishing() || isDestroyed()) {
                    return;
                }
                if (failure == null && destProjectDir != null) {
                    savedToView.setText(getString(R.string.migrate_saved_to,
                            destProjectDir.getName()));
                    successCard.setVisibility(View.VISIBLE);
                    Toasts.show(MigrateActivity.this,
                            R.string.migrate_done, Toast.LENGTH_SHORT);
                } else {
                    showMigrateError(failure != null ? failure
                            : getString(R.string.migrate_failed), doneFormat);
                }
            });
        }, "aixfy-migrate").start();
    }

    /**
     * Runs the CLI's {@code migrate} over an already-staged project
     * dir and blocks until it exits. Returns null on success, else a
     * human error (the last lines of the CLI's output).
     */
    private String runCliMigrate(ProjectImport.Format format, File projectDir,
                                 MigrateOutput outputListener) {
        final String[] args;
        switch (format) {
            case RUSH:
                args = new String[]{"migrate", "rush", projectDir.getAbsolutePath()};
                break;
            case FAST:
                args = new String[]{"migrate", "fast", projectDir.getAbsolutePath()};
                break;
            case TEMPLATE:
            case AI2: {
                String[] pair = ProjectImport.findTemplatePair(projectDir);
                if (pair == null) {
                    return getString(R.string.migrate_failed);
                }
                args = new String[]{"migrate",
                        format == ProjectImport.Format.TEMPLATE ? "template" : "ai2",
                        pair[0], pair[1]};
                break;
            }
            default:
                return getString(R.string.migrate_failed);
        }
        final Object lock = new Object();
        final int[] exitCode = {-1};
        final StringBuilder output = new StringBuilder();
        CliBridge.runCli(this, args, projectDir, new CliBridge.CliListener() {
            @Override
            public void onOutput(String line) {
                output.append(line).append('\n');
                outputListener.onLine(line);
            }

            @Override
            public void onExit(int code) {
                synchronized (lock) {
                    exitCode[0] = code;
                    lock.notifyAll();
                }
            }
        });
        synchronized (lock) {
            while (exitCode[0] < 0) {
                try {
                    lock.wait();
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    return getString(R.string.migrate_failed);
                }
            }
        }
        if (exitCode[0] == 0) {
            return null;
        }
        String tail = lastLines(output.toString(), 8);
        return getString(R.string.migrate_cli_failed, exitCode[0])
                + (tail.isEmpty() ? "" : "\n\n" + tail);
    }

    /** One output line from a {@code migrate} run. */
    interface MigrateOutput {
        void onLine(String line);
    }

    private static String lastLines(String text, int count) {
        if (text == null || text.isEmpty()) {
            return "";
        }
        String[] lines = text.split("\n");
        int start = Math.max(0, lines.length - count);
        StringBuilder out = new StringBuilder();
        for (int i = start; i < lines.length; i++) {
            if (out.length() > 0) {
                out.append('\n');
            }
            out.append(lines[i]);
        }
        return out.toString();
    }

    private void showMigrateError(String reason, ProjectImport.Format format) {
        String title = getString(R.string.migrate_failed_title);
        String body = reason;
        if (format == ProjectImport.Format.UNKNOWN) {
            body = reason + "\n\n" + getString(R.string.migrate_formats);
        }
        Dialogs.showConfirm(this, title, body,
                getString(android.R.string.ok), false, this::finish);
    }

    /** Fresh screen for a new run: no stale success, steps or format. */
    private void resetUiForRun() {
        destProjectDir = null;
        successCard.setVisibility(View.GONE);
        archiveNameView.setText(R.string.migrate_pick);
        archiveSizeView.setText("");
        detectedFileView.setText("");
        setFormatButton(formatAixfyButton, false);
        setFormatButton(formatRushButton, false);
        setFormatButton(formatFastButton, false);
        step1View.setText(R.string.migrate_extract);
        step2View.setText(R.string.migrate_import);
        step3View.setText(R.string.migrate_cli);
        int muted = Palette.muted;
        step1View.setTextColor(muted);
        step2View.setTextColor(muted);
        step3View.setTextColor(muted);
        styleCards();
        setConvertProgress(0);
    }

    // ------------------------------------------------------------------
    // Screen state
    // ------------------------------------------------------------------

    /** Highlights the detected format in the 3-way grid + marker file. */
    private void showFormat(ProjectImport.Format format) {
        String marker;
        switch (format) {
            case AIXFY:
                marker = "aixfy.yml";
                break;
            case RUSH:
                marker = "rush.yml";
                break;
            case FAST:
                marker = "fast.yml";
                break;
            case TEMPLATE:
            case AI2:
                marker = "build.xml";
                break;
            case SOURCE_TREE:
                marker = getString(R.string.migrate_format_source);
                break;
            default:
                marker = "";
                break;
        }
        detectedFileView.setText(marker);
        setFormatButton(formatAixfyButton,
                format == ProjectImport.Format.AIXFY
                        || format == ProjectImport.Format.SOURCE_TREE);
        setFormatButton(formatRushButton, format == ProjectImport.Format.RUSH);
        setFormatButton(formatFastButton, format == ProjectImport.Format.FAST);
        // Direct imports need no CLI conversion step.
        if (format == ProjectImport.Format.AIXFY
                || format == ProjectImport.Format.SOURCE_TREE) {
            step3View.setText(R.string.migrate_done);
        }
    }

    private void setFormatButton(Button button, boolean selected) {
        // Detected format: dark teal card with a teal border + badge text.
        button.setBackground(rounded(selected ? Palette.primaryContainer : Palette.card, 16,
                selected ? Palette.primary : Palette.border));
        button.setTextColor(selected ? Palette.primary : Palette.muted);
        button.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
    }

    private void setConvertProgress(final int percent) {
        runOnUiThread(() -> {
            if (isFinishing() || isDestroyed()) {
                return;
            }
            progressBar.setProgress(percent);
            percentView.setText(percent + "%");
        });
    }

    private void setStepText(final TextView step, final int textRes) {
        runOnUiThread(() -> {
            if (!isFinishing() && !isDestroyed()) {
                step.setText(textRes);
            }
        });
    }

    /** Marks a checklist step done (green check prefix). */
    private void setStepDone(final TextView step, final boolean done) {
        runOnUiThread(() -> {
            if (isFinishing() || isDestroyed()) {
                return;
            }
            String text = step.getText().toString();
            if (done && !text.startsWith("\u2713")) {
                step.setText("\u2713 " + text);
            }
            step.setTextColor(done ? Palette.success : Palette.muted);
        });
    }

    private static String formatBytes(long bytes) {
        if (bytes < 1024) {
            return bytes + " B";
        }
        if (bytes < 1024 * 1024) {
            return new DecimalFormat("0.0").format(bytes / 1024.0) + " KB";
        }
        return new DecimalFormat("0.00").format(bytes / (1024.0 * 1024.0)) + " MB";
    }
}
