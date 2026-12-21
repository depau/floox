package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Map;
import java.util.Set;

/**
 * A simulated tablet (ksync + device service + marker file) and Floox server,
 * following the native behaviour the spec documents: switching cluster signs the
 * account out and turns sync off, a refresh rebuilds the list from the stock
 * clusters plus the marker file, sign-in needs Floox-issued credentials.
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
    String notesAccount; // whose notebooks are on the tablet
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

    @Override public String notesAccount() { return notesAccount; }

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

        Floox(FakeTablet tablet) { this.tablet = tablet; }

        @Override public JSONObject enroll(String base, JSONObject body) throws Exception {
            lastBody = body;
            if (!codes.contains(body.getString("code"))) throw new HttpStatus(401);
            String nativeUid = body.getString("nativeUid");
            if (uid == null) uid = nativeUid.isEmpty() ? "0123456789abcdef01234567" : nativeUid; // adopt
            else if (!nativeUid.isEmpty() && !nativeUid.equals(uid)) throw new HttpStatus(409); // the code stays unused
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
    }

    static final class MemoryStore implements StateStore {
        final Map<String, String> records = new HashMap<>();

        @Override public JSONObject read(String name) throws Exception { String v = records.get(name); return v == null ? null : new JSONObject(v); }

        @Override public void write(String name, JSONObject value) { records.put(name, value.toString()); }

        @Override public void delete(String name) { records.remove(name); }
    }
}
