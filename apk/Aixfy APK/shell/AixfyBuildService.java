package com.riaddeveloper.aixfy;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.os.Build;
import android.os.IBinder;

/**
 * Foreground service that keeps long extension builds alive.
 *
 * <p>Android 12+ aggressively kills background work; a build that shells
 * out to the Go CLI (javac, kotlinc, R8, …) can run for minutes, so the
 * terminal starts this service before a build and stops it when the
 * build exits. The service itself does no work — it only holds a
 * foreground notification while the terminal owns the process.</p>
 *
 * <p>Helpers used by {@link TerminalActivity} (worker B):</p>
 * <ul>
 *   <li>{@link #start(Context, String)} — begin a build notification.</li>
 *   <li>{@link #stop(Context)} — end it (also called by the service
 *       itself on destroy).</li>
 * </ul>
 */
public class AixfyBuildService extends Service {

    public static final String CHANNEL_ID = "aixfy_builds";
    public static final String EXTRA_PROJECT_NAME = "project_name";

    private static final int NOTIFICATION_ID = 1001;

    /** True while the service (and so a build) is up. */
    private static volatile boolean running;

    /**
     * Whether a build is running under this service. Read by
     * DaemonPrewarm: an app-exit / memory-trim daemon stop must
     * never kill a daemon out from under a running build.
     */
    static boolean isRunning() {
        return running;
    }

    /** Start the foreground service for a build of the named project. */
    public static void start(Context context, String projectName) {
        Intent intent = new Intent(context, AixfyBuildService.class);
        intent.putExtra(EXTRA_PROJECT_NAME, projectName);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            context.startForegroundService(intent);
        } else {
            context.startService(intent);
        }
    }

    /** Stop the foreground service (no-op if it is not running). */
    public static void stop(Context context) {
        context.stopService(new Intent(context, AixfyBuildService.class));
    }

    @Override
    public void onCreate() {
        super.onCreate();
        running = true;
        createChannel();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        String project = intent != null
                ? intent.getStringExtra(EXTRA_PROJECT_NAME) : null;
        if (project == null) {
            project = getString(R.string.app_name);
        }
        startForeground(NOTIFICATION_ID, buildNotification(project));
        return START_NOT_STICKY;
    }

    @Override
    public void onDestroy() {
        running = false;
        stopForeground(STOP_FOREGROUND_REMOVE);
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }

    private void createChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            NotificationChannel channel = new NotificationChannel(
                    CHANNEL_ID,
                    getString(R.string.build_channel_name),
                    NotificationManager.IMPORTANCE_LOW);
            channel.setDescription(getString(R.string.build_channel_desc));
            NotificationManager manager = getSystemService(NotificationManager.class);
            if (manager != null) {
                manager.createNotificationChannel(channel);
            }
        }
    }

    // The no-channel Builder constructor is the pre-O path
    // (minSdk 24); it is deprecated only because channels
    // replaced it on O+, where the branch above is taken.
    @SuppressWarnings("deprecation")
    private Notification buildNotification(String projectName) {
        Notification.Builder builder;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            builder = new Notification.Builder(this, CHANNEL_ID);
        } else {
            builder = new Notification.Builder(this);
        }
        return builder
                .setContentTitle(getString(R.string.build_notification_title, projectName))
                .setContentText(getString(R.string.build_notification_text))
                .setSmallIcon(R.drawable.ic_launcher)
                .setColor(Palette.primary)
                .setProgress(0, 0, true)
                .setOngoing(true)
                .build();
    }
}
