// Pairing order derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/{TransitionController,SetupFlow}.java, Apache-2.0.
package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Base64;
import java.util.Collections;
import java.util.HashSet;
import java.util.Iterator;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.TreeMap;
import java.util.UUID;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

import static eu.depau.floox.companion.EnrollmentProfile.owned;
import static eu.depau.floox.companion.NativeBridge.CLUSTER;
import static eu.depau.floox.companion.NativeBridge.SYSTEM;

/**
 * Pairs and unpairs the tablet with a Floox server.
 *
 * <p>Whether the tablet is paired is always computed from live native state,
 * never from a stored phase. The only stored progress is the step index of an
 * operation in flight; every step checks the live state before acting, so an
 * operation interrupted at any point resumes, and unpairing is possible from
 * any state. There is no terminal "needs sign-in" state: a missing BOOX account
 * after unpairing is only a hint.
 */
public final class PairingMachine {
    static final String STATE = "pairing", REDEEM = "redeem", INSTALLATION = "installation";
    static final String NOTES = "key_enable_sync_note_data", READER = "key_enable_sync_reader_data";
    static final String PAIR = "pair", UNPAIR = "unpair";

    /**
     * What the user answered so far. ASK: nothing yet. REPLACE: give up the current pairing. MOVE,
     * HIDE: that too, and what to do with notes of another account than the Floox user's, which
     * BOOX would hide.
     */
    public enum Answer { ASK, REPLACE, MOVE, HIDE }

    // Stored by number. An operation saved by a version without the notes steps resumes one or two
    // steps early, which is harmless: every step checks the live state.
    enum PairStep { FLAGS_OFF, CLUSTER_MAP, MARKER, REFRESH, SELECT, RELEASE_NOTES, SIGN_IN, FLAGS_ON, LIBRARY_RESTART, CONFIRM_NOTES }

    enum UnpairStep { FLAGS_OFF, SIGN_OUT, RETURN_NOTES, SELECT_BASELINE, CLUSTER_MAP, MARKER, REFRESH, CLUSTER_MAP_AGAIN, FLAGS_RESTORE }

    public interface Listener {
        default void step(String operation, String step) {}

        default void warning(String message, Exception cause) {}
    }

    /** The pairing code may already have been consumed by an interrupted attempt. */
    public static final class FreshCodeRequired extends IOException {
        FreshCodeRequired() { super("This pairing code may already have been used. Get a new code in Floox."); }
    }

    /**
     * The tablet's notes belong to another BOOX account than the one the Floox user has, so BOOX
     * would hide them after pairing. Nothing on the tablet has changed yet, and pairing again with
     * the same code and another {@link Answer} goes on.
     */
    public static final class NotesWouldHide extends IOException {
        /** How many notebooks, or -1 when unknown. */
        public final int notebooks;
        public final boolean canMove;
        /** Why a move the user asked for did not start, else null. */
        public final String problem;

        NotesWouldHide(int notebooks, boolean canMove, String problem) {
            super(problem == null ? "Notes on this tablet belong to another account." : problem);
            this.notebooks = notebooks;
            this.canMove = canMove;
            this.problem = problem;
        }
    }

    /**
     * The tablet is paired already, with another server or another user of this one. Nothing has
     * changed and the code is still good: pair again with {@link Answer#REPLACE} to go on.
     */
    public static final class ReplacesPairing extends IOException {
        /** The server the tablet is paired with. */
        public final String current;
        /** The new code is for another user of that same server. */
        public final boolean otherUser;

        ReplacesPairing(String current, boolean otherUser) {
            super("This tablet is already paired with " + current + ".");
            this.current = current;
            this.otherUser = otherUser;
        }
    }

    /** Unpaired, but moved notes still belong to the Floox account; {@link #unpair} tries again. */
    public static final class NotesNotReturned extends IOException {
        NotesNotReturned() {
            super("This tablet is unpaired, but your notes are not back in their old account yet. They are still on this tablet. Open the Notes app once, then try again.");
        }
    }

    public static final class Status {
        /** Live: the Floox server is selected and its account is signed in. */
        public boolean paired;
        /** "pair" or "unpair" when an operation was interrupted, else null. */
        public String operation;
        /** A finished pairing exists, or did before the interrupted operation: undoing that operation loses it. */
        public boolean pairedBefore;
        /** Entries unpairing would remove (see {@link #scope}) are in ksync's server list or the marker file. */
        public boolean flooxEntries;
        public boolean canUnpair;
        /** A BOOX (non-Floox) account is signed in. */
        public boolean onyxSignedIn;
        public String server;
        public boolean insecure;
        /** The server answered 401 to the companion token: the tablet was removed in Floox. */
        public boolean removed;
        public boolean serverUnreachable;
        /**
         * The Floox account and this tablet's name as of pairing, from the enrollment reply's
         * optional "user": {"name", "email"} and "deviceName"; null when the server sent none.
         */
        public String accountName, accountEmail, tabletName;
        /** This tablet's model (Build.MODEL). */
        public String model;
        public boolean markerReadable = true;
        /** Unpairing gives notes back to the account they came from. */
        public boolean notesMoved;
        /** Notebooks on this tablet that BOOX hides and {@link #moveNotes} can move. */
        public int hiddenNotebooks;
        /** Moved notebooks that sync, how many of them the server has, and whether all was confirmed. */
        public int movedNotebooks, uploadedNotebooks;
        public boolean notesUploaded, notesUploading;
        /** Moved notebooks that won't upload because their sync is off. */
        public int unsyncedNotebooks;
        /** Books the Floox account lacks whose file is on this tablet and passes the size rule. */
        public int missingBooks;
        /** Unpaired with moved notes still to give back, see {@link NotesNotReturned}. */
        public boolean notesToReturn;
    }

    private final NativeBridge nativeIO;
    private final StateStore store;
    private final FlooxApi api;
    private Listener listener = new Listener() {};
    /** The last redeemed code's reply, until it is saved: the user may still have to choose about the notes. */
    private JSONObject enrolled;
    private String enrolledDigest;

