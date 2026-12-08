package com.riaddeveloper.aixfy;

import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.PorterDuff;
import android.graphics.PorterDuffXfermode;
import android.graphics.Rect;

import java.io.File;

/**
 * Decodes a project's logo ({@link ProjectMeta#findIconFile}) into a
 * circular bitmap for the home list's avatar slot.
 *
 * <p>Never crashes, never OOMs the list on a bad image:
 * <ul>
 *   <li>files over 10 MB are refused sight unseen;</li>
 *   <li>dimensions come from the PNG header ({@link ProjectMeta#pngSize})
 *       so the decode is downsampled to the avatar size up front;</li>
 *   <li>a non-PNG, truncated or otherwise undecodable file makes
 *       {@code decodeFile} return null — the caller falls back to the
 *       initial avatar;</li>
 *   <li>{@code OutOfMemoryError} is caught too (a hostile header can
 *       lie about the size) and also falls back.</li>
 * </ul>
 * The result is a square bitmap, {@code sizePx} on a side, with the
 * logo centre-cropped into a circle — the same round avatar the
 * initial letter used to sit in.
 */
public final class ProjectIcon {

    private ProjectIcon() {}

    /** Refuse to decode anything bigger than this (a logo is kilobytes). */
    private static final long MAX_ICON_BYTES = 10L * 1024 * 1024;

    /**
     * The project's logo as a circular bitmap, or null when the
     * project has no usable logo (caller shows the initial avatar).
     */
    public static Bitmap loadCircular(File projectDir, int sizePx) {
        if (projectDir == null || sizePx <= 0) {
            return null;
        }
        File iconFile = ProjectMeta.findIconFile(projectDir);
        if (iconFile == null || !iconFile.isFile() || iconFile.length() > MAX_ICON_BYTES) {
            return null;
        }
        try {
            int[] size = ProjectMeta.pngSize(iconFile);
            BitmapFactory.Options opts = new BitmapFactory.Options();
            if (size != null) {
                opts.inSampleSize = ProjectMeta.sampleSizeFor(size[0], size[1], sizePx);
            }
            Bitmap decoded = BitmapFactory.decodeFile(iconFile.getAbsolutePath(), opts);
            if (decoded == null) {
                return null; // corrupt / not an image after all
            }
            Bitmap circled = circularCrop(decoded, sizePx);
            if (circled != decoded) {
                decoded.recycle();
            }
            return circled;
        } catch (OutOfMemoryError e) {
            return null;
        } catch (Exception e) {
            return null;
        }
    }

    /** Centre-crops {@code src} into a {@code sizePx} circle. */
    static Bitmap circularCrop(Bitmap src, int sizePx) {
        Bitmap out = Bitmap.createBitmap(sizePx, sizePx, Bitmap.Config.ARGB_8888);
        Canvas canvas = new Canvas(out);
        Paint paint = new Paint(Paint.ANTI_ALIAS_FLAG);
        // Circle mask first, then the source drawn through it.
        canvas.drawCircle(sizePx / 2f, sizePx / 2f, sizePx / 2f, paint);
        paint.setXfermode(new PorterDuffXfermode(PorterDuff.Mode.SRC_IN));
        int side = Math.min(src.getWidth(), src.getHeight());
        int left = (src.getWidth() - side) / 2;
        int top = (src.getHeight() - side) / 2;
        Rect srcRect = new Rect(left, top, left + side, top + side);
        Rect dstRect = new Rect(0, 0, sizePx, sizePx);
        canvas.drawBitmap(src, srcRect, dstRect, paint);
        return out;
    }
}
