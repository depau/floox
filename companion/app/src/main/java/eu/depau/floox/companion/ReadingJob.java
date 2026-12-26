package eu.depau.floox.companion;

import android.app.job.JobInfo;
import android.app.job.JobParameters;
import android.app.job.JobScheduler;
import android.app.job.JobService;
import android.content.ComponentName;
import android.content.Context;
import android.util.Log;

import java.util.concurrent.TimeUnit;

/** Runs {@link ReadingSync} every quarter of an hour while the tablet is paired and online, and {@link AppUpdate} daily. */
public final class ReadingJob extends JobService {
    private static final int ID = 1;
    private static final String TAG = "FlooxCompanion";

    /** Keeps the job scheduled, and syncs once right away. For a paired tablet. */
    static void start(Context context) {
        Context app = context.getApplicationContext();
        schedule(app);
        new Thread(() -> sync(app, true)).start();
    }

    /** The job cancels itself on a tablet that isn't paired. */
    static void schedule(Context app) {
        JobScheduler jobs = app.getSystemService(JobScheduler.class);
        if (jobs.getPendingJob(ID) == null)
            jobs.schedule(new JobInfo.Builder(ID, new ComponentName(app, ReadingJob.class))
                    .setPeriodic(TimeUnit.MINUTES.toMillis(15))
                    .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                    .setPersisted(true).build());
    }

    private static void sync(Context app, boolean force) {
        try {
            boolean paired = new ReadingSync(new AndroidNativeBridge(app),
                    new StateStore.FileStore(app.getFilesDir(), StateStore.KeystoreCipher.create()), new FlooxApi.Http(),
                    (message, cause) -> Log.w(TAG, message, cause)).run(force);
            if (!paired) app.getSystemService(JobScheduler.class).cancel(ID);
        } catch (Exception e) { Log.w(TAG, "reading sync failed", e); } // the next run tries again
    }

    @Override
    public boolean onStartJob(JobParameters params) {
        new Thread(() -> {
            sync(getApplicationContext(), false);
            try { AppUpdate.daily(getApplicationContext(), new StateStore.FileStore(getFilesDir(), StateStore.KeystoreCipher.create())); }
            catch (Exception e) { Log.w(TAG, "update check failed", e); }
            jobFinished(params, false);
        }).start();
        return true;
    }

    @Override
    public boolean onStopJob(JobParameters params) { return false; }
}