    public PairingMachine(NativeBridge nativeIO, StateStore store, FlooxApi api) {
        this.nativeIO = nativeIO;
        this.store = store;
        this.api = api;
    }

    public void setListener(Listener l) { listener = l; }

    public Status status() throws Exception {
        Status st = new Status();
        JSONObject map = nativeIO.read(CLUSTER);
        NativeBridge.Account a = nativeIO.account();
        JSONObject s = store.read(STATE);
        JSONObject profile = s == null ? null : s.optJSONObject("profile");
        JSONObject op = s == null ? null : s.optJSONObject("op");
        JSONArray marker = null;
        try { marker = parseMarker(nativeIO.readMarker()); }
        catch (Exception e) { st.markerReadable = false; }
        st.operation = op == null ? null : op.getString("kind");
        st.pairedBefore = pairedBefore(s);
        st.paired = op == null && profile != null && live(profile, map, a);
        JSONObject scope = scope(profile, map, marker, a);
        st.flooxEntries = !present(map, marker, scope).isEmpty();
        // Without saved state, a selection of or sign-in to a powersync_* server (even a missing one) is undone too.
        st.canUnpair = st.paired || st.flooxEntries || s != null || scope.getJSONArray("ids").length() > 0;
        st.onyxSignedIn = a.loggedIn && !owned(a.clusterId);
        st.model = nativeIO.model();
        if (profile != null) {
            JSONObject user = profile.optJSONObject("user");
            st.accountName = user == null ? null : optText(user, "name");
            st.accountEmail = user == null ? null : optText(user, "email");
            st.tabletName = optText(profile, "deviceName");
            st.server = profile.getString("serverURL");
            st.insecure = st.server.startsWith("http:");
            try { st.removed = api.status(st.server, profile.getString("companionToken")) == 401; }
            catch (Exception e) { st.serverUnreachable = true; }
        }
        st.notesMoved = s != null && s.has("move");
        st.notesToReturn = s != null && op == null && profile == null && s.has("move");
        if (st.paired && !st.removed && !st.serverUnreachable) {
            try { notesStatus(st, s, profile); }
            catch (Exception e) { listener.warning("Could not check the notes: " + e.getMessage(), e); }
            try { st.missingBooks = missingBooks(st.server, profile.getString("companionToken")).size(); }
            catch (Exception e) { listener.warning("Could not check the books: " + e.getMessage(), e); }
        }
        return st;
    }

    private static boolean pairedBefore(JSONObject s) throws Exception {
        if (s == null) return false;
        return s.has("op") ? s.getJSONObject("op").optBoolean("paired", true) : s.has("profile");
    }

    private void notesStatus(Status st, JSONObject s, JSONObject profile) throws Exception {
        List<NativeBridge.Note> rows = nativeIO.notes();
        JSONObject move = s.optJSONObject("move");
        String uid = profile.getString("nativeUid"), hidden = NotesMove.owner(rows, movableOwners(s), uid);
        int count = hidden == null ? 0 : NotesMove.notebooks(rows, hidden);
        Set<String> pending = new HashSet<>(); // notebooks the server doesn't have in full
        if (move != null) {
            for (NativeBridge.Note n : NotesMove.left(rows, move, uid)) {
                if (!n.isNotebook()) continue;
                if (n.owner.equals(NotesMove.SIGNED_OUT)) count++;
                if (n.synced) pending.add(n.id);
            }
        }
        if (count > 0) {
            try {
                api.notes(st.server, profile.getString("companionToken"), new JSONObject());
                st.hiddenNotebooks = count;
            } catch (FlooxApi.HttpStatus e) { /* this server can't take notes */ }
        }
        if (move == null) return;

        JSONObject saved = move.getJSONObject("ids");
        Set<String> notebooks = new LinkedHashSet<>();
        List<String> ids = new ArrayList<>(), files = new ArrayList<>();
        int unsynced = 0;
        for (NativeBridge.Note n : rows) {
            if (!saved.has(n.id) || !n.owner.equals(uid) || n.status != NativeBridge.Note.LIVE) continue;
            if (n.synced) {
                ids.add(n.id);
                if (n.isNotebook()) notebooks.add(n.id);
            } else if (n.isNotebook()) unsynced++;
        }
        st.unsyncedNotebooks = unsynced;
        if (move.has("uploaded")) { // later edits are ordinary syncing
            st.movedNotebooks = st.uploadedNotebooks = move.getInt("uploaded");
            st.notesUploaded = true;
            return;
        }
        st.notesUploading = true;
        for (String id : notebooks) files.addAll(nativeIO.noteFiles(id));
        Lacking lacking = lacking(profile, ids, files, false);
        // Deleted on another tablet since: BOOX will delete them here too.
        ids.removeAll(lacking.deleted);
        notebooks.removeAll(lacking.deleted);
        for (String id : lacking.absent) if (notebooks.contains(id)) pending.add(id);
        for (String file : lacking.missing) {
            String id = file.substring(0, file.indexOf('/'));
            if (notebooks.contains(id)) pending.add(id);
        }
        boolean all = pending.isEmpty() && lacking.absent.isEmpty() && lacking(profile, ids, List.of(), true).none();
        if (all) {
            store.write(STATE, s.put("move", move.put("uploaded", notebooks.size())));
            st.notesUploaded = true;
            st.notesUploading = false;
        }
        notebooks.addAll(pending);
        st.movedNotebooks = notebooks.size();
        st.uploadedNotebooks = notebooks.size() - pending.size();
    }

    /** What the account lacks of some notes. */
    private static final class Lacking {
        final Set<String> deleted = new HashSet<>(), absent = new HashSet<>(), missing = new HashSet<>();

        boolean none() { return deleted.isEmpty() && absent.isEmpty() && missing.isEmpty(); }
    }

