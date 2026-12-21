package eu.depau.floox.companion;

import org.json.JSONException;
import org.json.JSONObject;
import org.junit.Test;

import java.io.IOException;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Deque;
import java.util.List;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertThrows;

public class NativeProtocolTest {
    @Test
    public void readReplyDecodesToTheStoredJson() throws Exception {
        byte[] reply = ServiceCallHex.decode(Fixtures.text("service-read-cluster.txt"));
        assertEquals(0, ServiceCallHex.intAt(reply, 0));
        String json = ServiceCallHex.stringAt(reply, 0);
        assertEquals(Fixtures.text("service-read-cluster.json"), json);
        JSONObject cluster = NativeConfig.parse(NativeBridge.CLUSTER, json);
        assertEquals("en", cluster.getString("curClusterId"));
    }

    @Test
    public void singleLineWriteReplyIsTrue() throws Exception {
        byte[] reply = ServiceCallHex.decode(Fixtures.text("service-write-ok.txt"));
        assertEquals(8, reply.length);
        assertEquals(0, ServiceCallHex.intAt(reply, 0));
        assertEquals(1, ServiceCallHex.intAt(reply, 4));
    }

    @Test
    public void truncatedReplyIsRefused() throws Exception {
        String dump = Fixtures.text("service-read-cluster.txt");
        String truncated = dump.substring(0, dump.indexOf("  0x00000020"));
        assertThrows(IOException.class, () -> ServiceCallHex.stringAt(ServiceCallHex.decode(truncated), 0));
    }

    @Test
    public void emptySystemConfigIsAFreshTablet() throws Exception {
        JSONObject c = NativeConfig.parse(NativeBridge.SYSTEM, "");
        assertEquals(0, c.getJSONObject("configMap").length());
        assertEquals("false", NativeConfig.flag(c.getJSONObject("configMap"), "key_enable_sync_note_data"));
        JSONObject withoutMap = NativeConfig.parse(NativeBridge.SYSTEM, "{\"deviceUniqueId\":\"abc\"}");
        assertEquals("abc", withoutMap.getString("deviceUniqueId"));
        assertEquals(0, withoutMap.getJSONObject("configMap").length());
    }

    @Test
    public void malformedSyncFlagIsRejected() {
        assertThrows(JSONException.class, () -> NativeConfig.flag(new JSONObject().put("k", true), "k"));
        assertThrows(JSONException.class, () -> NativeConfig.flag(new JSONObject().put("k", "yes"), "k"));
    }

    @Test
    public void canonicalIgnoresKeyOrderButNotValues() throws Exception {
        JSONObject a = new JSONObject("{\"a\":1,\"b\":{\"x\":[1,2],\"y\":\"s\"}}");
        JSONObject b = new JSONObject("{\"b\":{\"y\":\"s\",\"x\":[1,2]},\"a\":1}");
        assertEquals(NativeConfig.canonical(a), NativeConfig.canonical(b));
        assertNotEquals(NativeConfig.canonical(a), NativeConfig.canonical(new JSONObject("{\"a\":1,\"b\":{\"x\":[2,1],\"y\":\"s\"}}")));
    }

    /** Records parcel writes in the fixture's line format. */
    static final class Recorder implements KsyncParcels.Sink {
        final List<String> lines = new ArrayList<>();
        public void writeInterfaceToken(String d) { lines.add("token " + d); }
        public void writeInt(int v) { lines.add("int " + v); }
        public void writeLong(long v) { lines.add("long " + v); }
        public void writeString(String v) { lines.add("string " + v); }
        public void writeStrongBinder(Object b) { lines.add("binder " + b); }
    }

    private static List<String> fixture(String name) throws IOException {
        return Arrays.asList(Fixtures.text(name).trim().split("\n"));
    }

    @Test
    public void transactionLayoutsMatchFixtures() throws Exception {
        Recorder login = new Recorder();
        KsyncParcels.login(login, "device-0123@floox.invalid", "s3cret-code", "callback");
        assertEquals(fixture("parcel-login.txt"), login.lines);
        Recorder change = new Recorder();
        KsyncParcels.cluster(change, "powersync_0123456789abcdef", "callback");
        assertEquals(fixture("parcel-switch.txt"), change.lines);
        Recorder refresh = new Recorder();
        KsyncParcels.cluster(refresh, null, "callback");
        assertEquals(fixture("parcel-refresh.txt"), refresh.lines);
        Recorder logout = new Recorder();
        KsyncParcels.logout(logout, "callback");
        assertEquals(fixture("parcel-logout.txt"), logout.lines);
    }

    /** Replays the values a Recorder captured, as the callback side would read them. */
    static final class Replay implements KsyncParcels.Source {
        final Deque<String> values = new ArrayDeque<>();
        Replay(List<String> lines) {
            for (String l : lines) if (!l.startsWith("token ") && !l.startsWith("binder ")) values.add(l.substring(l.indexOf(' ') + 1));
        }
        public int readInt() { return Integer.parseInt(values.pop()); }
        public long readLong() { return Long.parseLong(values.pop()); }
        public String readString() { String v = values.pop(); return "null".equals(v) ? null : v; }
    }

    @Test
    public void callbackPayloadsAreReadInLayoutOrder() throws Exception {
        // The callbacks carry the same Args classes: a written layout read back yields its status fields.
        Recorder account = new Recorder();
        KsyncParcels.login(account, "a", "b", "cb");
        List<String> lines = new ArrayList<>(account.lines);
        lines.set(lines.indexOf("int 0"), "int -1"); // resultCode, the first "int 0"
        assertEquals(-1, KsyncParcels.accountResult(new Replay(lines)));

        Recorder cluster = new Recorder();
        KsyncParcels.cluster(cluster, "en", "cb");
        assertEquals(KsyncParcels.CLUSTER_STATUS_OK, KsyncParcels.clusterResult(new Replay(cluster.lines)));

        assertThrows(IOException.class, () -> KsyncParcels.clusterResult(new Replay(List.of("int 0"))));
    }
}
