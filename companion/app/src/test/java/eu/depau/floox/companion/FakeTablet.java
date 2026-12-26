package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collection;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.TreeMap;

/**
 * A simulated tablet (ksync + device service + marker file) and Floox server,
 * following the native behaviour the spec documents: switching cluster signs the
 * account out and turns sync off, a refresh rebuilds the list from the stock
 * clusters plus the marker file, sign-in needs Floox-issued credentials and takes
 * over the notes made while signed out.
 */
final class FakeTablet implements NativeBridge {
    /** Simulated process death right after a native change took effect. */
    static final class Crash extends Error {
        Crash() { super("simulated crash"); }
    }

    final JSONObject stock;
    JSONObject cluster, system;
    Account account = Account.SIGNED_OUT;
    byte[] marker;
    String filesAccount; // whose notebooks ksync's files are of
    final Map<String, Note> notes = new TreeMap<>();
    final Map<String, String[]> tags = new TreeMap<>(); // id -> {notebook, owner}
    final Map<String, List<String>> files = new HashMap<>();
    /** The tablet's book files, by path; paths outside /storage/ never appear here. */
    final Map<String, byte[]> bookFiles = new TreeMap<>();
    /** id -> progress, and the reading log. */
    final Map<String, String> readings = new TreeMap<>();
    final List<JSONObject> readingLog = new ArrayList<>();
    final List<String> syncedBooks = new ArrayList<>();
    boolean bookSyncFails;
    /** The firmware doesn't share the note list, or only lets apps read it. */
    boolean notesClosed, notesReadOnly;
    /** Notes of this ID go back to their old owner during the next sign-ins, like an open one that gets saved. */
    final Map<String, String> revert = new HashMap<>();
    int reverts;
    /** Uploads asked for, and the note sync flag at the last one. */
    int noteSyncs;
    String flagAtNoteSync;
    boolean noteSyncFails;
    final Map<String, String[]> credentials = new HashMap<>(); // account -> {code, uid}
    int mutations, crashAt;

    FakeTablet(JSONObject stock, String current) throws Exception {
        this.stock = stock;
        cluster = new JSONObject().put("curClusterId", current).put("clusterMap", new JSONObject(stock.toString()))
                .put("clusterMapSize", stock.length());
        system = new JSONObject().put("deviceUniqueId", "fake-device-1").put("configMap", new JSONObject()
                .put(PairingMachine.NOTES, "true").put(PairingMachine.READER, "true"));
    }

    private void mutated() {
        mutations++;
        if (crashAt > 0 && mutations == crashAt) throw new Crash();
    }

    @Override public JSONObject read(String key) throws Exception {
        return new JSONObject((CLUSTER.equals(key) ? cluster : system).toString());
    }

    @Override public void write(String key, JSONObject value) throws Exception {
        if (CLUSTER.equals(key)) cluster = new JSONObject(value.toString());
        else system = new JSONObject(value.toString());
        mutated();
    }

    @Override public Account account() { return account; }

    @Override public String notesAccountByFiles() { return filesAccount; }

    void addNote(String id, String owner, int type, int status) { notes.put(id, new Note(id, owner, type, status, true)); }

    String ownerOf(String id) { return notes.get(id).owner; }

    @Override public List<Note> notes() throws Exception {
        if (notesClosed) throw new SecurityException("no provider");
        return new ArrayList<>(notes.values());
    }

    /** Counts every changed row as a native change, so a crash can leave a batch half done. */
    @Override public void reassignNotes(Collection<String> ids, String from, String to) throws Exception {
        if (notesClosed || notesReadOnly) throw new SecurityException("no provider");
        for (String id : ids) {
            Note n = notes.get(id);
            if (n != null && n.owner.equals(from)) {
                notes.put(id, new Note(id, to, n.type, n.status, n.synced));
                mutated();
            }
            for (String[] tag : tags.values())
                if (tag[0].equals(id) && tag[1].equals(from)) {
                    tag[1] = to;
                    mutated();
                }
        }
    }

    @Override public void syncNotes() throws Exception {
        if (noteSyncFails) throw new IOException("the service refused the binding");
        noteSyncs++;
        flagAtNoteSync = system.getJSONObject("configMap").getString(PairingMachine.NOTES);
        mutated();
    }

    @Override public List<String> noteFiles(String notebook) { return files.getOrDefault(notebook, List.of()); }
    @Override public long bookSize(String path) {
        byte[] f = bookFiles.get(path);
        return f == null ? -1 : f.length;
    }

    @Override public InputStream openBook(String path) {
        byte[] f = bookFiles.get(path);
        return f == null ? null : new ByteArrayInputStream(f);
    }

    void read(String book, int type, long at) throws Exception {
        readingLog.add(new JSONObject().put("id", readingLog.size() + 1).put("docId", book).put("type", type).put("eventTime", at));
    }

    @Override public List<Reading> readings() {
        List<Reading> out = new ArrayList<>();
        readings.forEach((id, progress) -> out.add(new Reading(id, "/storage/emulated/0/Books/" + id, progress)));
        return out;
    }