    private Lacking lacking(JSONObject profile, List<String> ids, List<String> files, boolean finish) throws Exception {
        Lacking out = new Lacking();
        for (String kind : new String[]{"ids", "files"}) {
            List<String> all = kind.equals("ids") ? ids : files;
            for (int i = 0; i < all.size(); ) {
                // The server takes 400 entries and 64 KiB per request.
                JSONArray batch = new JSONArray();
                for (int size = 0; i < all.size() && batch.length() < 400; i++) {
                    size += JSONObject.quote(all.get(i)).getBytes(StandardCharsets.UTF_8).length + 1;
                    if (size > 60000 && batch.length() > 0) break;
                    batch.put(all.get(i));
                }
                JSONObject reply = api.notes(profile.getString("serverURL"), profile.getString("companionToken"),
                        new JSONObject().put(kind, batch).put("finish", finish));
                addAll(out.deleted, reply.getJSONArray("deleted"));
                addAll(out.absent, reply.getJSONArray("absent"));
                addAll(out.missing, reply.getJSONArray("missing"));
            }
        }
        return out;
    }

    private static void addAll(Set<String> to, JSONArray from) throws JSONException {
        for (int i = 0; i < from.length(); i++) to.add(from.getString(i));
    }

    /**
     * The accounts whose notes a move may take: the one signed in before pairing and those of
     * earlier moves. Empty when neither is known, which allows any.
     */
    private static Set<String> movableOwners(JSONObject s) throws Exception {
        Set<String> out = new HashSet<>();
        JSONObject baseline = s == null ? null : s.optJSONObject("baseline"), move = s == null ? null : s.optJSONObject("move");
        if (baseline != null && baseline.has("uid")) out.add(baseline.getString("uid"));
        if (move != null) {
            out.addAll(NotesMove.owners(move));
            out.add(move.getString("from"));
            out.remove(NotesMove.SIGNED_OUT);
        }
        return out;
    }

    /**
     * The notes of {@code from} to move. Syncing a note the account has deleted would delete it here
     * too, so then nothing moves. A note in the bin here that is live in Floox stays behind: moving
     * it would put it in the bin there.
     */
    private List<NativeBridge.Note> toMove(JSONObject profile, List<NativeBridge.Note> rows, String from) throws Exception {
        int notebooks = NotesMove.notebooks(rows, from);
        List<NativeBridge.Note> out = NotesMove.movable(rows, from);
        List<String> live = new ArrayList<>(), bin = new ArrayList<>();
        for (NativeBridge.Note n : out) (n.status == NativeBridge.Note.LIVE ? live : bin).add(n.id);
        boolean deleted;
        try {
            deleted = !lacking(profile, live, List.of(), false).deleted.isEmpty();
            Lacking binned = lacking(profile, bin, List.of(), false);
            bin.removeAll(binned.deleted);
            bin.removeAll(binned.absent);
        }
        catch (IOException | JSONException e) {
            listener.warning("Could not ask the server about the notes: " + e.getMessage(), e);
            if (e instanceof JSONException || e instanceof FlooxApi.HttpStatus h && (h.status == 400 || h.status == 404 || h.status == 501))
                throw new NotesWouldHide(notebooks, false, "This Floox server can’t take these notes.");
            throw new NotesWouldHide(notebooks, true, "Your server did not answer. Nothing was changed. Try again.");
        }
        if (deleted) throw new NotesWouldHide(notebooks, false, "Some of these notes were deleted in Floox. Moving them would delete them on this tablet too, so none were moved.");
        out.removeIf(n -> bin.contains(n.id));
        return out;
    }

    /** Tries a change that matches no note, before anything on the tablet changes. */
    private void requireWritable(List<NativeBridge.Note> rows, String from) throws NotesWouldHide {
        try { nativeIO.reassignNotes(List.of("-"), from, from); }
        catch (Exception e) {
            listener.warning("Notes can't be changed: " + e.getMessage(), e);
            throw new NotesWouldHide(NotesMove.notebooks(rows, from), false, NOT_ALLOWED);
        }
    }

    /** Moves the hidden notes of a paired tablet to the Floox account, or the ones an earlier move left over. */
    public void moveNotes() throws Exception {
        JSONObject s = store.read(STATE);
        if (s == null || s.has("op") || !s.has("profile")) throw new IOException("Pair this tablet first.");
        JSONObject profile = s.getJSONObject("profile"), move = s.optJSONObject("move");
        String uid = profile.getString("nativeUid");
        List<NativeBridge.Note> rows = notes();
        if (rows == null) throw new NotesWouldHide(-1, false, NOT_ALLOWED);
        String from = NotesMove.owner(rows, movableOwners(s), uid);
        if (from != null) {
            requireWritable(rows, from);
            move = NotesMove.add(move, toMove(profile, rows, from), from, uid);
        } else if (move == null || NotesMove.left(rows, move, uid).isEmpty()) return;
        move.remove("uploaded");
        s.put("move", move).put("op", new JSONObject().put("kind", PAIR).put("step", PairStep.RELEASE_NOTES.ordinal()).put("move", true).put("paired", true));
        store.write(STATE, s);
        runPair(s);
    }

    /** Called before each file: {@code done} of {@code total} are through; false stops. */
    public interface BookProgress {
        boolean next(int done, int total);
    }

    /**
     * Uploads the files Floox lacks and this tablet has, and returns how many the server refused or
     * changed meanwhile. Nothing is stored about it: the next run lists what is still missing.
     */
    public int uploadBooks(BookProgress progress) throws Exception {
        JSONObject s = store.read(STATE);
        if (s == null || s.has("op") || !s.has("profile")) throw new IOException("Pair this tablet first.");
        JSONObject profile = s.getJSONObject("profile");
        String server = profile.getString("serverURL"), token = profile.getString("companionToken");
        List<NativeBridge.Book> books = missingBooks(server, token);
        int skipped = 0;
        for (int i = 0; i < books.size() && progress.next(i, books.size()); i++)
            if (!storeBook(server, token, books.get(i))) skipped++;
        return skipped;
    }

