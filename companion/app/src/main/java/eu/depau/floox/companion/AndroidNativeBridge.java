// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/NativeBridge.java, Apache-2.0.
package eu.depau.floox.companion;

import android.content.ComponentName;
import android.content.ContentValues;
import android.content.Context;
import android.content.Intent;
import android.content.ServiceConnection;
import android.content.pm.PackageManager;
import android.database.Cursor;
import android.net.Uri;
import android.os.Binder;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;
import android.os.Parcel;
import android.os.RemoteException;
import android.provider.Settings;
import android.util.AtomicFile;
import android.util.Log;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileNotFoundException;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collection;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CompletionException;
import java.util.concurrent.TimeUnit;

/** Runs as an ordinary app: no root, no system UID, no vendor APK change. */
final class AndroidNativeBridge implements NativeBridge {
    static final String KSYNC = "com.onyx.android.ksync";
    static final Uri ACCOUNTS = Uri.parse("content://com.onyx.account.database.ContentProvider.KSyncAccountContentProvider/OnyxAccountModel");
    static final Uri NOTES = Uri.parse("content://com.onyx.android.sdk.note.ContentProvider/NoteModel"),
            TAGS = Uri.parse("content://com.onyx.android.sdk.note.ContentProvider/TagModel");
    private static final ComponentName KSYNC_SERVICE = new ComponentName(KSYNC, "com.onyx.android.ksync.service.KSyncService"),
            NOTES_SERVICE = new ComponentName("com.onyx.android.note", "com.onyx.android.note.note.NoteService"),
            READER_SERVICE = new ComponentName("com.onyx.kreader", "com.onyx.android.sdk.readerview.service.ReaderSyncService");
    private static final Uri BOOKS = Uri.parse("content://com.onyx.content.database.ContentProvider/Metadata"),
            READING_LOG = Uri.parse("content://com.onyx.kreader.statistics.provider/OnyxStatisticsModel");
    private static final String NOTES_DESCRIPTOR = "com.onyx.android.sdk.note.INoteContentService";
    /** INoteContentService.sendMessageAction(Bundle), one-way, on Notes 45508. */
    private static final int TXN_NOTES_MESSAGE = 1;
    private static final int MARKER_LIMIT = 1 << 20;
    private final Context context;

    AndroidNativeBridge(Context c) { context = c.getApplicationContext(); }

    private void requireKsync() throws IOException {
        try { context.getPackageManager().getPackageInfo(KSYNC, 0); }
        catch (PackageManager.NameNotFoundException e) { throw new IOException("BOOX sync service (ksync) is not installed"); }
    }

    private byte[] call(String... args) throws Exception {
        requireKsync();
        ArrayList<String> command = new ArrayList<>(Arrays.asList("/system/bin/service", "call", "onyx_device_service"));
        command.addAll(Arrays.asList(args));
        Process p = new ProcessBuilder(command).redirectErrorStream(true).start();
        CompletableFuture<byte[]> output = CompletableFuture.supplyAsync(() -> {
            try (InputStream in = p.getInputStream(); ByteArrayOutputStream out = new ByteArrayOutputStream()) {
                byte[] b = new byte[4096];
                int n;
                while ((n = in.read(b)) != -1) {
                    if (out.size() + n > MARKER_LIMIT) throw new IOException("device service reply too large");
                    out.write(b, 0, n);
                }
                return out.toByteArray();
            } catch (IOException e) { throw new CompletionException(e); }
        });
        if (!p.waitFor(10, TimeUnit.SECONDS)) {
            p.destroyForcibly();
            throw new IOException("device service timed out");
        }
        byte[] reply = ServiceCallHex.decode(new String(output.get(2, TimeUnit.SECONDS), StandardCharsets.UTF_8));
        if (reply.length < 8 || ServiceCallHex.intAt(reply, 0) != 0)
            throw new IOException("device service refused the configuration call");
        return reply;
    }

    @Override
    public JSONObject read(String key) throws Exception {
        if (!CLUSTER.equals(key) && !SYSTEM.equals(key)) throw new IllegalArgumentException(key);
        return NativeConfig.parse(key, ServiceCallHex.stringAt(call("3", "s16", key), 0));
    }