    @Override public long lastRead(String book) throws Exception {
        long last = 0;
        for (JSONObject e : readingLog) if (book.equals(e.getString("docId"))) last = Math.max(last, e.getLong("eventTime"));
        return last;
    }

    /** Two rows at a time. */
    @Override public JSONArray readingLog(long after) throws Exception {
        JSONArray out = new JSONArray();
        for (JSONObject e : readingLog) if (e.getLong("id") > after && out.length() < 2) out.put(e);
        return out;
    }

    @Override public long lastReadingLogId() { return readingLog.size(); }

    @Override public void syncBook(String id, String path) throws Exception {
        if (bookSyncFails) throw new IOException("BOOX did not sync the book (2)");
        syncedBooks.add(id);
    }

    @Override public void sleep(long ms) {}

    @Override public byte[] readMarker() { return marker == null ? null : marker.clone(); }

    @Override public void writeMarker(byte[] bytes) { marker = bytes.clone(); mutated(); }

    @Override public void deleteMarker() { marker = null; mutated(); }

    @Override public void refreshClusters() throws Exception {
        JSONObject map = new JSONObject(stock.toString());
        if (marker != null) {
            JSONArray entries = new JSONArray(new String(marker, StandardCharsets.UTF_8));
            for (int i = 0; i < entries.length(); i++) {
                JSONObject m = entries.getJSONObject(i);
                map.put(m.getString("serverId"), new JSONObject().put("clusterId", m.getString("serverId"))
                        .put("lang", m.getString("lang")).put("name", m.getString("name")).put("region", m.getString("region"))
                        .put("clusterHost", m.getJSONObject("host")).put("ossConfig", m.getJSONObject("ossConfig")));
            }
        }
        cluster.put("clusterMap", map);
        if (cluster.has("clusterMapSize")) cluster.put("clusterMapSize", map.length());
        mutated();
    }

    @Override public void switchCluster(String id) throws Exception {
        if (!cluster.getJSONObject("clusterMap").has(id)) throw new IOException("ksync cluster call failed (0)");
        if (!id.equals(cluster.optString("curClusterId"))) {
            cluster.put("curClusterId", id);
            if (account.loggedIn && !id.equals(account.clusterId)) signOut();
        }
        mutated();
    }

    private void signOut() throws Exception {
        account = Account.SIGNED_OUT;
        system.getJSONObject("configMap").put(PairingMachine.NOTES, "false").put(PairingMachine.READER, "false");
    }

    @Override public void login(String acct, String code) throws Exception {
        String[] c = credentials.get(acct);
        if (c == null || !c[0].equals(code)) throw new IOException("BOOX sign-in failed (-1)");
        account = new Account(true, c[1], cluster.getString("curClusterId"));
        system.getJSONObject("configMap").put(PairingMachine.NOTES, "false");
        for (Note n : new ArrayList<>(notes.values()))
            if (n.owner.equals("share_user")) notes.put(n.id, new Note(n.id, c[1], n.type, n.status, n.synced));
        for (String[] tag : tags.values()) if (tag[1].equals("share_user")) tag[1] = c[1];
        if (reverts > 0) {
            reverts--;
            for (Map.Entry<String, String> r : revert.entrySet()) {
                Note n = notes.get(r.getKey());
                notes.put(n.id, new Note(n.id, r.getValue(), n.type, n.status, n.synced));
            }
        }
        mutated();
    }

    @Override public void logout() throws Exception {
        if (!account.loggedIn) throw new IOException("ksync never answers a logout without an account");
        signOut();
        mutated();
    }

    @Override public void restartLibraryReplicator() { mutated(); }

    @Override public String androidId() { return "android-id"; }

    @Override public String model() { return "NoteAir2P"; }

    /** Android's org.json has no keySet(). */
    static Set<String> keys(JSONObject o) {
        Set<String> keys = new HashSet<>();
        o.keys().forEachRemaining(keys::add);
        return keys;
    }

    /** Every powersync_* id in the server list or the marker file. */
    Set<String> ownedEverywhere() throws Exception {
        Set<String> ids = new HashSet<>();
        for (String id : keys(cluster.getJSONObject("clusterMap"))) if (EnrollmentProfile.owned(id)) ids.add(id);
        JSONArray m = PairingMachine.parseMarker(marker);
        if (m != null)
            for (int i = 0; i < m.length(); i++) {
                String id = m.getJSONObject(i).optString("serverId");
                if (EnrollmentProfile.owned(id)) ids.add(id);
            }
        return ids;
    }

