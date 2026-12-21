package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Iterator;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.TreeMap;

/**
 * Which notes move to the Floox account, and the undo list that gives them back. BOOX takes over
 * notes made while signed out at the next sign-in, so a move changes their owner to
 * {@link #SIGNED_OUT} and signs in. Only the owner ever changes.
 *
 * <p>The undo list, saved before the first change:
 * {"from": account being moved, "now": [IDs of this move], "ids": {id: owner before any move},
 * "via": [owners given by moves]}.
 * It outlives a move to a second server, so unpairing still finds the first owner.
 */
final class NotesMove {
    /** Owner of the notes made while no account is signed in. */
    static final String SIGNED_OUT = "share_user";

    private NotesMove() {}

    /** Whether the owner is a BOOX account, whose ID Floox can also adopt. */
    static boolean account(String owner) { return owner != null && owner.matches("[0-9a-f]{24}"); }

    /** The account with the most notebooks, among {@code allowed} unless that is empty; null when there is none. */
    static String owner(List<NativeBridge.Note> rows, Set<String> allowed, String except) {
        Map<String, Integer> notebooks = new TreeMap<>();
        for (NativeBridge.Note n : rows)
            if (n.isNotebook() && account(n.owner) && !n.owner.equals(except) && (allowed.isEmpty() || allowed.contains(n.owner)))
                notebooks.merge(n.owner, 1, Integer::sum);
        return most(notebooks);
    }

    static String most(Map<String, Integer> notebooks) {
        String best = null;
        for (Map.Entry<String, Integer> e : notebooks.entrySet())
            if (best == null || e.getValue() > notebooks.get(best)) best = e.getKey();
        return best;
    }

    static int notebooks(List<NativeBridge.Note> rows, String owner) {
        int n = 0;
        for (NativeBridge.Note r : rows) if (r.isNotebook() && r.owner.equals(owner)) n++;
        return n;
    }

    /** What can move: everything of the account except notes already deleted for good. */
    static List<NativeBridge.Note> movable(List<NativeBridge.Note> rows, String owner) {
        List<NativeBridge.Note> out = new ArrayList<>();
        for (NativeBridge.Note r : rows) if (r.owner.equals(owner) && r.status != NativeBridge.Note.PURGED) out.add(r);
        return out;
    }

    /** Starts a move of these notes, all owned by {@code from}, on an undo list (null for a new one); an earlier entry keeps its first owner. */
    static JSONObject add(JSONObject move, List<NativeBridge.Note> notes, String from, String to) throws JSONException {
        if (move == null) move = new JSONObject().put("ids", new JSONObject()).put("via", new JSONArray().put(SIGNED_OUT));
        JSONObject ids = move.getJSONObject("ids");
        JSONArray now = new JSONArray();
        for (NativeBridge.Note n : notes) {
            now.put(n.id);
            if (!ids.has(n.id)) ids.put(n.id, from);
        }
        move.put("from", from).put("now", now);
        via(move, to);
        return move;
    }

    /** Records an account that sign-in may give the listed notes to. */
    static void via(JSONObject move, String to) throws JSONException {
        if (!owners(move).contains(to)) move.getJSONArray("via").put(to);
    }

    /** The owners our own changes, or the sign-ins after them, gave the listed notes. */
    static Set<String> owners(JSONObject move) throws JSONException { return strings(move.getJSONArray("via")); }

    /** The notes that change owner in the current move. */
    static Set<String> now(JSONObject move) throws JSONException { return strings(move.getJSONArray("now")); }

    private static Set<String> strings(JSONArray from) throws JSONException {
        Set<String> out = new LinkedHashSet<>();
        for (int i = 0; i < from.length(); i++) out.add(from.getString(i));
        return out;
    }

    static List<String> ids(JSONObject move) throws JSONException {
        List<String> out = new ArrayList<>();
        for (Iterator<String> k = move.getJSONObject("ids").keys(); k.hasNext(); ) out.add(k.next());
        Collections.sort(out);
        return out;
    }

    /** The listed notes that the Floox account {@code uid} has not taken over. */
    static List<NativeBridge.Note> left(List<NativeBridge.Note> rows, JSONObject move, String uid) throws JSONException {
        JSONObject ids = move.getJSONObject("ids");
        Set<String> now = now(move);
        String from = move.getString("from");
        List<NativeBridge.Note> out = new ArrayList<>();
        for (NativeBridge.Note n : rows)
            if (!n.owner.equals(uid) && (n.owner.equals(SIGNED_OUT) && ids.has(n.id) || n.owner.equals(from) && now.contains(n.id))) out.add(n);
        return out;
    }

    /**
     * The files of a notebook that ksync uploads, named as on the server: {notebook}/shape/{name}...
     * ksync skips empty files, and strokes whose names it can't parse.
     */
    static List<String> files(File ksync, String notebook) {
        if (!notebook.matches("[0-9A-Za-z_-]{1,80}")) throw new IllegalArgumentException("unexpected notebook ID");
        List<String> out = new ArrayList<>();
        File doc = new File(ksync, "document/" + notebook);
        String page = "[^#]+#[^#]+#";
        for (String dir : new String[]{"shape", "virtual/page/pb", "virtual/doc/pb", "resource/data"})
            list(new File(doc, dir), dir.equals("shape") ? page + "[^#]+\\.zip" : ".+", notebook + "/" + dir + "/", out);
        File[] pages = new File(ksync, "point/" + notebook).listFiles(File::isDirectory);
        if (pages != null) for (File p : pages) list(p, page + "points", notebook + "/point/", out);
        return out;
    }

    private static void list(File dir, String name, String prefix, List<String> out) {
        File[] files = dir.listFiles();
        if (files == null) return;
        for (File f : files) if (f.isFile() && f.length() > 0 && f.getName().matches(name)) out.add(prefix + f.getName());
    }
}
