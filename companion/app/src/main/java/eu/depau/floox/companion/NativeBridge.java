package eu.depau.floox.companion;

import org.json.JSONObject;

/**
 * The tablet's native sync stack as the pairing state machine sees it. The
 * Android implementation talks to onyx_device_service and ksync; tests use a fake.
 */
public interface NativeBridge {
    String CLUSTER = "ONYX_CLUSTER_SYSTEM_KEY";
    String SYSTEM = "ONYX_SYSTEM_CONFIG_KEY";

    /** Reads one of the two system config keys. */
    JSONObject read(String key) throws Exception;

    /** Writes a config key, verifies the read-back and notifies listeners. */
    void write(String key, JSONObject value) throws Exception;

    /** The signed-in native account. */
    Account account() throws Exception;

    /**
     * The uid of the BOOX account that owns the notebooks on this tablet, whoever is signed in,
     * or null when none has any. BOOX shows only the signed-in account's notes.
     */
    String notesAccount() throws Exception;

    /** The /sdcard/onyx_test_server marker bytes, or null when the file is absent. */
    byte[] readMarker() throws Exception;

    void writeMarker(byte[] bytes) throws Exception;

    void deleteMarker() throws Exception;

    /** ksync updateClusterList: re-reads the cluster list, merging the marker. */
    void refreshClusters() throws Exception;

    /** ksync changeCurrentCluster, returning once curClusterId reads back as id. */
    void switchCluster(String id) throws Exception;

    /** ksync loginOnyx with account and code against the current cluster. */
    void login(String account, String code) throws Exception;

    /** ksync logoutOnyx of the signed-in account. */
    void logout() throws Exception;

    /** ksync restartLibraryReplicator, looked up by name in ksync's own classes. */
    void restartLibraryReplicator() throws Exception;

    /** Settings.Secure.ANDROID_ID, the fallback device identity. */
    String androidId();

    String model();

    final class Account {
        public static final Account SIGNED_OUT = new Account(false, null, null);
        public final boolean loggedIn;
        public final String uid, clusterId;

        public Account(boolean loggedIn, String uid, String clusterId) {
            this.loggedIn = loggedIn;
            this.uid = uid;
            this.clusterId = clusterId;
        }
    }
}