    /** False when this isn't the book's file any more, or the book is gone. */
    private boolean storeBook(String server, String token, NativeBridge.Book b) throws Exception {
        if (!onTablet(b)) return false;
        try (InputStream in = nativeIO.openBook(b.path)) {
            api.putBook(server, token, b.id, in, b.size);
            return true;
        } catch (FlooxApi.HttpStatus e) {
            if (e.status == 404 || e.status == 409 || e.status == 413 || e.status == 422) return false;
            throw e;
        }
    }

    /** The books whose file Floox lacks and this tablet has; the account's other tablets can have more. */
    private List<NativeBridge.Book> missingBooks(String server, String token) throws Exception {
        JSONArray books = api.books(server, token).getJSONArray("books");
        List<NativeBridge.Book> out = new ArrayList<>();
        for (int i = 0; i < books.length(); i++) {
            JSONObject b = books.getJSONObject(i);
            NativeBridge.Book book = new NativeBridge.Book(b.getString("id"), b.getString("path"), b.getLong("size"));
            if (onTablet(book)) out.add(book);
        }
        return out;
    }

    /** Only the exact path, canonically under /storage/, whose file is there in the listed size. */
    private boolean onTablet(NativeBridge.Book b) throws IOException {
        if (!b.path.equals(new File(b.path).getCanonicalPath())) return false;
        if (!b.path.startsWith("/storage/")) return false;
        long length = nativeIO.bookSize(b.path);
        // A PDF only grows at its end; any other file must be exactly the listed size.
        return length >= 0 && (b.path.toLowerCase(Locale.ROOT).endsWith(".pdf") ? length >= b.size : length == b.size);
    }

    /** Asks BOOX again to upload the moved notes, unless the server has them all. */
    public void uploadNotes() throws Exception {
        JSONObject s = store.read(STATE);
        if (s == null || s.has("op") || !s.has("profile") || !s.has("move") || s.getJSONObject("move").has("uploaded")) return;
        if (live(s.getJSONObject("profile"), nativeIO.read(CLUSTER), nativeIO.account()))
            bestEffort("start the notes upload", nativeIO::syncNotes);
    }

    private static final String NOT_ALLOWED = "BOOX does not let Floox Companion change these notes.";

    /** The Notes app's list, or null when this firmware doesn't share it. */
    private List<NativeBridge.Note> notes() {
        try { return nativeIO.notes(); }
        catch (Exception e) {
            listener.warning("Could not list the notes: " + e.getMessage(), e);
            return null;
        }
    }

    private static String optText(JSONObject o, String key) {
        String v = o.optString(key, "");
        return v.isEmpty() ? null : v;
    }

    private static boolean live(JSONObject profile, JSONObject map, NativeBridge.Account a) throws Exception {
        String id = clusterId(profile);
        return id.equals(map.optString("curClusterId")) && map.getJSONObject("clusterMap").has(id)
                && accountMatches(profile, a);
    }

    private static boolean accountMatches(JSONObject profile, NativeBridge.Account a) throws Exception {
        return a.loggedIn && profile.getString("nativeUid").equals(a.uid) && clusterId(profile).equals(a.clusterId);
    }

    private static String clusterId(JSONObject profile) throws Exception {
        return profile.getJSONObject("cluster").getString("clusterId");
    }

    /**
     * Enrolls with Floox using a single-use code, then switches ksync to it. Throws
     * {@link ReplacesPairing}, then {@link NotesWouldHide}, before any change unless
     * {@code answer} settles that.
     */
    public void pair(String server, String code, Answer answer) throws Exception {
        PairingRequest req = PairingRequest.of(server, code);
        JSONObject s = store.read(STATE);
        if (s != null && s.has("op") && UNPAIR.equals(s.getJSONObject("op").getString("kind"))) {
            runUnpair(s);
            s = null;
        }
        NativeBridge.Account a = nativeIO.account();
        // Floox adopts this identity when the user has none yet, which keeps the tablet's notes
        // visible: the signed-in account's, else that of the account the notes came from.
        List<NativeBridge.Note> rows = answer == Answer.HIDE ? null : notes();
        String owner = answer == Answer.HIDE ? null : a.loggedIn ? a.uid
                : rows == null ? nativeIO.notesAccountByFiles() : NotesMove.owner(rows, movableOwners(s), null);
        if (!NotesMove.account(owner)) owner = "";
        int notebooks = rows == null ? -1 : NotesMove.notebooks(rows, owner);
        if (answer == Answer.MOVE) {
            if (rows == null || owner.isEmpty()) throw new NotesWouldHide(notebooks, false, NOT_ALLOWED);
            requireWritable(rows, owner);
        }
        String current = answer == Answer.ASK ? pairedServer(s, a) : null;
        boolean sameServer = current != null && origin(current).equals(origin(req.server));
        if (current != null && !sameServer && !removed(s, current)) throw new ReplacesPairing(current, false);
        // A consumed or ambiguously consumed code is never redeemed twice.
        String digest = sha256(req.server + "\n" + req.code);
        JSONObject profile = digest.equals(enrolledDigest) ? enrolled : null;
        // Nothing to hide when the account has no notes here.
        boolean ask = answer == Answer.ASK || answer == Answer.REPLACE;
        boolean mayHide = ask && !owner.isEmpty() && (rows == null || !NotesMove.movable(rows, owner).isEmpty());
        if (profile == null) {
            JSONObject guard = store.read(REDEEM);
            if (guard != null && digest.equals(guard.optString("digest"))) throw new FreshCodeRequired();
            store.write(REDEEM, new JSONObject().put("digest", digest));
            try { profile = enroll(req, ask ? owner : ""); }
            catch (FlooxApi.HttpStatus e) {
                if (e.status != 409 || !ask || owner.isEmpty()) throw e;
                store.delete(REDEEM); // a refused identity leaves the code unused
                // The tablet offered the ID of the user it is paired as, which the server refuses for any other.
                if (sameServer && a.loggedIn && !removed(s, current)) throw new ReplacesPairing(current, true);
                if (mayHide) throw new NotesWouldHide(notebooks, e.canMoveNotes && rows != null, null);
                pair(server, code, Answer.HIDE);
                return;
            }
            enrolled = profile;
            enrolledDigest = digest;
        } else if (mayHide && !owner.equals(profile.getString("nativeUid"))) {
            throw new NotesWouldHide(notebooks, rows != null, null);
        }

        String uid = profile.getString("nativeUid");
        JSONObject move = s == null ? null : s.optJSONObject("move"); // an earlier pairing's undo list
        boolean moving = answer == Answer.MOVE && !owner.equals(uid);
        if (moving) {
            move = NotesMove.add(move, toMove(profile, rows, owner), owner, uid);
        } else if (move != null) NotesMove.via(move, uid);

        // An earlier pairing's baseline is the tablet before any Floox change: keep it.
        JSONObject baseline = s == null ? null : s.optJSONObject("baseline");
        if (baseline == null) baseline = captureBaseline(profile, a);
        JSONObject next = new JSONObject().put("profile", profile).put("baseline", baseline)
                .put("op", new JSONObject().put("kind", PAIR).put("step", 0).put("move", moving).put("paired", pairedBefore(s)));
        if (move != null) {
            move.remove("uploaded");
            next.put("move", move);
        }
        store.write(STATE, next);
        store.delete(REDEEM);
        enrolled = null;
        enrolledDigest = null;
        runPair(next);
    }

