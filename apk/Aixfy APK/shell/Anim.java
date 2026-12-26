package com.riaddeveloper.aixfy;

import android.view.View;
import android.view.animation.DecelerateInterpolator;

/**
 * Small shared animations: panels and screens fade and rise a
 * little, 180 to 220ms, on the hardware layer. Nothing here
 * touches layout size, so typing and builds never wait on it.
 */
public final class Anim {

    private Anim() {}

    /** Fade in with a slight rise, for panels and new screens. */
    public static void in(View view) {
        if (view == null) {
            return;
        }
        float rise = 16 * view.getResources().getDisplayMetrics().density;
        view.setAlpha(0f);
        view.setTranslationY(rise);
        view.animate().alpha(1f).translationY(0f)
                .setDuration(200)
                .setInterpolator(new DecelerateInterpolator())
                .start();
    }

    /** Fade out, then gone. */
    public static void out(View view) {
        if (view == null || view.getVisibility() != View.VISIBLE) {
            return;
        }
        float drop = 12 * view.getResources().getDisplayMetrics().density;
        view.animate().alpha(0f).translationY(drop)
                .setDuration(160)
                .setInterpolator(new DecelerateInterpolator())
                .withEndAction(() -> {
                    view.setVisibility(View.GONE);
                    view.setAlpha(1f);
                    view.setTranslationY(0f);
                })
                .start();
    }
}
