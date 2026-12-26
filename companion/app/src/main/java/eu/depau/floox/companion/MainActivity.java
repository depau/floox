package eu.depau.floox.companion;

import android.Manifest;
import android.app.Activity;
import android.content.Intent;
import android.content.pm.ApplicationInfo;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.util.Log;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.view.WindowManager;

import java.text.DateFormat;
import java.util.Date;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/** Native, static e-ink screens over the existing pairing state machine. */
public final class MainActivity extends Activity {
    private static final String TAG = "FlooxCompanion";
    // One queue across activity recreation: native operations must never overlap.
    private static final ExecutorService worker = Executors.newSingleThreadExecutor();
    private final Handler main = new Handler(Looper.getMainLooper());
    private final CompanionScreen.Data data = new CompanionScreen.Data();
    private PairingMachine machine;
    private PairingMachine.Status last;
    private CompanionScreen screen;
    private PairingRequest pending;
    private boolean busy, refreshing, preview, launchWaiting, statusKnown, resumed, polling;
    /** Go on with the update when the user comes back from Android's install permission. */
    private boolean updateNext;
    private final Runnable poll = () -> {
        if (busy || refreshing) return; // that check schedules the next one
        polling = true;
        refresh();
    };
    private volatile boolean stopping;
    /** The book upload, kept across activity recreation; one at a time. */
    private static volatile boolean uploading, stopBooks;
    private static volatile int uploadDone, uploadTotal, skippedBooks;
    private static volatile String booksProblem;
    /** Follows the upload. E-ink: a redraw every two seconds at most, and only for news. */
    private final Runnable follow = this::followUpload;

