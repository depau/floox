// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/NativeBridge.java (ksync binder calls), Apache-2.0.
package eu.depau.floox.companion;

import java.io.IOException;

/**
 * Parcel layouts of the ksync ISyncService and reader IReaderSyncService transactions
 * the companion uses, kept apart from android.os.Parcel so JVM tests can check them against fixtures.
 */
public final class KsyncParcels {
    private KsyncParcels() {}

    public static final String SERVICE = "com.onyx.android.sdk.sync.ksync.service.ISyncService";
    public static final String CLUSTER_CALLBACK = "com.onyx.android.sdk.sync.ksync.service.SyncClusterCallback";
    public static final String ACCOUNT_CALLBACK = "com.onyx.android.sdk.sync.ksync.service.AccountIntentCallback";

    /** The reader's own sync service, and its callback. */
    public static final String READER_SERVICE = "com.onyx.android.sdk.sync.ksync.reader.client.service.IReaderSyncService";
    public static final String READER_CALLBACK = "com.onyx.android.sdk.sync.ksync.reader.client.service.ReaderSyncIntentCallback";
    /** IReaderSyncService.syncDocument, one-way. */
    public static final int TXN_SYNC_DOCUMENT = 3;
    /** ReaderSyncIntentArgs.dataType of a sync the reader asks for, and the results that are no failure. */
    static final int SYNC_FROM_READER = 10001, SYNC_DONE = 1, SYNC_UNCHANGED = 4;

    /** ISyncService transaction codes on ksync 32128. */
    public static final int TXN_LOGIN = 65, TXN_LOGOUT = 66, TXN_CHANGE_CLUSTER = 80, TXN_UPDATE_CLUSTER_LIST = 81;
    /** SyncClusterArgs.syncStatus sent with cluster calls and returned on success. */
    public static final int CLUSTER_STATUS_OK = 2;
    /** AccountIntentArgs.loginType for account + code sign-in; authMode for it. */
    static final int LOGIN_TYPE_ACCOUNT = 1, AUTH_MODE_ACCOUNT = 2;
    /** Shown by ksync as the nickname/client label of the signing-in app. */
    static final String CLIENT_LABEL = "Floox Companion";

    public interface Sink {
        void writeInterfaceToken(String descriptor);
        void writeInt(int v);
        void writeLong(long v);
        void writeString(String v);
        void writeStrongBinder(Object binder);
    }

    public interface Source {
        int readInt();
        long readLong();
        String readString();
    }

    /** updateClusterList (null id) or changeCurrentCluster (id): SyncClusterArgs + callback. */
    public static void cluster(Sink p, String clusterId, Object callback) {
        p.writeInterfaceToken(SERVICE);
        p.writeInt(1); // non-null SyncClusterArgs
        p.writeString(clusterId);
        p.writeInt(CLUSTER_STATUS_OK);
        p.writeStrongBinder(callback);
    }

    /** loginOnyx: AccountIntentArgs in its writeToParcel order, then the callback. */
    public static void login(Sink p, String account, String code, Object callback) {
        p.writeInterfaceToken(SERVICE);
        p.writeInt(1); // non-null AccountIntentArgs
        p.writeString(account);           // account
        p.writeString(code);              // verificationCode
        p.writeString(null);              // areaCode
        p.writeInt(LOGIN_TYPE_ACCOUNT);   // loginType
        p.writeString(null);              // imUserName
        p.writeString(CLIENT_LABEL);      // nickname
        p.writeString(null);              // clientType
        p.writeString(null);              // qrcodeId
        p.writeInt(0);                    // resultCode
        p.writeLong(0);                   // lastMasterClearTime
        p.writeInt(AUTH_MODE_ACCOUNT);    // authMode
        p.writeInt(0);                    // isServerHandleError
        p.writeString(null);              // content
        p.writeStrongBinder(callback);
    }

    /** logoutOnyx with null args: ksync then builds them from the signed-in account. */
    public static void logout(Sink p, Object callback) {
        p.writeInterfaceToken(SERVICE);
        p.writeInt(0);
        p.writeStrongBinder(callback);
    }

    /** syncDocument that pushes without pulling: ReaderSyncIntentArgs in its writeToParcel order, then the callback. */
    public static void syncDocument(Sink p, String id, String path, Object callback) {
        p.writeInterfaceToken(READER_SERVICE);
        p.writeInt(1); // non-null ReaderSyncIntentArgs
        p.writeString(path);
        p.writeString(id);
        p.writeInt(0);                    // needPull
        p.writeInt(1);                    // needPush
        p.writeString(null);              // pfd: a null Parcelable
        p.writeInt(SYNC_FROM_READER);     // dataType
        p.writeInt(0);                    // result
        p.writeString(null);              // message
        p.writeInt(0);                    // newAnnotDataPulled
        p.writeString(null);              // toDocId
        p.writeStrongBinder(callback);
    }

    /** ReaderSyncIntentCallback.read payload (after the interface token): the result. */
    public static int syncResult(Source p) throws IOException {
        if (p.readInt() == 0) throw new IOException("empty reader callback");
        p.readString(); p.readString(); // path, docId
        p.readInt(); p.readInt();       // needPull, needPush
        if (p.readString() != null) throw new IOException("unexpected reader callback");
        p.readInt();                    // dataType
        return p.readInt();
    }

    /** SyncClusterCallback.read payload (after the interface token): the syncStatus. */
    public static int clusterResult(Source p) throws IOException {
        if (p.readInt() == 0) throw new IOException("empty cluster callback");
        p.readString(); // clusterId
        return p.readInt();
    }

    /** AccountIntentCallback.read payload (after the interface token): the resultCode, 0 = ok. */
    public static int accountResult(Source p) throws IOException {
        if (p.readInt() == 0) throw new IOException("empty account callback");
        p.readString(); p.readString(); p.readString(); // account, verificationCode, areaCode
        p.readInt();                                    // loginType
        p.readString(); p.readString(); p.readString(); p.readString(); // imUserName, nickname, clientType, qrcodeId
        int resultCode = p.readInt();
        p.readLong(); p.readInt(); p.readInt(); p.readString(); // lastMasterClearTime, authMode, isServerHandleError, content
        return resultCode;
    }
}