    /** The Floox side: single-use codes, one boox_uid per user, rotating credentials. */
    static final class Floox implements FlooxApi {
        final FakeTablet tablet;
        final Set<String> codes = new HashSet<>();
        String uid; // the user's boox_uid; null until the first enrollment
        int status = 200, issued;
        boolean dropReplyOnce;
        JSONObject lastBody;
        boolean canMoveNotes = true;
        int notesStatus = 200;
        IOException notesFailure;
        final Set<String> deleted = new HashSet<>(), live = new HashSet<>(), objects = new HashSet<>();
        final List<JSONObject> noteRequests = new ArrayList<>();
        final Set<String> finished = new HashSet<>();
        /** path -> {id, size}, the books the account lacks; 0 books means 404, like an older server. */
        int booksStatus = 200;
        /** Thrown before storing anything, to force a failure worth stopping for. */
        FlooxApi.HttpStatus putBookFailure;
        final Map<String, String[]> lacking = new TreeMap<>(); // path -> {id, size}
        /** id -> the stored bytes, only when the whole file arrived. */
        final Map<String, byte[]> bookFiles = new TreeMap<>();
        final List<String> bookUploads = new ArrayList<>();
        /** What the books listing says was read; null like an older server. */
        JSONArray read;
        int bookListings, statisticsStatus = 200;
        final List<Long> events = new ArrayList<>();

        Floox(FakeTablet tablet) { this.tablet = tablet; }

        @Override public JSONObject enroll(String base, JSONObject body) throws Exception {
            lastBody = body;
            if (!codes.contains(body.getString("code"))) throw new HttpStatus(401);
            String nativeUid = body.getString("nativeUid");
            if (uid == null) uid = nativeUid.isEmpty() ? "0123456789abcdef01234567" : nativeUid; // adopt
            else if (!nativeUid.isEmpty() && !nativeUid.equals(uid)) throw new HttpStatus(409, canMoveNotes); // the code stays unused
            codes.remove(body.getString("code"));
            JSONObject reply = new JSONObject(Fixtures.text("enroll-reply.json")
                    .replace("floox.test:8080", base.substring(base.indexOf("://") + 3))
                    .replace("0123456789abcdef01234567", uid).replace("0123456789abcdef", uid.substring(0, 16)));
            String code = "s3cret-code-" + (++issued);
            reply.getJSONObject("account").put("code", code);
            tablet.credentials.put(reply.getJSONObject("account").getString("account"), new String[]{code, uid});
            if (dropReplyOnce) {
                dropReplyOnce = false;
                throw new IOException("connection reset");
            }
            return reply;
        }

        @Override public int status(String base, String token) { return status; }
        @Override public int appCode(String base, String token) { return 0; }
        @Override public void statistics(String base, String token, JSONArray list) throws Exception {
            if (statisticsStatus != 200) throw new HttpStatus(statisticsStatus);
            for (int i = 0; i < list.length(); i++) events.add(list.getJSONObject(i).getLong("id"));
        }

        @Override public JSONObject books(String base, String token) throws Exception {
            bookListings++;
            if (booksStatus != 200) throw new HttpStatus(booksStatus);
            JSONArray books = new JSONArray();
            for (Map.Entry<String, String[]> b : lacking.entrySet())
                books.put(new JSONObject().put("id", b.getValue()[0]).put("path", b.getKey()).put("size", Long.parseLong(b.getValue()[1])));
            return new JSONObject().put("books", books).put("read", read);
        }

        @Override public void putBook(String base, String token, String id, InputStream in, long size) throws Exception {
            bookUploads.add(id);
            if (putBookFailure != null) throw putBookFailure;
            byte[] f = in.readNBytes((int) size);
            if (in.read() != -1) throw new HttpStatus(422); // more than the listed size
            for (Map.Entry<String, String[]> b : lacking.entrySet())
                if (b.getValue()[0].equals(id)) {
                    bookFiles.put(id, f);
                    lacking.remove(b.getKey()); // the next listing no longer misses it
                    return;
                }
            throw new HttpStatus(404);
        }

        @Override public JSONObject notes(String base, String token, JSONObject body) throws Exception {
            if (notesFailure != null) throw notesFailure;
            if (notesStatus != 200) throw new HttpStatus(notesStatus);
            noteRequests.add(body);
            JSONArray gone = new JSONArray(), absent = new JSONArray(), missing = new JSONArray();
            JSONArray ids = body.optJSONArray("ids"), files = body.optJSONArray("files");
            for (int i = 0; ids != null && i < ids.length(); i++) {
                String id = ids.getString(i);
                if (deleted.contains(id)) gone.put(id);
                else if (!live.contains(id)) absent.put(id);
            }
            for (int i = 0; files != null && i < files.length(); i++)
                if (!objects.contains(files.getString(i))) missing.put(files.getString(i));
            if (body.optBoolean("finish") && gone.length() + absent.length() + missing.length() == 0)
                for (int i = 0; ids != null && i < ids.length(); i++) finished.add(ids.getString(i));
            return new JSONObject().put("deleted", gone).put("absent", absent).put("missing", missing);
        }
    }

    static final class MemoryStore implements StateStore {
        final Map<String, String> records = new HashMap<>();

        @Override public JSONObject read(String name) throws Exception { String v = records.get(name); return v == null ? null : new JSONObject(v); }

        @Override public void write(String name, JSONObject value) { records.put(name, value.toString()); }

        @Override public void delete(String name) { records.remove(name); }
    }
}
