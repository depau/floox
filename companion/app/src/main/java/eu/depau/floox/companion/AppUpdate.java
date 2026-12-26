package eu.depau.floox.companion;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageInstaller;
import android.content.pm.PackageManager;
import android.util.Log;

import org.json.JSONObject;

import java.io.File;
import java.io.IOException;
import java.io.OutputStream;
import java.nio.file.Files;
import java.util.concurrent.TimeUnit;

/**
 * Updates this app from the Floox server, which says which version fits it. The user confirms
 * each update in Android's installer, and Android takes only APKs with this app's signature.
 */
public final class AppUpdate extends BroadcastReceiver {
    private static final String TAG = "FlooxCompanion", CHANNEL = "updates", RESULT = "eu.depau.floox.companion.UPDATE_RESULT";
    private static final String CODE = "code", CHECKED = "checked", NOTIFIED = "notified";
    /** The download is under way. */
    static volatile boolean running;
    /** Why the last update failed, else null. */
    static volatile String problem;
    /** Runs when {@link #problem} changed after the download. */
    static volatile Runnable changed = () -> {};

    private static SharedPreferences prefs(Context c) { return c.getSharedPreferences("update", Context.MODE_PRIVATE); }

    private static long installed(Context c) throws PackageManager.NameNotFoundException {
        return c.getPackageManager().getPackageInfo(c.getPackageName(), 0).getLongVersionCode();
    }

    /** Whether the server asked for a newer app at the last check. */
    static boolean available(Context c) {
        try { return prefs(c).getInt(CODE, 0) > installed(c); }
        catch (PackageManager.NameNotFoundException e) { return false; }
    }

    /** For the background job: asks once a day, and notifies once per version. */
    static void daily(Context c, StateStore store) throws Exception {
        SharedPreferences p = prefs(c);
        if (Math.abs(System.currentTimeMillis() - p.getLong(CHECKED, 0)) < TimeUnit.DAYS.toMillis(1)) return;
        check(c, store);
        int code = p.getInt(CODE, 0);
        if (!available(c) || code == p.getInt(NOTIFIED, 0)) return;
        NotificationManager manager = c.getSystemService(NotificationManager.class);
        manager.createNotificationChannel(new NotificationChannel(CHANNEL, "App updates", NotificationManager.IMPORTANCE_DEFAULT));
        manager.notify(1, new Notification.Builder(c, CHANNEL)
                .setSmallIcon(R.drawable.ic_floox)
                .setContentTitle("Update for Floox Companion")
                .setContentText("Tap to open the app and update it.")
                .setContentIntent(PendingIntent.getActivity(c, 0, new Intent(c, MainActivity.class), PendingIntent.FLAG_IMMUTABLE))
                .setAutoCancel(true).build());
        p.edit().putInt(NOTIFIED, code).apply();
    }

    /** Asks the server now, if the tablet is paired. */
    static void check(Context c, StateStore store) throws Exception {
        JSONObject s = store.read(PairingMachine.STATE);
        if (s == null || s.has("op") || !s.has("profile")) return;
        JSONObject profile = s.getJSONObject("profile");
        int code = new FlooxApi.Http().appCode(profile.getString("serverURL"), profile.getString("companionToken"));
        prefs(c).edit().putInt(CODE, code).putLong(CHECKED, System.currentTimeMillis()).apply();
        if (!available(c)) c.getSystemService(NotificationManager.class).cancelAll();
    }

    /** Downloads the app from the server and hands it to Android's installer, which asks the user. */
    static void install(Context c, String server) throws Exception {
        File apk = new File(c.getCacheDir(), "update.apk");
        try {
            new FlooxApi.Http().download(server + "/companion.apk", apk);
            PackageInfo info = c.getPackageManager().getPackageArchiveInfo(apk.getPath(), 0);
            if (info == null || !c.getPackageName().equals(info.packageName)) throw new IOException("Your server did not send the app. Try again later.");
            if (info.getLongVersionCode() <= installed(c)) throw new IOException("Your server does not have the new version yet. Try again later.");
            PackageInstaller installer = c.getPackageManager().getPackageInstaller();
            PackageInstaller.SessionParams params = new PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL);
            params.setAppPackageName(c.getPackageName());
            int id = installer.createSession(params);
            try (PackageInstaller.Session session = installer.openSession(id)) {
                try (OutputStream out = session.openWrite("app", 0, apk.length())) {
                    Files.copy(apk.toPath(), out);
                    session.fsync(out);
                }
                // Mutable: the installer adds the result. The intent names this class, so no other app gets it.
                session.commit(PendingIntent.getBroadcast(c, id, new Intent(c, AppUpdate.class).setAction(RESULT),
                        PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_MUTABLE).getIntentSender());
            }
        } finally { apk.delete(); }
    }

    @Override
    public void onReceive(Context c, Intent intent) {
        if (Intent.ACTION_MY_PACKAGE_REPLACED.equals(intent.getAction())) {
            c.getSystemService(NotificationManager.class).cancelAll();
            ReadingJob.schedule(c);
            return;
        }
        if (!RESULT.equals(intent.getAction())) return;
        int status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE);
        if (status == PackageInstaller.STATUS_PENDING_USER_ACTION) {
            Intent confirm = intent.getParcelableExtra(Intent.EXTRA_INTENT);
            if (confirm != null) c.startActivity(confirm.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
            return;
        }
        if (status == PackageInstaller.STATUS_SUCCESS || status == PackageInstaller.STATUS_FAILURE_ABORTED) return; // aborted: the user said no
        String message = intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE);
        Log.w(TAG, "update failed: " + status + " " + message);
        problem = "Android did not install the update" + (message == null ? "." : " (" + message + ").");
        changed.run();
    }
}