    /**
     * The server the tablet syncs with, whether or not this app remembers pairing it, or the one it
     * was paired with before an interrupted operation; null when there is none to lose.
     */
    private String pairedServer(JSONObject s, NativeBridge.Account a) throws Exception {
        if (s != null && s.has("op")) return pairedBefore(s) ? s.getJSONObject("profile").getString("serverURL") : null;
        JSONObject map = nativeIO.read(CLUSTER);
        String id = map.optString("curClusterId");
        return a.loggedIn && owned(id) && id.equals(a.clusterId) ? origin(hostOf(id, map, null)) : null;
    }

    /** The server says it removed this tablet: there is no pairing left to lose. */
    private boolean removed(JSONObject s, String server) {
        try {
            JSONObject profile = s == null ? null : s.optJSONObject("profile");
            return profile != null && origin(server).equals(origin(profile.getString("serverURL")))
                    && api.status(profile.getString("serverURL"), profile.getString("companionToken")) == 401;
        } catch (Exception e) { return false; }
    }

    private JSONObject enroll(PairingRequest req, String nativeUid) throws Exception {
        String deviceId = nativeIO.read(SYSTEM).optString("deviceUniqueId", "");
        if (deviceId.isEmpty()) deviceId = nativeIO.androidId();
        if (deviceId == null || deviceId.isEmpty()) throw new IOException("this tablet has no device identity");
        JSONObject body = new JSONObject().put("code", req.code).put("installationId", installationId())
                .put("nativeDeviceId", deviceId).put("model", nativeIO.model() == null ? "" : nativeIO.model())
                .put("nativeUid", nativeUid).put("preserveNativeIdentity", !nativeUid.isEmpty());
        return EnrollmentProfile.validate(req.server, api.enroll(req.server, body));
    }

    private static final Pattern NOTEBOOK = Pattern.compile("([0-9a-f]{24})-[0-9a-f]{32}\\.cblite2");

    /** The account with the most notebooks: ksync keeps one database per notebook, named {uid}-{notebook}.cblite2. */
    static String notesAccount(String[] databases) {
        Map<String, Integer> notebooks = new TreeMap<>();
        if (databases != null)
            for (String name : databases) {
                Matcher m = NOTEBOOK.matcher(name);
                if (m.matches()) notebooks.merge(m.group(1), 1, Integer::sum);
            }
        return NotesMove.most(notebooks);
    }

    /** Continues an interrupted pairing or unpairing; does nothing when none is in flight. */
    public void resume() throws Exception {
        JSONObject s = store.read(STATE);
        if (s == null || !s.has("op")) return;
        if (PAIR.equals(s.getJSONObject("op").getString("kind"))) runPair(s);
        else runUnpair(s);
    }

    /** Returns the tablet to its pre-pairing server, removing Floox's entries and what would get in the way (see {@link #scope}). */
    public void unpair() throws Exception {
        JSONObject s = store.read(STATE);
        JSONObject op = s == null ? null : s.optJSONObject("op");
        if (s != null && op == null && !s.has("profile")) { // only the notes are left to give back
            try { returnNotes(s.getJSONObject("move")); }
            catch (Exception e) { throw notReturned(e); }
            store.delete(STATE);
            return;
        }
        if (op == null || !UNPAIR.equals(op.getString("kind"))) {
            // Fixed once at the start: later steps sign out and switch away from what identifies Floox without saved state.
            JSONObject map = nativeIO.read(CLUSTER);
            NativeBridge.Account a = nativeIO.account();
            JSONArray marker = parseMarker(nativeIO.readMarker());
            JSONObject scope = scope(s == null ? null : s.optJSONObject("profile"), map, marker, a);
            if (s == null) {
                if (present(map, marker, scope).isEmpty() && scope.getJSONArray("ids").length() == 0)
                    return; // nothing of Floox on this tablet
                s = new JSONObject();
            }
            s.put("op", new JSONObject().put("kind", UNPAIR).put("step", 0).put("scope", scope));
            store.write(STATE, s);
        }
        runUnpair(s);
    }

