package com.riaddeveloper.aixfy;

import android.content.ContentProvider;
import android.content.ContentValues;
import android.database.Cursor;
import android.net.Uri;
import android.os.ParcelFileDescriptor;

import java.io.File;
import java.io.FileNotFoundException;
import java.io.IOException;

/**
 * Serves a downloaded update APK to the Android package installer.
 *
 * <p>{@code aixfy upgrade} in the app downloads the new APK into
 * {@code <filesDir>/updates/} and leaves an install request for
 * the shell (see {@link CliBridge#consumeAppRequests}); the shell
 * opens the installer with an {@code ACTION_VIEW} intent on a
 * {@code content://} URI from this provider, with a read grant.
 * The shell is framework-only (no androidx), so this is the
 * smallest honest FileProvider: read-only, and it only ever
 * serves files directly inside {@code <filesDir>/updates/} — the
 * URI carries a bare file name, never a path, and the canonical
 * parent check refuses anything that resolves elsewhere.
 */
public class ApkFileProvider extends ContentProvider {

    public static final String AUTHORITY =
            "com.riaddeveloper.aixfy.fileprovider";

    public static final String APK_MIME =
            "application/vnd.android.package-archive";

    /** The content URI the installer reads {@code apk} through. */
    public static Uri uriFor(File apk) {
        return Uri.parse("content://" + AUTHORITY + "/"
                + Uri.encode(apk.getName()));
    }

    @Override
    public boolean onCreate() {
        return true;
    }

    @Override
    public ParcelFileDescriptor openFile(Uri uri, String mode)
            throws FileNotFoundException {
        String name = uri.getLastPathSegment();
        if (name == null || name.isEmpty()
                || name.contains("/") || name.contains("\\")
                || name.equals(".") || name.equals("..")) {
            throw new FileNotFoundException("Bad update file name: " + name);
        }
        File dir = new File(getContext().getFilesDir(), "updates");
        File file = new File(dir, name);
        try {
            if (!dir.getCanonicalFile().equals(
                    file.getCanonicalFile().getParentFile())) {
                throw new FileNotFoundException(
                        "Update file outside the updates folder: " + name);
            }
        } catch (IOException e) {
            throw new FileNotFoundException(
                    "Cannot resolve update file " + name + ": " + e.getMessage());
        }
        return ParcelFileDescriptor.open(
                file, ParcelFileDescriptor.MODE_READ_ONLY);
    }

    @Override
    public String getType(Uri uri) {
        return APK_MIME;
    }

    @Override
    public Cursor query(Uri uri, String[] projection, String selection,
                        String[] selectionArgs, String sortOrder) {
        return null;
    }

    @Override
    public Uri insert(Uri uri, ContentValues values) {
        throw new UnsupportedOperationException("Read-only provider");
    }

    @Override
    public int delete(Uri uri, String selection, String[] selectionArgs) {
        return 0;
    }

    @Override
    public int update(Uri uri, ContentValues values, String selection,
                      String[] selectionArgs) {
        return 0;
    }
}
