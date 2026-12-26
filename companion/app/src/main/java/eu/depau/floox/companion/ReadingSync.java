package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.HashMap;
import java.util.Map;

/**
 * Sends what BOOX keeps to itself: the reading statistics, which it only syncs with its Chinese
 * servers, and the position in books it closed without syncing. BOOX notices a new position only
 * when a book is closed with Back and a page was turned since it last came to the front, so what
 * was read before the tablet slept is missed. For those books this asks BOOX for its own full sync.
 */
final class ReadingSync {
    /** {"uid", "from", "for", "after"}: see {@link #cursor}. */
    static final String STATE = "reading";
    /** BOOX saves a book's position within a moment of the last event in its reading log. */
    private static final long SLACK = 60_000;
    /** The events Floox uses: opened, page turned, annotated, closed, finished. */
    private static final String TYPES = " 0 1 2 5 6 ";

    interface Warnings { void warning(String message, Exception cause); }

    private final NativeBridge nativeIO;
    private final StateStore store;
    private final FlooxApi api;
    private final Warnings warnings;

    ReadingSync(NativeBridge nativeIO, StateStore store, FlooxApi api, Warnings warnings) {
        this.nativeIO = nativeIO;
        this.store = store;
        this.api = api;
        this.warnings = warnings;
    }

    /**
     * Returns false when the tablet isn't paired. Without {@code force} it does nothing, not even a
     * request, when nothing was read since the last complete run.
     */
    boolean run(boolean force) throws Exception {
        synchronized (ReadingSync.class) {
            JSONObject s = store.read(PairingMachine.STATE);
            if (s == null || !s.has("op") && !s.has("profile")) return false;
            if (s.has("op")) return true; // pairing or unpairing right now
            JSONObject profile = s.getJSONObject("profile");
            if (!PairingMachine.live(profile, nativeIO.read(NativeBridge.CLUSTER), nativeIO.account())) return true;
            String server = profile.getString("serverURL"), token = profile.getString("companionToken");
            JSONObject cursor = cursor(profile.getString("nativeUid"), token);
            JSONArray events = nativeIO.readingLog(cursor.getLong("after"));
            if (events.length() == 0 && !force) return true;
            positions(server, token);
            while (events.length() > 0) {
                JSONArray wanted = new JSONArray();
                for (int i = 0; i < events.length(); i++)
                    if (TYPES.contains(" " + events.getJSONObject(i).optInt("type", -1) + " ")) wanted.put(events.get(i));
                if (wanted.length() > 0) api.statistics(server, token, wanted);
                store.write(STATE, cursor.put("after", events.getJSONObject(events.length() - 1).getLong("id")));
                events = nativeIO.readingLog(cursor.getLong("after"));
            }
            return true;
        }
    }

    /**
     * Where to go on in the reading log. A new pairing of the same user starts over, as the server
     * may be a new one and keeps no doubles. For another user it starts now: BOOX doesn't tell
     * Floox users apart in the log, and what the previous one read is not theirs.
     */
    private JSONObject cursor(String uid, String token) throws Exception {
        JSONObject c = store.read(STATE);
        if (c == null) c = new JSONObject().put("uid", uid).put("from", 0);
        else if (!uid.equals(c.getString("uid"))) c = new JSONObject().put("uid", uid).put("from", nativeIO.lastReadingLogId());
        if (!token.equals(c.optString("for"))) store.write(STATE, c.put("for", token).put("after", c.getLong("from")));
        return c;
    }

    private void positions(String server, String token) throws Exception {
        JSONArray read = api.books(server, token).optJSONArray("read");
        if (read == null) return; // an older server
        Map<String, JSONObject> there = new HashMap<>();
        for (int i = 0; i < read.length(); i++) there.put(read.getJSONObject(i).getString("id"), read.getJSONObject(i));
        for (NativeBridge.Reading here : nativeIO.readings()) {
            JSONObject b = there.get(here.id);
            if (b == null || here.progress.equals(b.getString("progress"))) continue;
            // The library sync copies the time of a reading on another tablet, but not its position.
            // Only this tablet's own log shows that it was the last one to read the book.
            long last = nativeIO.lastRead(here.id);
            if (last == 0 || last < b.getLong("lastAccess") - SLACK) continue;
            try { nativeIO.syncBook(here.id, here.path); }
            catch (Exception e) { warnings.warning("Could not sync a book: " + e.getMessage(), e); }
        }
    }
}