    /**
     * What unpairing removes; every other entry stays, including PowerSync ones that point at
     * other servers. Returned as {"ids": [...], "origin": "scheme://host:port"} (origin optional):
     * <ul>
     * <li>Floox's own entry: the cluster id of the saved enrollment.</li>
     * <li>Any entry, in ksync's list or the marker file and whatever its id, whose onyxHostBaseUrl
     * is on the Floox server's origin: a leftover of an earlier PowerSync, Alexandria or Floox
     * pairing with this same server, which would come back as a dead duplicate of it.</li>
     * <li>Without saved state (app data cleared), the Floox server is the {@code powersync_*}
     * entry the tablet has selected or whose account is signed in: the pairing the user sees.</li>
     * </ul>
     * A curClusterId left pointing at a removed or missing entry is moved to the server unpairing
     * returns to ({@link #target}); the marker file is deleted only when nothing else is left in it
     * and there was none before pairing.
     */
    static JSONObject scope(JSONObject profile, JSONObject map, JSONArray marker, NativeBridge.Account a) throws Exception {
        JSONArray ids = new JSONArray();
        String origin = null;
        if (profile != null) {
            ids.put(clusterId(profile));
            origin = origin(profile.getString("serverURL"));
        } else {
            Set<String> current = new LinkedHashSet<>();
            String cur = map.optString("curClusterId", "");
            if (owned(cur)) current.add(cur);
            if (a.loggedIn && owned(a.clusterId)) current.add(a.clusterId);
            for (String id : current) {
                ids.put(id);
                if (origin == null) origin = origin(hostOf(id, map, marker));
            }
        }
        JSONObject scope = new JSONObject().put("ids", ids);
        if (origin != null) scope.put("origin", origin);
        return scope;
    }

    /** Whether the entry {@code id} with this host object (clusterHost or marker host) is in the scope. */
    static boolean inScope(String id, JSONObject host, JSONObject scope) throws Exception {
        JSONArray ids = scope.getJSONArray("ids");
        for (int i = 0; i < ids.length(); i++) if (ids.getString(i).equals(id)) return true;
        String origin = scope.optString("origin", null);
        return origin != null && host != null && origin.equals(origin(host.optString("onyxHostBaseUrl", null)));
    }

    /** Ids of in-scope entries present in ksync's list or the marker file. */
    static Set<String> present(JSONObject map, JSONArray marker, JSONObject scope) throws Exception {
        Set<String> ids = new LinkedHashSet<>();
        JSONObject entries = map.getJSONObject("clusterMap");
        for (Iterator<String> k = entries.keys(); k.hasNext(); ) {
            String id = k.next();
            JSONObject e = entries.optJSONObject(id);
            if (inScope(id, e == null ? null : e.optJSONObject("clusterHost"), scope)) ids.add(id);
        }
        if (marker != null)
            for (int i = 0; i < marker.length(); i++) {
                JSONObject m = marker.getJSONObject(i);
                String id = m.optString("serverId");
                if (inScope(id, m.optJSONObject("host"), scope)) ids.add(id);
            }
        return ids;
    }

    private static JSONObject hostOf(String id, JSONObject map, JSONArray marker) throws Exception {
        JSONObject e = map.getJSONObject("clusterMap").optJSONObject(id);
        if (e != null && e.optJSONObject("clusterHost") != null) return e.getJSONObject("clusterHost");
        if (marker != null)
            for (int i = 0; i < marker.length(); i++)
                if (id.equals(marker.getJSONObject(i).optString("serverId"))) return marker.getJSONObject(i).optJSONObject("host");
        return null;
    }

    private static String origin(JSONObject host) { return host == null ? null : origin(host.optString("onyxHostBaseUrl", null)); }

    /** scheme://host[:port], lower-cased, or null when the URL has none. */
    static String origin(String url) {
        if (url == null) return null;
        try {
            URI u = URI.create(url.trim());
            if (u.getScheme() == null || u.getHost() == null) return null;
            return (u.getScheme() + "://" + u.getHost() + (u.getPort() < 0 ? "" : ":" + u.getPort())).toLowerCase(java.util.Locale.ROOT);
        } catch (IllegalArgumentException e) {
            return null;
        }
    }

    private JSONObject captureBaseline(JSONObject profile, NativeBridge.Account a) throws Exception {
        JSONObject b = new JSONObject();
        if (a.loggedIn && !owned(a.clusterId)) b.put("uid", a.uid);
        JSONObject map = nativeIO.read(CLUSTER);
        String cur = map.optString("curClusterId", "");
        if (!cur.isEmpty() && !owned(cur)) {
            b.put("clusterId", cur);
            JSONObject entry = map.getJSONObject("clusterMap").optJSONObject(cur);
            if (entry != null) b.put("entry", entry);
        }
        JSONObject config = nativeIO.read(SYSTEM).getJSONObject("configMap");
        b.put("flags", new JSONObject().put("notes", config.optString(NOTES, "false")).put("reader", config.optString(READER, "false")));
        byte[] raw = nativeIO.readMarker();
        if (raw != null) {
            JSONArray all = parseMarker(raw), kept = without(all, scope(profile, map, all, NativeBridge.Account.SIGNED_OUT));
            byte[] keep = kept.length() == all.length() ? raw : kept.toString().getBytes(StandardCharsets.UTF_8);
            b.put("marker", Base64.getEncoder().encodeToString(keep));
        }
        return b;
    }