    @Override
    public void write(String key, JSONObject value) throws Exception {
        read(key);
        byte[] r = call("4", "s16", key, "s16", value.toString());
        if (ServiceCallHex.intAt(r, 4) == 0 || !NativeConfig.canonical(read(key)).equals(NativeConfig.canonical(value)))
            throw new IOException("configuration read-back differs");
        if (CLUSTER.equals(key)) {
            context.sendBroadcast(new Intent("SERVER_INFO_CHANGED_ACTION"));
            Thread.sleep(1000);
        } else {
            context.sendBroadcast(new Intent("com.onyx.action.system.config.changed"));
        }
    }

    @Override
    public Account account() throws Exception {
        try (Cursor c = context.getContentResolver().query(ACCOUNTS, new String[]{"uid", "clusterId"}, "loggedIn=1", null, null)) {
            if (c == null) throw new IOException("BOOX account provider unavailable");
            if (c.getCount() > 1) throw new IOException("more than one BOOX account is signed in");
            if (!c.moveToFirst()) return Account.SIGNED_OUT;
            return new Account(true, c.getString(0), c.getString(1));
        }
    }

    private Cursor query(Uri table, String[] columns, String where, String[] args) throws IOException {
        return query(table, columns, where, args, null);
    }

    private Cursor query(Uri table, String[] columns, String where, String[] args, String order) throws IOException {
        Cursor c = context.getContentResolver().query(table, columns, where, args, order);
        if (c == null) throw new IOException("BOOX does not share " + table.getLastPathSegment());
        return c;
    }

    @Override
    public List<Reading> readings() throws Exception {
        List<Reading> out = new ArrayList<>();
        try (Cursor c = query(BOOKS, new String[]{"uuid", "nativeAbsolutePath", "progress"},
                "status=0 AND userDataSyncStatus=1 AND progress IS NOT NULL AND uuid IS NOT NULL", null)) {
            while (c.moveToNext()) out.add(new Reading(c.getString(0), c.getString(1), c.getString(2)));
        }
        return out;
    }

    @Override
    public long lastRead(String book) throws Exception {
        return firstLong(query(READING_LOG, new String[]{"eventTime"}, "docId=? AND type IN (0,1,5)", new String[]{book}, "eventTime DESC LIMIT 1"));
    }

    @Override
    public long lastReadingLogId() throws Exception {
        return firstLong(query(READING_LOG, new String[]{"id"}, null, null, "id DESC LIMIT 1"));
    }

    private static long firstLong(Cursor rows) {
        try (Cursor c = rows) { return c.moveToFirst() ? c.getLong(0) : 0; }
    }

    @Override
    public JSONArray readingLog(long after) throws Exception {
        JSONArray out = new JSONArray();
        String[] columns = {"id", "type", "eventTime", "durationTime", "readingProgress", "uuid", "action", "docId", "md5", "title", "name",
                "author", "chapter", "position", "orgText", "note", "hideRecord"};
        try (Cursor c = query(READING_LOG, columns, "id>?", new String[]{Long.toString(after)}, "id LIMIT 500")) {
            while (c.moveToNext()) {
                JSONObject row = new JSONObject();
                for (int i = 0; i < columns.length; i++) {
                    if (c.isNull(i)) continue;
                    if (columns[i].equals("hideRecord")) row.put(columns[i], c.getInt(i) != 0);
                    else if (columns[i].equals("readingProgress")) row.put(columns[i], c.getDouble(i));
                    else if (i < 4) row.put(columns[i], c.getLong(i));
                    else row.put(columns[i], c.getString(i));
                }
                out.put(row);
            }
        }
        return out;
    }

    @Override
    public void syncBook(String id, String path) throws Exception {
        int result = transact(READER_SERVICE, KsyncParcels.READER_SERVICE, KsyncParcels.TXN_SYNC_DOCUMENT, KsyncParcels.READER_CALLBACK,
                KsyncParcels::syncResult, (p, cb) -> KsyncParcels.syncDocument(p, id, path, cb), 60);
        if (result != KsyncParcels.SYNC_DONE && result != KsyncParcels.SYNC_UNCHANGED) throw new IOException("BOOX did not sync the book (" + result + ")");
    }