    @Override protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        getWindow().setStatusBarColor(android.graphics.Color.WHITE);
        getWindow().setNavigationBarColor(android.graphics.Color.WHITE);
        getWindow().getDecorView();
        getWindow().getInsetsController().hide(WindowInsets.Type.systemBars());
        getWindow().getInsetsController().setSystemBarsBehavior(WindowInsetsController.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE);
        machine = new PairingMachine(new AndroidNativeBridge(this),
                new StateStore.FileStore(getFilesDir(), StateStore.KeystoreCipher.create()), new FlooxApi.Http());
        machine.setListener(new PairingMachine.Listener() {
            @Override public void step(String operation, String step) {
                if (stopping && PairingMachine.PAIR.equals(operation)) throw new Stopped();
                main.post(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    data.progress = progress(operation, step);
                    if ("RELEASE_NOTES".equals(step) || "CONFIRM_NOTES".equals(step)) data.moving = true;
                    if (data.page == CompanionScreen.Page.PROGRESS) render(); // not under the unpair question
                });
            }
            @Override public void warning(String text, Exception cause) { Log.w(TAG, text, cause); }
        });
        if (saved != null) {
            data.server = saved.getString("server", "");
            data.code = saved.getString("code", "");
            data.page = CompanionScreen.Page.valueOf(saved.getString("page", "PAIR"));
            data.error = saved.getString("error");
            if (data.page == CompanionScreen.Page.ONYX) {
                try { pending = PairingRequest.of(data.server, data.code); }
                catch (Exception e) { data.page = CompanionScreen.Page.PAIR; }
            } else if (data.page == CompanionScreen.Page.NOTES || data.page == CompanionScreen.Page.MOVE
                    || data.page == CompanionScreen.Page.REPLACE) data.page = CompanionScreen.Page.PAIR;
        } else {
            readLaunch(getIntent());
        }
        if (!forcePreview(getIntent())) {
            data.storageAccess = Environment.isExternalStorageManager();
            render();
        }
    }

    @Override protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        if (busy) return;
        if (forcePreview(intent)) return;
        preview = false;
        readLaunch(intent);
        render();
        refresh();
    }

    @Override protected void onResume() {
        super.onResume();
        resumed = true;
        AppUpdate.changed = () -> main.post(this::showUpdate);
        if (uploading || data.uploadingBooks) { followUpload(); return; }
        if (updateNext) {
            updateNext = false;
            if (getPackageManager().canRequestPackageInstalls()) { update(); return; }
        }
        if (!preview) refresh();
    }

    private void showUpdate() {
        if (isFinishing() || isDestroyed()) return;
        data.updating = AppUpdate.running;
        data.updateProblem = AppUpdate.problem;
        data.mayInstall = getPackageManager().canRequestPackageInstalls();
        if (data.page == CompanionScreen.Page.PAIRED) render();
    }

    private void update() {
        if (busy || preview || AppUpdate.running) return;
        if (!getPackageManager().canRequestPackageInstalls()) {
            updateNext = true;
            startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:" + getPackageName())));
            return;
        }
        AppUpdate.running = true;
        AppUpdate.problem = null;
        showUpdate();
        String server = data.server;
        worker.execute(() -> {
            try { AppUpdate.install(getApplicationContext(), server); }
            catch (Exception e) {
                Log.w(TAG, "update failed", e);
                AppUpdate.problem = e instanceof FlooxApi.HttpStatus ? "Your server could not get the update. Try again later." : describe(e);
            }
            AppUpdate.running = false;
            main.post(this::showUpdate);
        });
    }

    @Override protected void onPause() {
        super.onPause();
        resumed = false;
        AppUpdate.changed = () -> {};
        main.removeCallbacks(poll);
        main.removeCallbacks(follow);
    }

    @Override protected void onSaveInstanceState(Bundle out) {
        rememberFields();
        out.putString("server", data.server);
        out.putString("code", data.code);
        out.putString("page", (busy ? CompanionScreen.Page.PROGRESS : data.page).name());
        out.putString("error", data.error);
        super.onSaveInstanceState(out);
    }


    @Override public void onBackPressed() {
        if (uploading || busy && data.page != CompanionScreen.Page.UNPAIR) return;
        if (data.page == CompanionScreen.Page.ONYX || data.page == CompanionScreen.Page.NOTES || data.page == CompanionScreen.Page.MOVE
                || data.page == CompanionScreen.Page.REPLACE || data.page == CompanionScreen.Page.UNPAIR) cancel();
        else super.onBackPressed();
    }

    private void readLaunch(Intent intent) {
        if (intent == null) return;
        try {
            PairingRequest request = PairingRequest.fromLaunch(
                    intent.getComponent() == null ? null : intent.getComponent().getClassName(),
                    intent.getDataString(), intent.getStringExtra(PairingRequest.EXTRA_SERVER), intent.getStringExtra(PairingRequest.EXTRA_CODE));
            if (request == null) return;
            data.server = request.server;
            data.code = request.isAutomatic() ? "" : request.code;
            data.error = null;
            pending = request;
            launchWaiting = request.isAutomatic();
            // Never put an ADB setup code on screen, even during the first status check.
            data.page = launchWaiting ? CompanionScreen.Page.PROGRESS : CompanionScreen.Page.PAIR;
        } catch (Exception e) {
            data.error = e.getMessage();
            data.page = CompanionScreen.Page.PAIR;
        }
    }

    private void connect(String server, String code, boolean acceptedHttp) {
        if (busy || preview) return;
        data.server = server;
        data.code = code;
        try {
            pending = PairingRequest.of(server, code);
            data.error = null;
            if (pending.insecure && !acceptedHttp) {
                data.page = CompanionScreen.Page.HTTP;
                render();
            } else if (statusKnown) {
                confirmOnyx();
            } else {
                // Do not switch an account before the native account check has finished.
                launchWaiting = true;
                refresh();
            }
        } catch (Exception e) {
            data.error = e.getMessage();
            render();
        }
    }

    private void confirmOnyx() {
        if (last == null || pending == null) return;
        if (!data.storageAccess) {
            data.error = "Allow file access before connecting.";
            data.page = CompanionScreen.Page.ERROR;
            render();
            return;
        }
        launchWaiting = false;
        if (last.onyxSignedIn) {
            data.page = CompanionScreen.Page.ONYX;
            render();
        } else startPair(PairingMachine.Answer.ASK);
    }

    private void startPair(PairingMachine.Answer answer) {
        if (pending == null || busy || preview) return;
        PairingRequest request = pending;
        pending = null;
        data.server = request.server;
        data.code = "";
        data.paired = false;
        data.moving = answer == PairingMachine.Answer.MOVE;
        run(false, () -> {
            try { machine.pair(request.server, request.code, answer); }
            catch (PairingMachine.NotesWouldHide | PairingMachine.ReplacesPairing e) {
                main.post(() -> pending = request); // asked again with the user's answer
                throw e;
            }
        });
    }

    interface Job { void run() throws Exception; }
    private static final class Stopped extends RuntimeException { }

    private void run(boolean unpairing, Job job) {
        if (busy || preview) return;
        busy = true;
        stopping = false;
        data.stopping = false;
        data.unpairing = unpairing;
        data.progress = 0;
        data.error = null;
        data.page = CompanionScreen.Page.PROGRESS;
        render();
        worker.execute(() -> {
            Exception failure = null;
            try {
                job.run();
            } catch (Exception e) {
                if (!(e instanceof Stopped)) { Log.w(TAG, "operation failed", e); failure = e; }
            }
            if (stopping && !unpairing) {
                main.post(() -> { data.unpairing = true; data.progress = 0; render(); });
                try { machine.unpair(); failure = null; }
                catch (Exception e) { Log.w(TAG, "unpair failed", e); failure = e; }
            }
            Exception result = failure;
            main.post(() -> {
                if (isFinishing() || isDestroyed()) return;
                if (data.page == CompanionScreen.Page.UNPAIR) { // too late to stop: the result comes next
                    data.page = CompanionScreen.Page.PROGRESS;
                    render();
                }
                if (stopping) pending = null;
                busy = false;
                stopping = false;
                data.stopping = false;
                data.page = CompanionScreen.Page.PAIR;
                if (result != null) {
                    data.error = describe(result);
                    if (result instanceof PairingMachine.NotesWouldHide n) {
                        data.askedNotebooks = n.notebooks;
                        data.notesProblem = n.problem;
                    }
                    if (result instanceof PairingMachine.ReplacesPairing r) {
                        data.currentServer = r.current;
                        data.otherUser = r.otherUser;
                    }
                    data.page = result instanceof PairingMachine.ReplacesPairing ? CompanionScreen.Page.REPLACE
                            : result instanceof PairingMachine.NotesWouldHide n && (pending != null || n.canMove)
                            ? n.canMove ? CompanionScreen.Page.MOVE : CompanionScreen.Page.NOTES
                            : result instanceof PairingMachine.NotesNotReturned ? CompanionScreen.Page.PAIR
                            : result instanceof PairingMachine.FreshCodeRequired
                            || result instanceof FlooxApi.HttpStatus h && h.status == 401
                            ? CompanionScreen.Page.CODE
                            : result instanceof java.net.ConnectException || result instanceof java.net.UnknownHostException
                            || result instanceof java.net.SocketTimeoutException || result instanceof javax.net.ssl.SSLException
                            ? CompanionScreen.Page.UNREACHABLE : CompanionScreen.Page.ERROR;
                    // These pages say it themselves.
                    if (data.page == CompanionScreen.Page.REPLACE || data.page == CompanionScreen.Page.MOVE || data.page == CompanionScreen.Page.NOTES || data.page == CompanionScreen.Page.PAIR) data.error = null;
                }
                refresh();
            });
        });
    }

    static String describe(Exception e) {
        if (e instanceof FlooxApi.HttpStatus h) {
            if (h.status == 401) return "This pairing code is wrong, expired or already used. Get a new code in Floox.";
            if (h.status == 409) return "This Floox account is linked to a different BOOX account.";
        }
        return e.getMessage() == null ? "Could not finish. Check again." : e.getMessage();
    }

    private void refresh() {
        if (busy || refreshing || preview || uploading || isDestroyed()) return;
        refreshing = true;
        main.removeCallbacks(poll);
        boolean quiet = polling;
        polling = false;
        data.storageAccess = Environment.isExternalStorageManager();
        worker.execute(() -> {
            Boolean frozen = FreezeCheck.frozen(getPackageName());
            boolean stopped = Boolean.TRUE.equals(FreezeCheck.stopped(getPackageName()));
            PairingMachine.Status status = null;
            Exception failure = null;
            try { status = machine.status(); }
            catch (Exception e) { Log.w(TAG, "status failed", e); failure = e; }
            if (!quiet && status != null && status.paired && !status.serverUnreachable && !status.removed) {
                try { AppUpdate.check(this, new StateStore.FileStore(getFilesDir(), StateStore.KeystoreCipher.create())); }
                catch (Exception e) { Log.w(TAG, "update check failed", e); }
            }
            boolean updateAvailable = AppUpdate.available(this);
            PairingMachine.Status result = status;
            Exception error = failure;
            main.post(() -> {
                refreshing = false;
                if (busy || isFinishing() || isDestroyed()) return;
                String shown = data.page + shownNow();
                last = result;
                statusKnown = result != null;
                rememberFields();
                if (result == null) {
                    data.error = describe(error);
                    // The form stays usable on a non-BOOX device; never misreport a server error.
                    if (launchWaiting) { launchWaiting = false; data.page = CompanionScreen.Page.ERROR; }
                    render();
                    return;
                }
                data.canUnpair = result.canUnpair;
                data.interrupted = result.operation != null;
                data.paired = result.paired && pending == null;
                data.hiddenNotebooks = result.hiddenNotebooks;
                data.missingBooks = result.missingBooks;
                data.stoppedInBackground = stopped;
                data.updateAvailable = updateAvailable;
                data.updating = AppUpdate.running;
                data.updateProblem = AppUpdate.problem;
                data.mayInstall = getPackageManager().canRequestPackageInstalls();
                data.movedNotebooks = result.movedNotebooks;
                data.uploadedNotebooks = result.uploadedNotebooks;
                data.unsyncedNotebooks = result.unsyncedNotebooks;
                data.notesUploaded = result.notesUploaded;
                data.notesMoved = result.notesMoved;
                data.notesToReturn = result.notesToReturn;
                if (result.notesUploading && resumed) main.postDelayed(poll, 30000);
                data.accountName = result.accountName;
                data.accountEmail = result.accountEmail;
                data.tablet = result.tabletName != null ? result.tabletName : result.model == null ? "" : result.model;
                if (result.server != null && pending == null) data.server = result.server;
                long checked = getPreferences(MODE_PRIVATE).getLong("lastCheck", 0);
                if (result.paired && !result.serverUnreachable && !result.removed) {
                    checked = System.currentTimeMillis();
                    getPreferences(MODE_PRIVATE).edit().putLong("lastCheck", checked).apply();
                }
                if (result.paired && !quiet) {
                    ReadingJob.start(MainActivity.this);
                    askNotifications();
                }
                data.checked = checked == 0 ? "Not checked yet" : DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT).format(new Date(checked));
                if (launchWaiting) { confirmOnyx(); return; }
                if (pending != null && !pending.isAutomatic()) { render(); return; }
                if (data.page == CompanionScreen.Page.ONYX || data.page == CompanionScreen.Page.NOTES || data.page == CompanionScreen.Page.MOVE
                        || data.page == CompanionScreen.Page.REPLACE || data.page == CompanionScreen.Page.UNPAIR
                        || data.page == CompanionScreen.Page.CODE || data.page == CompanionScreen.Page.ERROR
                        || data.page == CompanionScreen.Page.UNREACHABLE && data.error != null) { render(); return; }
                if (result.removed) {
                    data.page = CompanionScreen.Page.CODE;
                    data.error = "This tablet was removed from Floox. Get a new pairing code.";
                } else if (Boolean.TRUE.equals(frozen)) data.page = CompanionScreen.Page.FROZEN;
                else if (result.serverUnreachable) data.page = CompanionScreen.Page.UNREACHABLE;
                else if (result.paired) data.page = CompanionScreen.Page.PAIRED;
                else if (result.operation != null) {
                    data.page = CompanionScreen.Page.ERROR;
                    data.error = "The last " + result.operation + " did not finish. Continue, or unpair this tablet.";
                } else data.page = CompanionScreen.Page.PAIR;
                // No e-ink flash for a repeated check that found nothing new.
                if (!quiet || !shown.equals(data.page + shownNow())) render();
            });
        });
    }

    /** Android 13 and later: once, on a paired tablet, for the update notification. */
    private void askNotifications() {
        if (Build.VERSION.SDK_INT < 33 || getPreferences(MODE_PRIVATE).getBoolean("askedNotifications", false)
                || checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED) return;
        getPreferences(MODE_PRIVATE).edit().putBoolean("askedNotifications", true).apply();
        requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 0);
    }

    private String notesShown() {
        return " " + data.hiddenNotebooks + " " + data.movedNotebooks + " " + data.uploadedNotebooks + " " + data.unsyncedNotebooks + " " + data.notesUploaded;
    }

    private String shownNow() {
        return notesShown() + " " + data.missingBooks + " " + data.skippedBooks;
    }

    private void rememberFields() {
        if (screen != null) { data.server = screen.serverText(); data.code = screen.codeText(); }
    }

    private void cancel() {
        if (busy) { // the operation went on behind the unpair question
            data.page = CompanionScreen.Page.PROGRESS;
            render();
            return;
        }
        pending = null;
        launchWaiting = false;
        if (last != null && last.paired) data.server = last.server; // not the one that was asked about
        data.page = last != null && last.paired ? CompanionScreen.Page.PAIRED : CompanionScreen.Page.PAIR;
        render();
    }

    private void render() {
        screen = new CompanionScreen(this, data, new CompanionScreen.Actions() {
            public void connect(String server, String code, boolean acceptedHttp) { MainActivity.this.connect(server, code, acceptedHttp); }
            public void continuePair() { startPair(PairingMachine.Answer.ASK); }
            public void replacePairing() { startPair(PairingMachine.Answer.REPLACE); }
            public void askNotes() {
                data.paired = true;
                data.askedNotebooks = data.hiddenNotebooks;
                data.notesProblem = null;
                data.page = CompanionScreen.Page.MOVE;
                render();
            }
            public void moveNotes() {
                if (pending != null) { startPair(PairingMachine.Answer.MOVE); return; }
                data.moving = true;
                run(false, machine::moveNotes);
            }
            public void hideNotes() { startPair(PairingMachine.Answer.HIDE); }
            public void cancel() { MainActivity.this.cancel(); }
            public void uploadBooks() { MainActivity.this.uploadBooks(); }
            public void stopBooks() { stopBooks = true; followUpload(); }
            public void check() {
                data.moving = false;
                if (last != null && last.operation != null) run(PairingMachine.UNPAIR.equals(last.operation), machine::resume);
                else {
                    data.error = null;
                    data.page = CompanionScreen.Page.PAIR;
                    if (!preview) worker.execute(() -> {
                        try { machine.uploadNotes(); }
                        catch (Exception e) { Log.w(TAG, "notes upload failed", e); }
                    });
                    refresh();
                }
            }
            public void confirmUnpair() { data.page = CompanionScreen.Page.UNPAIR; render(); }
            public void unpair() {
                if (busy) stopNow();
                else run(true, machine::unpair);
            }
            public void stop() {
                // Stopping a first pairing only undoes what it did; otherwise the earlier pairing goes too.
                if (busy && last != null && last.pairedBefore) {
                    data.notesMoved |= data.moving;
                    confirmUnpair();
                } else if (busy) stopNow();
                else if (launchWaiting) cancel();
            }
            public void update() { MainActivity.this.update(); }
            public void storage() { startActivity(new Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, Uri.parse("package:" + getPackageName()))); }
        });
        setContentView(screen);
    }

    private void uploadBooks() {
        if (busy || refreshing || preview || uploading) return;
        uploading = true;
        stopBooks = false;
        booksProblem = null;
        uploadDone = skippedBooks = 0;
        uploadTotal = data.missingBooks;
        worker.execute(() -> {
            try {
                skippedBooks = machine.uploadBooks((done, total) -> {
                    uploadDone = done;
                    uploadTotal = total;
                    return !stopBooks;
                });
            } catch (Exception e) {
                Log.w(TAG, "book upload failed", e);
                booksProblem = describe(e);
            }
            uploading = false;
        });
        followUpload();
    }

    private void followUpload() {
        main.removeCallbacks(follow);
        boolean news = data.uploadingBooks != uploading || data.uploadDone != uploadDone || data.stopping != stopBooks;
        data.uploadingBooks = uploading;
        data.uploadDone = uploadDone;
        data.uploadTotal = uploadTotal;
        data.skippedBooks = skippedBooks;
        data.booksProblem = booksProblem;
        data.stopping = uploading && stopBooks;
        if (!uploading) {
            getWindow().clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
            refresh();
            return;
        }
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        data.page = CompanionScreen.Page.PAIRED;
        if (news) render();
        if (resumed) main.postDelayed(follow, 2000);
    }

    private void stopNow() {
        stopping = true;
        data.stopping = true;
        data.page = CompanionScreen.Page.PROGRESS;
        render();
    }

    private static int progress(String operation, String step) {
        if (PairingMachine.UNPAIR.equals(operation)) return switch (step) {
            case "FLAGS_OFF" -> 0;
            case "SIGN_OUT" -> 1;
            case "FLAGS_RESTORE" -> 3;
            default -> 2;
        };
        return switch (step) {
            case "SIGN_IN" -> 2;
            case "FLAGS_ON", "LIBRARY_RESTART" -> 3;
            case "CONFIRM_NOTES" -> 4;
            default -> 1;
        };
    }

    /** Screenshot fixture gate: ignored completely by non-debuggable APKs, never changes native state. */
    private boolean forcePreview(Intent intent) {
        if ((getApplicationInfo().flags & ApplicationInfo.FLAG_DEBUGGABLE) == 0 || intent == null) return false;
        String page = intent.getStringExtra("preview");
        if (page == null) return false;
        try { data.page = CompanionScreen.Page.valueOf(page); }
        catch (IllegalArgumentException e) { return false; }
        preview = true;
        data.server = data.page == CompanionScreen.Page.HTTP ? "http://floox.example.org" : "https://floox.example.org";
        data.code = data.page == CompanionScreen.Page.CODE ? "" : "K7QM4X2P";
        data.tablet = "Note Air 2 Plus";
        data.accountName = "Avery Reed";
        data.accountEmail = "avery@example.org";
        data.checked = "Today, 14:32";
        data.canUnpair = true;
        data.otherUser = intent.getBooleanExtra("previewOtherUser", false);
        data.currentServer = data.otherUser ? data.server : "https://old.example.org";
        data.askedNotebooks = 12;
        data.paired = data.page == CompanionScreen.Page.PAIRED;
        data.movedNotebooks = intent.getIntExtra("previewMoved", 0);
        data.uploadedNotebooks = intent.getIntExtra("previewUploaded", 0);
        data.notesUploaded = data.movedNotebooks > 0 && data.uploadedNotebooks == data.movedNotebooks;
        data.hiddenNotebooks = intent.getIntExtra("previewHidden", 0);
        data.unsyncedNotebooks = intent.getIntExtra("previewUnsynced", 0);
        data.missingBooks = intent.getIntExtra("previewMissing", 0);
        data.stoppedInBackground = intent.getBooleanExtra("previewStopped", false);
        data.updateAvailable = intent.getBooleanExtra("previewUpdate", false);
        data.uploadingBooks = intent.hasExtra("previewUploadingBooks");
        data.uploadDone = intent.getIntExtra("previewUploadingBooks", 0);
        data.uploadTotal = data.missingBooks;
        data.skippedBooks = intent.getIntExtra("previewSkippedBooks", 0);
        data.notesProblem = intent.getStringExtra("previewProblem");
        data.notesMoved = data.movedNotebooks > 0;
        data.notesToReturn = intent.getBooleanExtra("previewReturn", false);
        data.moving = intent.getBooleanExtra("previewMoving", false);
        data.progress = Math.max(0, Math.min(4, intent.getIntExtra("previewProgress", 1)));
        data.unpairing = intent.getBooleanExtra("previewUnpairing", false);
        data.storageAccess = intent.getBooleanExtra("previewStorage", true);
        data.interrupted = intent.getBooleanExtra("previewInterrupted", data.page == CompanionScreen.Page.ERROR);
        data.error = data.page == CompanionScreen.Page.ERROR ? "The last pairing did not finish. Continue, or unpair this tablet." : null;
        render();
        return true;
    }
}
