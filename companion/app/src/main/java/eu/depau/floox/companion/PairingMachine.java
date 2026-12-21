// Pairing order derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/{TransitionController,SetupFlow}.java, Apache-2.0.
package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Base64;
import java.util.Collections;
import java.util.Iterator;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Set;
import java.util.UUID;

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

    enum PairStep { FLAGS_OFF, CLUSTER_MAP, MARKER, REFRESH, SELECT, SIGN_IN, FLAGS_ON, LIBRARY_RESTART }

    enum UnpairStep { FLAGS_OFF, SIGN_OUT, SELECT_BASELINE, CLUSTER_MAP, MARKER, REFRESH, CLUSTER_MAP_AGAIN, FLAGS_RESTORE }

    public interface Listener {
        default void step(String operation, String step) {}

        default void warning(String message, Exception cause) {}
    }

    /** The pairing code may already have been consumed by an interrupted attempt. */
    public static final class FreshCodeRequired extends IOException {
        FreshCodeRequired() { super("This pairing code may already have been used. Get a new code in Floox."); }
    }

    public static final class Status {
        /** Live: the Floox server is selected and its account is signed in. */
        public boolean paired;
        /** "pair" or "unpair" when an operation was interrupted, else null. */
        public String operation;
        /** Floox-owned servers are in ksync's server list or the marker file. */
        public boolean flooxEntries;
        public boolean canUnpair;
        /** A BOOX (non-Floox) account is signed in. */
        public boolean onyxSignedIn;
        public String server;
        public boolean insecure;
        /** The server answered 401 to the companion token: the tablet was removed in Floox. */
        public boolean removed;
        public boolean serverUnreachable;
        public boolean markerReadable = true;
    }

    private final NativeBridge nativeIO;
    private final StateStore store;
    private final FlooxApi api;
    private Listener listener = new Listener() {};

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
        st.paired = op == null && profile != null && live(profile, map, a);
        st.flooxEntries = !ownedIds(map, marker, null).isEmpty();
        st.canUnpair = st.paired || st.flooxEntries || s != null || (a.loggedIn && owned(a.clusterId));
        st.onyxSignedIn = a.loggedIn && !owned(a.clusterId);
        if (profile != null) {
            st.server = profile.getString("serverURL");
            st.insecure = st.server.startsWith("http:");
            try { st.removed = api.status(st.server, profile.getString("companionToken")) == 401; }
            catch (Exception e) { st.serverUnreachable = true; }
        }
        return st;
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

    /** Enrolls with Floox using a single-use code, then switches ksync to it. */
    public void pair(String server, String code) throws Exception {
        PairingRequest req = PairingRequest.of(server, code);
        JSONObject s = store.read(STATE);
        if (s != null && s.has("op") && UNPAIR.equals(s.getJSONObject("op").getString("kind"))) {
            runUnpair(s);
            s = null;
        }
        // A consumed or ambiguously consumed code is never redeemed twice.
        String digest = sha256(req.server + "\n" + req.code);
        JSONObject guard = store.read(REDEEM);
        if (guard != null && digest.equals(guard.optString("digest"))) throw new FreshCodeRequired();
        store.write(REDEEM, new JSONObject().put("digest", digest));

        String deviceId = nativeIO.read(SYSTEM).optString("deviceUniqueId", "");
        if (deviceId.isEmpty()) deviceId = nativeIO.androidId();
        if (deviceId == null || deviceId.isEmpty()) throw new IOException("this tablet has no device identity");
        NativeBridge.Account a = nativeIO.account();
        // Floox adopts the signed-in account's library identity when the user has none yet.
        String nativeUid = a.loggedIn && a.uid != null && a.uid.matches("[0-9a-f]{24}") ? a.uid : "";
        JSONObject body = new JSONObject().put("code", req.code).put("installationId", installationId())
                .put("nativeDeviceId", deviceId).put("model", nativeIO.model() == null ? "" : nativeIO.model())
                .put("nativeUid", nativeUid).put("preserveNativeIdentity", !nativeUid.isEmpty());
        JSONObject profile = EnrollmentProfile.validate(req.server, api.enroll(req.server, body));

        // An earlier pairing's baseline is the tablet before any Floox change: keep it.
        JSONObject baseline = s == null ? null : s.optJSONObject("baseline");
        if (baseline == null) baseline = captureBaseline();
        JSONObject next = new JSONObject().put("profile", profile).put("baseline", baseline)
                .put("op", new JSONObject().put("kind", PAIR).put("step", 0));
        store.write(STATE, next);
        store.delete(REDEEM);
        runPair(next);
    }

    /** Continues an interrupted pairing or unpairing; does nothing when none is in flight. */
    public void resume() throws Exception {
        JSONObject s = store.read(STATE);
        if (s == null || !s.has("op")) return;
        if (PAIR.equals(s.getJSONObject("op").getString("kind"))) runPair(s);
        else runUnpair(s);
    }

    /** Returns the tablet to its pre-pairing server, removing every Floox-owned entry. */
    public void unpair() throws Exception {
        JSONObject s = store.read(STATE);
        if (s == null) {
            JSONObject map = nativeIO.read(CLUSTER);
            NativeBridge.Account a = nativeIO.account();
            if (ownedIds(map, parseMarker(nativeIO.readMarker()), null).isEmpty() && !(a.loggedIn && owned(a.clusterId)))
                return; // nothing of Floox on this tablet
            s = new JSONObject();
        }
        JSONObject op = s.optJSONObject("op");
        if (op == null || !UNPAIR.equals(op.getString("kind"))) {
            s.put("op", new JSONObject().put("kind", UNPAIR).put("step", 0));
            store.write(STATE, s);
        }
        runUnpair(s);
    }

    private JSONObject captureBaseline() throws Exception {
        JSONObject b = new JSONObject();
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
            JSONArray all = parseMarker(raw), kept = withoutOwned(all, null);
            byte[] keep = kept.length() == all.length() ? raw : kept.toString().getBytes(StandardCharsets.UTF_8);
            b.put("marker", Base64.getEncoder().encodeToString(keep));
        }
        return b;
    }

    private void runPair(JSONObject s) throws Exception {
        JSONObject profile = s.getJSONObject("profile"), op = s.getJSONObject("op");
        JSONObject cluster = profile.getJSONObject("cluster");
        String id = cluster.getString("clusterId");
        PairStep[] steps = PairStep.values();
        for (int i = op.getInt("step"); i < steps.length; i++) {
            listener.step(PAIR, steps[i].name());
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
            }
            op.put("step", i + 1);
            store.write(STATE, s);
        }
        s.remove("op");
        store.write(STATE, s);
    }

    private void runUnpair(JSONObject s) throws Exception {
        JSONObject profile = s.optJSONObject("profile"), baseline = s.optJSONObject("baseline"), op = s.getJSONObject("op");
        String own = profile == null ? null : clusterId(profile);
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
                case SELECT_BASELINE -> {
                    JSONObject map = nativeIO.read(CLUSTER);
                    String target = target(map, baseline);
                    JSONObject entries = map.getJSONObject("clusterMap");
                    if (!entries.has(target)) {
                        entries.put(target, baseline.getJSONObject("entry"));
                        fixSize(map);
                        nativeIO.write(CLUSTER, map);
                    }
                    if (!target.equals(map.optString("curClusterId"))) nativeIO.switchCluster(target);
                }
                case CLUSTER_MAP, CLUSTER_MAP_AGAIN -> removeOwnedEntries(baseline, own);
                case MARKER -> restoreMarker(baseline, own);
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
        store.delete(STATE);
    }

    /** The server to return to: the baseline one, else the current stock one, else "en", else any stock one. */
    static String target(JSONObject map, JSONObject baseline) throws Exception {
        JSONObject entries = map.getJSONObject("clusterMap");
        if (baseline != null && baseline.has("clusterId")) {
            String b = baseline.getString("clusterId");
            if (entries.has(b) || baseline.has("entry")) return b;
        }
        String cur = map.optString("curClusterId", "");
        if (!cur.isEmpty() && !owned(cur) && entries.has(cur)) return cur;
        if (entries.has("en")) return "en";
        List<String> stock = new ArrayList<>();
        for (Iterator<String> k = entries.keys(); k.hasNext(); ) {
            String key = k.next();
            if (!owned(key)) stock.add(key);
        }
        if (stock.isEmpty()) throw new IOException("ksync lists no BOOX server to return to");
        Collections.sort(stock);
        return stock.get(0);
    }

    private void removeOwnedEntries(JSONObject baseline, String own) throws Exception {
        JSONObject map = nativeIO.read(CLUSTER);
        JSONObject entries = map.getJSONObject("clusterMap");
        boolean changed = false;
        for (String id : ownedIds(map, null, own)) {
            if (entries.has(id)) { entries.remove(id); changed = true; }
        }
        if (owned(map.optString("curClusterId", null))) {
            map.put("curClusterId", target(map, baseline));
            changed = true;
        }
        if (changed) {
            fixSize(map);
            nativeIO.write(CLUSTER, map);
        }
    }

    private void restoreMarker(JSONObject baseline, String own) throws Exception {
        byte[] raw = nativeIO.readMarker();
        byte[] before = baseline != null && baseline.has("marker") ? Base64.getDecoder().decode(baseline.getString("marker")) : null;
        if (raw == null) {
            if (before != null) nativeIO.writeMarker(before);
            return;
        }
        JSONArray all = parseMarker(raw), kept = withoutOwned(all, own);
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

    static Set<String> ownedIds(JSONObject map, JSONArray marker, String own) throws Exception {
        Set<String> ids = new LinkedHashSet<>();
        if (own != null) ids.add(own);
        for (Iterator<String> k = map.getJSONObject("clusterMap").keys(); k.hasNext(); ) {
            String id = k.next();
            if (owned(id)) ids.add(id);
        }
        if (marker != null)
            for (int i = 0; i < marker.length(); i++) {
                String id = marker.getJSONObject(i).optString("serverId");
                if (owned(id)) ids.add(id);
            }
        return ids;
    }

    private static JSONArray withoutOwned(JSONArray all, String own) throws Exception {
        JSONArray kept = new JSONArray();
        for (int i = 0; i < all.length(); i++) {
            String id = all.getJSONObject(i).optString("serverId");
            if (!owned(id) && !id.equals(own)) kept.put(all.get(i));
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
