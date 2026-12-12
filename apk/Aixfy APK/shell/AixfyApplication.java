package com.riaddeveloper.aixfy;

import android.app.Application;

/**
 * The app process. Exists for one reason: daemon pre-warm
 * lifecycle tracking (see {@link DaemonPrewarm}) needs
 * process-wide activity callbacks, which only an Application
 * class can register — and it must be registered before the
 * first activity starts, including when Android restores the
 * process straight into the editor or terminal after a kill.
 * Everything else (theme wrapping, crash logging, setup) stays
 * where it already lives in the activities.
 */
public class AixfyApplication extends Application {

    @Override
    public void onCreate() {
        super.onCreate();
        DaemonPrewarm.install(this);
    }

    @Override
    public void onTrimMemory(int level) {
        super.onTrimMemory(level);
        DaemonPrewarm.onTrimMemory(level);
    }
}