    private void runPair(JSONObject s) throws Exception {
        JSONObject profile = s.getJSONObject("profile"), op = s.getJSONObject("op");
        JSONObject cluster = profile.getJSONObject("cluster");
        String id = cluster.getString("clusterId");
        boolean moving = op.optBoolean("move");
        PairStep[] steps = PairStep.values();
        for (int i = op.getInt("step"); i < steps.length; i++) {
            if (moving || steps[i] != PairStep.RELEASE_NOTES && steps[i] != PairStep.CONFIRM_NOTES) listener.step(PAIR, steps[i].name());
            switch (steps[i]) {
                case FLAGS_OFF -> setFlags("false", "false");
                case CLUSTER_MAP -> {
                    JSONObject map = nativeIO.read(CLUSTER);
                    JSONObject entries = map.getJSONObject("clusterMap"), existing = entries.optJSONObject(id);
                    if (existing == null || !NativeConfig.canonical(existing).equals(NativeConfig.canonical(cluster))) {
                        entries.put(id, cluster); // a leftover entry with this id is overwritten
                        fixSize(map);
                        nativeIO.write(CLUSTER, map);
                    }
                }
                case MARKER -> {
                    byte[] raw = nativeIO.readMarker();
                    JSONArray all = raw == null ? new JSONArray() : parseMarker(raw), next = new JSONArray();
                    for (int j = 0; j < all.length(); j++)
                        if (!id.equals(all.getJSONObject(j).optString("serverId"))) next.put(all.get(j));
                    next.put(EnrollmentProfile.marker(profile));
                    if (raw == null || !NativeConfig.canonical(all).equals(NativeConfig.canonical(next)))
                        nativeIO.writeMarker(next.toString().getBytes(StandardCharsets.UTF_8));
                }
                case REFRESH -> {
                    nativeIO.refreshClusters();
                    JSONObject entry = nativeIO.read(CLUSTER).getJSONObject("clusterMap").optJSONObject(id);
                    if (entry == null || entry.optJSONObject("clusterHost") == null
                            || !NativeConfig.canonical(entry.getJSONObject("clusterHost")).equals(NativeConfig.canonical(cluster.getJSONObject("clusterHost"))))
                        throw new IOException("ksync dropped the Floox server when refreshing its server list");
                }
                case SELECT -> {
                    if (!id.equals(nativeIO.read(CLUSTER).optString("curClusterId"))) nativeIO.switchCluster(id);
                }
                case RELEASE_NOTES -> {
                    if (moving) releaseNotes(s.getJSONObject("move"));
                }
                case SIGN_IN -> {
                    // Enrollment issued fresh credentials: an account signed in with older ones is signed out first.
                    if (nativeIO.account().loggedIn) bestEffort("sign out", nativeIO::logout);
                    JSONObject account = profile.getJSONObject("account");
                    nativeIO.login(account.getString("account"), account.getString("code"));
                    if (!accountMatches(profile, nativeIO.account()))
                        throw new IOException("the signed-in BOOX account does not match the Floox library");
                }
                case FLAGS_ON -> setFlags("true", "true");
                case LIBRARY_RESTART -> bestEffort("restart the Library sync", nativeIO::restartLibraryReplicator);
                case CONFIRM_NOTES -> {
                    // Notes still left after a second try are shown by status().
                    if (moving && !notesTakenOver(s.getJSONObject("move"), profile.getString("nativeUid")) && !op.optBoolean("again")) {
                        op.put("again", true);
                        i = PairStep.RELEASE_NOTES.ordinal() - 1;
                    } else {
                        // BOOX's own upload after sign-in is dropped, since signing in turns note sync off.
                        bestEffort("start the notes upload", nativeIO::syncNotes);
                    }
                }
            }
            op.put("step", i + 1);
            store.write(STATE, s);
        }
        s.remove("op");
        store.write(STATE, s);
    }

    /** Turns the listed notes into notes made while signed out, which the next sign-in takes over. */
    private void releaseNotes(JSONObject move) throws Exception {
        if (nativeIO.account().loggedIn) {
            bestEffort("sign out", nativeIO::logout);
            if (nativeIO.account().loggedIn) throw new IOException("BOOX did not sign out, so your notes were not moved yet. Continue to try again.");
        }
        try { nativeIO.reassignNotes(NotesMove.now(move), move.getString("from"), NotesMove.SIGNED_OUT); }
        catch (Exception e) { throw notesTrouble(e); }
    }

    /** Waits up to a minute for BOOX to give the listed notes to the Floox account. */
    private boolean notesTakenOver(JSONObject move, String uid) throws Exception {
        for (int i = 0; ; i++) {
            try { if (NotesMove.left(nativeIO.notes(), move, uid).isEmpty()) return true; }
            catch (Exception e) { throw notesTrouble(e); }
            if (i == 60) return false;
            nativeIO.sleep(1000);
        }
    }

    private static IOException notesTrouble(Exception e) {
        return new IOException("The BOOX Notes app did not answer. Your notes are still on this tablet. Open Notes once, then continue here, or unpair to put them back.", e);
    }

    /** Gives the listed notes that a sign-in took over, or that still wait for one, back to their first owner. */
    private void returnNotes(JSONObject move) throws Exception {
        JSONObject ids = move.getJSONObject("ids");
        Map<String, List<String>> owners = new TreeMap<>();
        for (String id : NotesMove.ids(move)) owners.computeIfAbsent(ids.getString(id), k -> new ArrayList<>()).add(id);
        for (Map.Entry<String, List<String>> e : owners.entrySet())
            for (String now : NotesMove.owners(move))
                if (!now.equals(e.getKey())) nativeIO.reassignNotes(e.getValue(), now, e.getKey());
    }

    private NotesNotReturned notReturned(Exception e) {
        listener.warning("Could not give the notes back: " + e.getMessage(), e);
        return new NotesNotReturned();
    }

    private void runUnpair(JSONObject s) throws Exception {
        JSONObject baseline = s.optJSONObject("baseline"), op = s.getJSONObject("op"), scope = op.getJSONObject("scope");
        UnpairStep[] steps = UnpairStep.values();
        for (int i = op.getInt("step"); i < steps.length; i++) {
            listener.step(UNPAIR, steps[i].name());
            switch (steps[i]) {
                case FLAGS_OFF -> setFlags("false", "false");
                case SIGN_OUT -> {
                    NativeBridge.Account a = nativeIO.account();
                    // Switching servers signs out natively anyway; this only makes it explicit.
                    if (a.loggedIn && owned(a.clusterId)) bestEffort("sign out", nativeIO::logout);
                }
                case RETURN_NOTES -> {
                    // A failure must not block unpairing: the undo list stays for another try.
                    if (s.has("move")) {
                        try {
                            returnNotes(s.getJSONObject("move"));
                            s.remove("move");
                        } catch (Exception e) { notReturned(e); }
                    }
                }
                case SELECT_BASELINE -> {
                    JSONObject map = nativeIO.read(CLUSTER);
                    String target = target(map, baseline, scope);
                    JSONObject entries = map.getJSONObject("clusterMap");
                    if (!entries.has(target)) {
                        entries.put(target, baseline.getJSONObject("entry"));
                        fixSize(map);
                        nativeIO.write(CLUSTER, map);
                    }
                    if (!target.equals(map.optString("curClusterId"))) nativeIO.switchCluster(target);
                }
                case CLUSTER_MAP, CLUSTER_MAP_AGAIN -> removeEntries(baseline, scope);
                case MARKER -> restoreMarker(baseline, scope);
                case REFRESH -> bestEffort("refresh the server list", nativeIO::refreshClusters);
                case FLAGS_RESTORE -> {
                    // Sync stays off unless the BOOX account from before pairing is still signed in
                    // (an interrupted pairing that never reached the switch).
                    NativeBridge.Account a = nativeIO.account();
                    JSONObject flags = baseline == null ? null : baseline.optJSONObject("flags");
                    if (flags != null && a.loggedIn && !owned(a.clusterId))
                        setFlags(flags.getString("notes"), flags.getString("reader"));
                }
            }
            op.put("step", i + 1);
            store.write(STATE, s);
        }
        if (s.has("move")) {
            store.write(STATE, new JSONObject().put("move", s.getJSONObject("move")));
            throw new NotesNotReturned();
        }
        store.delete(STATE);
    }