    @Override
    public List<Note> notes() throws Exception {
        List<Note> notes = new ArrayList<>();
        try (Cursor c = query(NOTES, new String[]{"uniqueId", "userId", "type", "status", "noteSyncStatus"}, null, null)) {
            while (c.moveToNext()) {
                if (c.isNull(0)) continue;
                // BOOX reads an empty status or sync flag as 1.
                notes.add(new Note(c.getString(0), c.getString(1), c.getInt(2), c.isNull(3) ? Note.LIVE : c.getInt(3), c.isNull(4) || c.getInt(4) == 1));
            }
        }
        return notes;
    }

    @Override
    public void reassignNotes(Collection<String> ids, String from, String to) throws Exception {
        List<String> all = new ArrayList<>(ids);
        for (int i = 0; i < all.size(); i += 100) { // SQLite limits the arguments of a statement
            List<String> args = new ArrayList<>(all.subList(i, Math.min(all.size(), i + 100)));
            String in = " IN (" + String.join(",", Collections.nCopies(args.size(), "?")) + ")";
            args.add(0, from);
            changeOwner(NOTES, "userId=? AND uniqueId" + in, args.toArray(new String[0]), to);
            changeOwner(TAGS, "userId=? AND documentId" + in, args.toArray(new String[0]), to);
        }
    }

    private void changeOwner(Uri table, String where, String[] args, String to) throws IOException {
        ContentValues owner = new ContentValues();
        owner.put("userId", to);
        context.getContentResolver().update(table, owner, where, args);
        try (Cursor c = query(table, new String[]{"uniqueId"}, where, args)) {
            if (c.getCount() != 0) throw new IOException("BOOX Notes did not change the owner");
        }
    }

    private static File ksyncFiles() throws IOException {
        if (!Environment.isExternalStorageManager()) throw new StorageAccessRequired();
        return new File(Environment.getExternalStorageDirectory(), ".ksync");
    }

    @Override
    public List<String> noteFiles(String notebook) throws Exception { return NotesMove.files(ksyncFiles(), notebook); }

    @Override
    public String notesAccountByFiles() throws Exception {
        return PairingMachine.notesAccount(new File(ksyncFiles(), "couch").list());
    }

    private File marker() throws IOException {
        if (!Environment.isExternalStorageManager()) throw new StorageAccessRequired();
        return new File(Environment.getExternalStorageDirectory(), "onyx_test_server");
    }

    @Override
    public byte[] readMarker() throws Exception {
        File f = marker();
        if (!f.exists()) return null;
        if (f.length() > MARKER_LIMIT) throw new IOException("server marker file too large");
        try { return new AtomicFile(f).readFully(); }
        catch (FileNotFoundException e) { return null; }
    }

    @Override
    public void writeMarker(byte[] bytes) throws Exception {
        AtomicFile f = new AtomicFile(marker());
        FileOutputStream out = f.startWrite();
        try {
            out.write(bytes);
            out.getFD().sync();
            f.finishWrite(out);
        } catch (Exception e) {
            f.failWrite(out);
            throw e;
        }
    }

    @Override
    public void deleteMarker() throws Exception {
        File f = marker();
        new AtomicFile(f).delete();
        if (f.exists()) throw new IOException("cannot remove the server marker file");
    }

    /** Binds an exported BOOX service that needs no permission. */
    private final class Binding implements AutoCloseable {
        final String descriptor;
        final Handler main = new Handler(Looper.getMainLooper());
        final CompletableFuture<IBinder> future = new CompletableFuture<>();
        boolean bound;
        final ServiceConnection conn = new ServiceConnection() {
            @Override public void onServiceConnected(ComponentName n, IBinder b) { future.complete(b); }
            @Override public void onServiceDisconnected(ComponentName n) { future.completeExceptionally(new IOException("the service disconnected")); }
            @Override public void onNullBinding(ComponentName n) { future.completeExceptionally(new IOException("the service returned no binder")); }
        };

