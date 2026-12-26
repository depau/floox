package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.util.Collection;
import java.util.List;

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

    /** Every row of the Notes app's list, without titles. Fails when this firmware doesn't share it. */
    List<Note> notes() throws Exception;

    /**
     * Changes the owner of those of the given notes, and of their tags, that belong to {@code from}
     * right now, then checks that none is left. Changes nothing else.
     */
    void reassignNotes(Collection<String> ids, String from, String to) throws Exception;

    /** What the Sync button in Notes does: the Notes app uploads all of the signed-in account's notes, in the background. */
    void syncNotes() throws Exception;

    /** The notebook's files that ksync uploads, see {@link NotesMove#files}. */
    List<String> noteFiles(String notebook) throws Exception;

    /**
     * For when {@link #notes} fails: the account with the most notebooks that ksync has synced, or
     * null. Its files stay behind when notes change owner.
     */
    String notesAccountByFiles() throws Exception;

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

    /** The library's books that were opened and that the user lets sync. */
    List<Reading> readings() throws Exception;

    /** When this tablet last read the book, from its own reading log, in epoch milliseconds; 0 when never. */
    long lastRead(String book) throws Exception;

    /** The next rows of the reading log after this ID, in order, with their columns' names. */
    JSONArray readingLog(long after) throws Exception;

    /** The ID of the reading log's last row, 0 when it is empty. */
    long lastReadingLogId() throws Exception;

    /** What closing the book in the reader does: BOOX sends its position, highlights and bookmarks. */
    void syncBook(String id, String path) throws Exception;

    /** The size of the file at this path, or -1 when there is none to read. */
    default long bookSize(String path) {
        File f = new File(path);
        return f.isFile() ? f.length() : -1;
    }

    default InputStream openBook(String path) throws IOException { return new FileInputStream(path); }

    /** Settings.Secure.ANDROID_ID, the fallback device identity. */
    String androidId();

    String model();

    default void sleep(long ms) throws InterruptedException { Thread.sleep(ms); }

    /** A row of the Notes app's list: a notebook or a folder. */
    final class Note {
        /** Values of {@link #status}. */
        static final int BIN = 0, LIVE = 1, PURGED = 2;
        /** Values of {@link #type}. */
        static final int FOLDER = 0, NOTEBOOK = 1;
        public final String id, owner;
        public final int type, status;
        /** The user left sync on for it. */
        public final boolean synced;

        public Note(String id, String owner, int type, int status, boolean synced) {
            this.id = id;
            this.owner = owner == null ? "" : owner;
            this.type = type;
            this.status = status;
            this.synced = synced;
        }

        boolean isNotebook() { return type == NOTEBOOK && status == LIVE; }
    }

    /** How far a book was read on this tablet, as BOOX writes it, like 24/300. */
    final class Reading {
        public final String id, path, progress;

        Reading(String id, String path, String progress) {
            this.id = id;
            this.path = path;
            this.progress = progress;
        }
    }

    /** One of the account's books whose file Floox lacks, from the books listing. */
    final class Book {
        public final String id, path;
        /** The size the book had when the tablet first listed it. */
        public final long size;

        Book(String id, String path, long size) {
            this.id = id;
            this.path = path;
            this.size = size;
        }
    }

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