    /**
     * The server to return to: the baseline one, else the current stock one, else "en", else any
     * stock one. Neither a {@code powersync_*} entry nor one in the unpair scope is a candidate.
     */
    static String target(JSONObject map, JSONObject baseline, JSONObject scope) throws Exception {
        JSONObject entries = map.getJSONObject("clusterMap");
        if (baseline != null && baseline.has("clusterId")) {
            String b = baseline.getString("clusterId");
            JSONObject e = entries.has(b) ? entries.optJSONObject(b) : baseline.optJSONObject("entry");
            if (e != null && !inScope(b, e.optJSONObject("clusterHost"), scope)) return b;
        }
        String cur = map.optString("curClusterId", "");
        if (stock(cur, entries, scope)) return cur;
        if (stock("en", entries, scope)) return "en";
        List<String> stock = new ArrayList<>();
        for (Iterator<String> k = entries.keys(); k.hasNext(); ) {
            String key = k.next();
            if (stock(key, entries, scope)) stock.add(key);
        }
        if (stock.isEmpty()) throw new IOException("ksync lists no BOOX server to return to");
        Collections.sort(stock);
        return stock.get(0);
    }

    private static boolean stock(String id, JSONObject entries, JSONObject scope) throws Exception {
        JSONObject e = entries.optJSONObject(id);
        return e != null && !owned(id) && !inScope(id, e.optJSONObject("clusterHost"), scope);
    }

    private void removeEntries(JSONObject baseline, JSONObject scope) throws Exception {
        JSONObject map = nativeIO.read(CLUSTER);
        JSONObject entries = map.getJSONObject("clusterMap");
        boolean changed = false;
        for (String id : present(map, null, scope)) {
            entries.remove(id);
            changed = true;
        }
        if (!entries.has(map.optString("curClusterId", ""))) { // stale pointer to a removed or missing entry
            map.put("curClusterId", target(map, baseline, scope));
            changed = true;
        }
        if (changed) {
            fixSize(map);
            nativeIO.write(CLUSTER, map);
        }
    }

    private void restoreMarker(JSONObject baseline, JSONObject scope) throws Exception {
        byte[] raw = nativeIO.readMarker();
        byte[] before = baseline != null && baseline.has("marker") ? Base64.getDecoder().decode(baseline.getString("marker")) : null;
        if (raw == null) {
            if (before != null) nativeIO.writeMarker(before);
            return;
        }
        JSONArray all = parseMarker(raw), kept = without(all, scope);
        if (before != null && NativeConfig.canonical(kept).equals(NativeConfig.canonical(parseMarker(before)))) {
            if (!Arrays.equals(raw, before)) nativeIO.writeMarker(before); // exact original bytes
        } else if (before == null && kept.length() == 0) {
            nativeIO.deleteMarker();
        } else if (kept.length() != all.length()) {
            nativeIO.writeMarker(kept.toString().getBytes(StandardCharsets.UTF_8));
        }
    }

    private void setFlags(String notes, String reader) throws Exception {
        JSONObject system = nativeIO.read(SYSTEM);
        JSONObject config = system.getJSONObject("configMap");
        if (notes.equals(config.opt(NOTES)) && reader.equals(config.opt(READER))) return;
        config.put(NOTES, notes).put(READER, reader);
        nativeIO.write(SYSTEM, system);
    }

    interface Action { void run() throws Exception; }

    /** Steps whose failure must not block pairing or unpairing; reported as warnings. */
    private void bestEffort(String what, Action action) {
        try { action.run(); }
        catch (Exception e) { listener.warning("Could not " + what + ": " + e.getMessage(), e); }
    }

    private static JSONArray without(JSONArray all, JSONObject scope) throws Exception {
        JSONArray kept = new JSONArray();
        for (int i = 0; i < all.length(); i++) {
            JSONObject m = all.getJSONObject(i);
            if (!inScope(m.optString("serverId"), m.optJSONObject("host"), scope)) kept.put(m);
        }
        return kept;
    }

    static JSONArray parseMarker(byte[] raw) throws Exception {
        if (raw == null) return null;
        String text = new String(raw, StandardCharsets.UTF_8).trim();
        return text.isEmpty() ? new JSONArray() : new JSONArray(text);
    }

    private static void fixSize(JSONObject map) throws Exception {
        if (map.has("clusterMapSize")) map.put("clusterMapSize", map.getJSONObject("clusterMap").length());
    }

    String installationId() throws Exception {
        JSONObject v = store.read(INSTALLATION);
        if (v == null) {
            v = new JSONObject().put("id", UUID.randomUUID().toString());
            store.write(INSTALLATION, v);
        }
        return v.getString("id");
    }

    private static String sha256(String s) throws Exception {
        byte[] d = MessageDigest.getInstance("SHA-256").digest(s.getBytes(StandardCharsets.UTF_8));
        StringBuilder out = new StringBuilder();
        for (byte b : d) out.append(String.format(java.util.Locale.ROOT, "%02x", b & 255));
        return out.toString();
    }
}