        Binding(ComponentName service, String descriptor) {
            this.descriptor = descriptor;
            main.post(() -> {
                try {
                    bound = context.bindService(new Intent().setComponent(service), conn, Context.BIND_AUTO_CREATE);
                    if (!bound) future.completeExceptionally(new IOException("the service refused the binding"));
                } catch (Exception e) { future.completeExceptionally(e); }
            });
        }

        IBinder get() throws Exception {
            IBinder b = future.get(15, TimeUnit.SECONDS);
            if (!descriptor.equals(b.getInterfaceDescriptor())) throw new IOException("unexpected service interface");
            return b;
        }

        @Override public void close() { main.post(() -> { if (bound) { context.unbindService(conn); bound = false; } }); }
    }

    private static KsyncParcels.Sink sink(Parcel p) {
        return new KsyncParcels.Sink() {
            public void writeInterfaceToken(String d) { p.writeInterfaceToken(d); }
            public void writeInt(int v) { p.writeInt(v); }
            public void writeLong(long v) { p.writeLong(v); }
            public void writeString(String v) { p.writeString(v); }
            public void writeStrongBinder(Object b) { p.writeStrongBinder((IBinder) b); }
        };
    }

    private static KsyncParcels.Source source(Parcel p) {
        return new KsyncParcels.Source() {
            public int readInt() { return p.readInt(); }
            public long readLong() { return p.readLong(); }
            public String readString() { return p.readString(); }
        };
    }

    interface ResultReader { int read(KsyncParcels.Source p) throws IOException; }

    /** A one-way callback binder completing with the int its reader extracts. */
    private static Binder callback(String descriptor, ResultReader reader, CompletableFuture<Integer> done) {
        return new Binder() {
            @Override
            protected boolean onTransact(int code, Parcel p, Parcel reply, int flags) throws RemoteException {
                if (code == INTERFACE_TRANSACTION) {
                    if (reply != null) reply.writeString(descriptor);
                    return true;
                }
                if (code != 1) return super.onTransact(code, p, reply, flags);
                p.enforceInterface(descriptor);
                try { done.complete(reader.read(source(p))); }
                catch (IOException e) { done.completeExceptionally(e); }
                if (reply != null) reply.writeNoException();
                return true;
            }
        };
    }

    interface Layout { void write(KsyncParcels.Sink p, Object callback); }

    private int transact(int code, String descriptor, ResultReader reader, Layout layout, long timeoutSeconds) throws Exception {
        return transact(KSYNC_SERVICE, KsyncParcels.SERVICE, code, descriptor, reader, layout, timeoutSeconds);
    }

    private int transact(ComponentName service, String serviceDescriptor, int code, String descriptor, ResultReader reader, Layout layout, long timeoutSeconds) throws Exception {
        requireKsync();
        CompletableFuture<Integer> done = new CompletableFuture<>();
        Binder cb = callback(descriptor, reader, done);
        try (Binding b = new Binding(service, serviceDescriptor)) {
            Parcel p = Parcel.obtain();
            try {
                layout.write(sink(p), cb);
                if (!b.get().transact(code, p, null, IBinder.FLAG_ONEWAY))
                    throw new IOException("BOOX does not support transaction " + code);
            } finally { p.recycle(); }
            return done.get(timeoutSeconds, TimeUnit.SECONDS);
        }
    }

    private void clusterCall(int code, String id) throws Exception {
        if (id != null && !id.matches("[a-zA-Z0-9_-]{1,80}")) throw new IOException("invalid cluster id");
        int status = transact(code, KsyncParcels.CLUSTER_CALLBACK, KsyncParcels::clusterResult,
                (p, cb) -> KsyncParcels.cluster(p, id, cb), 45);
        if (status != KsyncParcels.CLUSTER_STATUS_OK) throw new IOException("ksync cluster call failed (" + status + ")");
    }

    @Override
    public void refreshClusters() throws Exception { clusterCall(KsyncParcels.TXN_UPDATE_CLUSTER_LIST, null); }

    @Override
    public void switchCluster(String id) throws Exception {
        clusterCall(KsyncParcels.TXN_CHANGE_CLUSTER, id);
        long end = System.nanoTime() + TimeUnit.SECONDS.toNanos(30);
        while (!id.equals(read(CLUSTER).optString("curClusterId"))) {
            if (System.nanoTime() > end) throw new IOException("ksync did not select the server");
            Thread.sleep(300);
        }
    }

    @Override
    public void login(String account, String code) throws Exception {
        int result = transact(KsyncParcels.TXN_LOGIN, KsyncParcels.ACCOUNT_CALLBACK, KsyncParcels::accountResult,
                (p, cb) -> KsyncParcels.login(p, account, code, cb), 60);
        if (result != 0) throw new IOException("BOOX sign-in failed (" + result + ")");
    }

    @Override
    public void logout() throws Exception {
        int result = transact(KsyncParcels.TXN_LOGOUT, KsyncParcels.ACCOUNT_CALLBACK, KsyncParcels::accountResult,
                KsyncParcels::logout, 60);
        if (result != 0) throw new IOException("BOOX sign-out failed (" + result + ")");
    }

    /**
     * Stays bound until the next call or the end of our process: the upload runs in the Notes
     * app's process, which Android may stop once nothing is bound to it.
     */
    private static Binding notesBinding;

    @Override
    public void syncNotes() throws Exception {
        Bundle message = new Bundle();
        message.putString("SERVICE_ACTION", "SYNC_ONYX_NOTE");
        message.putString("note_service_bean", "{\"syncNoteTree\":true}");
        Binding next = new Binding(NOTES_SERVICE, NOTES_DESCRIPTOR);
        Parcel p = Parcel.obtain();
        try {
            p.writeInterfaceToken(NOTES_DESCRIPTOR);
            p.writeInt(1); // non-null Bundle
            message.writeToParcel(p, 0);
            if (!next.get().transact(TXN_NOTES_MESSAGE, p, null, IBinder.FLAG_ONEWAY)) throw new IOException("BOOX Notes does not take messages");
        } catch (Exception e) {
            next.close();
            throw e;
        } finally { p.recycle(); }
        if (notesBinding != null) notesBinding.close();
        notesBinding = next;
    }

    /**
     * Restarts ksync's Library replicator through ksync's own client classes, so
     * the method is found by name and its argument uses that build's layout. No
     * transaction number is assumed.
     */
    @Override
    public void restartLibraryReplicator() throws Exception {
        requireKsync();
        try (Binding b = new Binding(KSYNC_SERVICE, KsyncParcels.SERVICE)) {
            IBinder remote = b.get();
            ClassLoader loader = context.createPackageContext(KSYNC, Context.CONTEXT_INCLUDE_CODE | Context.CONTEXT_IGNORE_SECURITY).getClassLoader();
            Class<?> service = loader.loadClass(KsyncParcels.SERVICE);
            Class<?> args = loader.loadClass("com.onyx.android.sdk.sync.ksync.service.SyncIntentArgs");
            java.lang.reflect.Method restart = service.getMethod("restartLibraryReplicator", args);
            Object proxy = loader.loadClass(KsyncParcels.SERVICE + "$Stub").getMethod("asInterface", IBinder.class).invoke(null, remote);
            if (proxy == null || !service.isInstance(proxy)) throw new IOException("library restart unavailable");
            restart.invoke(proxy, args.getDeclaredConstructor().newInstance());
        } catch (ReflectiveOperationException | PackageManager.NameNotFoundException | LinkageError e) {
            Log.w("FlooxCompanion", "Library replicator restart unavailable", e);
            throw new IOException("library restart unavailable on this ksync build");
        }
    }

    @Override
    public String androidId() {
        return Settings.Secure.getString(context.getContentResolver(), Settings.Secure.ANDROID_ID);
    }

    @Override
    public String model() { return Build.MODEL; }

    static final class StorageAccessRequired extends IOException {
        StorageAccessRequired() { super("All files access is required"); }
    }
}
