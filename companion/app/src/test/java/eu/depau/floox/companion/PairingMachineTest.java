package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.Test;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertThrows;
import static org.junit.Assert.assertTrue;

public class PairingMachineTest {
    static final String SERVER = "http://floox.test:18080";
    static final String ONYX_UID = "aaaaaaaaaaaaaaaaaaaaaaaa";
    static final String FLOOX_CLUSTER = "powersync_aaaaaaaaaaaaaaaa";
    /** An unrelated marker entry with odd formatting: unpairing must restore these exact bytes. */
    static final byte[] LAB_MARKER = ("[ {\"serverId\":\"lab\",\"lang\":\"lab\",\"name\":\"Lab\",\"region\":\"x\",\n"
            + "   \"host\":{\"onyxHostBaseUrl\":\"https://lab.example\"},\"ossConfig\":{}} ]\n").getBytes(StandardCharsets.UTF_8);

    /** A tablet on the stock "en" cluster, signed in to BOOX, sync on, with an unrelated marker entry. */
    static final class World {
        final FakeTablet tablet;
        final FakeTablet.Floox floox;
        final FakeTablet.MemoryStore store = new FakeTablet.MemoryStore();
        final String clusterBefore;

        World() throws Exception { this(true); }

        World(boolean signedIn) throws Exception {
            JSONObject stock = new JSONObject()
                    .put("en", new JSONObject().put("clusterId", "en").put("lang", "en").put("name", "International").put("region", "us")
                            .put("clusterHost", new JSONObject().put("onyxHostBaseUrl", "https://cloud.example")))
                    .put("cn", new JSONObject().put("clusterId", "cn").put("lang", "zh").put("name", "China").put("region", "cn")
                            .put("clusterHost", new JSONObject().put("onyxHostBaseUrl", "https://cloud.example.cn")));
            tablet = new FakeTablet(stock, "en");
            tablet.marker = LAB_MARKER.clone();
            tablet.refreshClusters(); // ksync has merged the marker before
            if (signedIn) tablet.account = new NativeBridge.Account(true, ONYX_UID, "en");
            tablet.mutations = 0;
            floox = new FakeTablet.Floox(tablet);
            floox.codes.addAll(Arrays.asList("ABCD2345", "WXYZ7892", "HJKM3456"));
            clusterBefore = NativeConfig.canonical(tablet.cluster);
        }

        PairingMachine machine() { return new PairingMachine(tablet, store, floox); }
    }

    static void assertPaired(World w) throws Exception {
        PairingMachine.Status st = w.machine().status();
        assertTrue(st.paired);
        assertNull(st.operation);
        assertEquals(SERVER, st.server);
        assertTrue(st.insecure);
        assertEquals(FLOOX_CLUSTER, w.tablet.cluster.getString("curClusterId"));
        assertEquals(ONYX_UID, w.tablet.account.uid);
        JSONObject flags = w.tablet.system.getJSONObject("configMap");
        assertEquals("true", flags.getString(PairingMachine.NOTES));
        assertEquals("true", flags.getString(PairingMachine.READER));
        JSONArray marker = PairingMachine.parseMarker(w.tablet.marker);
        int ours = 0;
        for (int i = 0; i < marker.length(); i++) if (FLOOX_CLUSTER.equals(marker.getJSONObject(i).getString("serverId"))) ours++;
        assertEquals(1, ours);
    }

    /** Back on the pre-pairing server list and marker bytes, with no Floox trace and no stored operation. */
    static void assertBaseline(World w) throws Exception {
        assertEquals(w.clusterBefore, NativeConfig.canonical(w.tablet.cluster));
        assertArrayEquals(LAB_MARKER, w.tablet.marker);
        assertTrue(w.tablet.ownedEverywhere().isEmpty());
        assertNull(w.store.read(PairingMachine.STATE));
        PairingMachine.Status st = w.machine().status();
        assertFalse(st.paired);
        assertNull(st.operation);
        assertFalse(st.canUnpair);
        assertFalse(EnrollmentProfile.owned(w.tablet.account.clusterId));
    }

    @Test
    public void pairThenUnpairReturnsToBaseline() throws Exception {
        World w = new World();
        PairingMachine m = w.machine();
        assertFalse(m.status().paired);
        m.pair(SERVER, "abcd2345", false);
        assertEquals(ONYX_UID, w.floox.lastBody.getString("nativeUid"));
        assertTrue(w.floox.lastBody.getBoolean("preserveNativeIdentity"));
        assertEquals("fake-device-1", w.floox.lastBody.getString("nativeDeviceId"));
        assertPaired(w);
        m.unpair();
        assertBaseline(w);
        // The Onyx account was signed out by the switch: only a hint, never a blocking state.
        PairingMachine.Status st = m.status();
        assertFalse(st.onyxSignedIn);
        assertEquals("false", w.tablet.system.getJSONObject("configMap").getString(PairingMachine.NOTES));
    }

    @Test
    public void crashAfterEveryPairStepThenResume() throws Exception {
        int points = 0;
        for (int n = 1; ; n++) {
            World w = new World();
            w.tablet.crashAt = n;
            try {
                w.machine().pair(SERVER, "ABCD2345", false);
                break; // ran past the last native change without crashing
            } catch (FakeTablet.Crash expected) {
                points++;
            }
            w.tablet.crashAt = 0;
            PairingMachine restarted = w.machine();
            PairingMachine.Status st = restarted.status();
            assertEquals("pair", st.operation);
            assertFalse(st.paired);
            assertTrue(st.canUnpair);
            restarted.resume();
            assertPaired(w);
            restarted.unpair();
            assertBaseline(w);
        }
        assertEquals(PairingMachine.PairStep.values().length, points);
    }

    @Test
    public void crashAfterEveryPairStepThenUnpairReturnsToBaseline() throws Exception {
        for (int n = 1; n <= PairingMachine.PairStep.values().length; n++) {
            World w = new World();
            w.tablet.crashAt = n;
            assertThrows(FakeTablet.Crash.class, () -> w.machine().pair(SERVER, "ABCD2345", false));
            w.tablet.crashAt = 0;
            w.machine().unpair();
            assertBaseline(w);
            if (w.tablet.account.loggedIn) {
                // Interrupted before the switch: the BOOX account kept its sync settings.
                assertEquals("true", w.tablet.system.getJSONObject("configMap").getString(PairingMachine.NOTES));
            }
        }
    }

    @Test
    public void crashAfterEveryUnpairStepThenResume() throws Exception {
        int points = 0;
        for (int n = 1; ; n++) {
            World w = new World();
            w.machine().pair(SERVER, "ABCD2345", false);
            w.tablet.crashAt = w.tablet.mutations + n;
            try {
                w.machine().unpair();
                break;
            } catch (FakeTablet.Crash expected) {
                points++;
            }
            w.tablet.crashAt = 0;
            PairingMachine restarted = w.machine();
            assertEquals("unpair", restarted.status().operation);
            if (n % 2 == 0) restarted.resume(); else restarted.unpair();
            assertBaseline(w);
        }
        assertTrue("unpair crash points: " + points, points >= 5);
    }

    @Test
    public void rePairOverLeftoverEntry() throws Exception {
        World w = new World();
        // A Floox entry left behind by an earlier install (data cleared): selected and signed in.
        JSONObject stale = new JSONObject().put("serverId", FLOOX_CLUSTER).put("lang", FLOOX_CLUSTER).put("name", "Floox")
                .put("region", "self-hosted").put("host", new JSONObject().put("onyxHostBaseUrl", "http://old.test")).put("ossConfig", new JSONObject());
        JSONArray marker = new JSONArray(new String(LAB_MARKER, StandardCharsets.UTF_8)).put(stale);
        w.tablet.marker = marker.toString().getBytes(StandardCharsets.UTF_8);
        w.tablet.refreshClusters();
        w.tablet.switchCluster(FLOOX_CLUSTER);
        w.tablet.account = new NativeBridge.Account(true, ONYX_UID, FLOOX_CLUSTER);
        w.tablet.mutations = 0;

        PairingMachine m = w.machine();
        PairingMachine.Status before = m.status();
        assertFalse(before.paired);
        assertTrue(before.flooxEntries);
        assertTrue(before.canUnpair);

        m.pair(SERVER, "ABCD2345", false);
        assertPaired(w);
        assertEquals(SERVER, w.tablet.cluster.getJSONObject("clusterMap").getJSONObject(FLOOX_CLUSTER)
                .getJSONObject("clusterHost").getString("onyxHostBaseUrl"));

        m.unpair();
        assertTrue(w.tablet.ownedEverywhere().isEmpty());
        assertEquals("en", w.tablet.cluster.getString("curClusterId"));
        assertEquals(NativeConfig.canonical(new JSONArray(new String(LAB_MARKER, StandardCharsets.UTF_8))),
                NativeConfig.canonical(PairingMachine.parseMarker(w.tablet.marker)));
        assertNull(w.store.read(PairingMachine.STATE));
    }

    @Test
    public void leftoverWithoutAnyStateCanBeUnpaired() throws Exception {
        World w = new World();
        new PairingMachine(w.tablet, w.store, w.floox).pair(SERVER, "ABCD2345", false);
        w.store.records.clear(); // app data cleared while paired
        PairingMachine m = w.machine();
        PairingMachine.Status st = m.status();
        assertFalse(st.paired);
        assertTrue(st.canUnpair);
        m.unpair();
        // Without the saved baseline the marker is rewritten without Floox entries, not byte-restored.
        assertEquals(w.clusterBefore, NativeConfig.canonical(w.tablet.cluster));
        assertEquals(NativeConfig.canonical(new JSONArray(new String(LAB_MARKER, StandardCharsets.UTF_8))),
                NativeConfig.canonical(PairingMachine.parseMarker(w.tablet.marker)));
        assertTrue(w.tablet.ownedEverywhere().isEmpty());
        assertFalse(m.status().canUnpair);
    }

    @Test
    public void pairingAgainWhilePairedKeepsTheOriginalBaseline() throws Exception {
        World w = new World();
        PairingMachine m = w.machine();
        m.pair(SERVER, "ABCD2345", false);
        m.pair(SERVER, "WXYZ7892", false);
        assertPaired(w);
        assertEquals(2, w.floox.issued);
        m.unpair();
        assertBaseline(w);
    }

    @Test
    public void ambiguousEnrollmentNeedsAFreshCode() throws Exception {
        World w = new World();
        w.floox.dropReplyOnce = true;
        PairingMachine m = w.machine();
        IOException e = assertThrows(IOException.class, () -> m.pair(SERVER, "ABCD2345", false));
        assertFalse(e instanceof FlooxApi.HttpStatus);
        assertEquals(0, w.tablet.mutations);
        assertThrows(PairingMachine.FreshCodeRequired.class, () -> m.pair(SERVER, "abcd2345", false));
        m.pair(SERVER, "WXYZ7892", false);
        assertPaired(w);
    }

    @Test
    public void wrongCodeLeavesTheTabletAlone() throws Exception {
        World w = new World();
        FlooxApi.HttpStatus bad = assertThrows(FlooxApi.HttpStatus.class, () -> w.machine().pair(SERVER, "QQQQQQQQ", false));
        assertEquals(401, bad.status);
        assertEquals(0, w.tablet.mutations);
        assertEquals(w.clusterBefore, NativeConfig.canonical(w.tablet.cluster));
    }

    /** Both a signed-in account and one that only left its notes behind. */
    @Test
    public void notesOfAnotherAccountAreNotHiddenWithoutAsking() throws Exception {
        for (boolean signedIn : new boolean[]{true, false}) {
            World w = new World(signedIn);
            w.tablet.notesAccount = ONYX_UID;
            w.floox.uid = "bbbbbbbbbbbbbbbbbbbbbbbb"; // the Floox user already has another library identity
            assertThrows(PairingMachine.NotesWouldHide.class, () -> w.machine().pair(SERVER, "ABCD2345", false));
            assertEquals(0, w.tablet.mutations);
            assertEquals(w.clusterBefore, NativeConfig.canonical(w.tablet.cluster));
            w.machine().pair(SERVER, "ABCD2345", true); // confirmed: the same code still works
            assertTrue(w.machine().status().paired);
            assertEquals("bbbbbbbbbbbbbbbbbbbbbbbb", w.tablet.account.uid);
        }
    }

    @Test
    public void signedOutTabletKeepsTheAccountItsNotesBelongTo() throws Exception {
        World w = new World(false);
        w.tablet.notesAccount = ONYX_UID;
        w.machine().pair(SERVER, "ABCD2345", false);
        assertTrue(w.machine().status().paired);
        assertEquals(ONYX_UID, w.tablet.account.uid);
    }

    @Test
    public void notesAccountIsTheOneWithTheMostNotebooks() {
        String a = "aaaaaaaaaaaaaaaaaaaaaaaa", b = "bbbbbbbbbbbbbbbbbbbbbbbb", note = "0123456789abcdef0123456789abcde";
        assertEquals(b, PairingMachine.notesAccount(new String[]{a + "-" + note + "1.cblite2", b + "-" + note + "2.cblite2",
                b + "-" + note + "3.cblite2", a + "-NOTE_TREE.cblite2", a + "-MESSAGE.cblite2", "share_user-" + note + "4.cblite2"}));
        assertNull(PairingMachine.notesAccount(new String[]{a + "-NOTE_TREE.cblite2", "share_user-" + note + "1.cblite2"}));
        assertNull(PairingMachine.notesAccount(null));
    }

    @Test
    public void signedOutTabletGetsAGeneratedIdentity() throws Exception {
        World w = new World(false);
        w.machine().pair(SERVER, "ABCD2345", false);
        assertEquals("", w.floox.lastBody.getString("nativeUid"));
        assertFalse(w.floox.lastBody.getBoolean("preserveNativeIdentity"));
        assertTrue(w.machine().status().paired);
        assertEquals("0123456789abcdef01234567", w.tablet.account.uid);
    }

    @Test
    public void removedInFlooxShowsRemovedAndUnpairs() throws Exception {
        World w = new World();
        PairingMachine m = w.machine();
        m.pair(SERVER, "ABCD2345", false);
        w.floox.status = 401;
        PairingMachine.Status st = m.status();
        assertTrue(st.removed);
        assertTrue(st.canUnpair);
        m.unpair();
        assertBaseline(w);
    }

    @Test
    public void statusShowsAccountAndTabletFromTheEnrollment() throws Exception {
        World w = new World();
        PairingMachine m = w.machine();
        m.pair(SERVER, "ABCD2345", false);
        PairingMachine.Status st = m.status();
        assertNull(st.accountName); // the fixture reply carries none
        assertNull(st.tabletName);
        assertEquals("NoteAir2P", st.model);
        JSONObject s = w.store.read(PairingMachine.STATE);
        s.getJSONObject("profile").put("deviceName", "Note Air 2 Plus")
                .put("user", new JSONObject().put("name", "Alice").put("email", "alice@floox.test"));
        w.store.write(PairingMachine.STATE, s);
        st = m.status();
        assertEquals("Alice", st.accountName);
        assertEquals("alice@floox.test", st.accountEmail);
        assertEquals("Note Air 2 Plus", st.tabletName);
    }

    @Test
    public void unpairWithNothingToUndoChangesNothing() throws Exception {
        World w = new World();
        w.machine().unpair();
        assertEquals(0, w.tablet.mutations);
        assertTrue(w.tablet.account.loggedIn);
    }

    @Test
    public void unpairingFromEveryStockSelectionFallsBackSensibly() throws Exception {
        JSONObject map = new JSONObject().put("curClusterId", FLOOX_CLUSTER).put("clusterMap", new JSONObject()
                .put("cn", new JSONObject()).put("jp", new JSONObject()).put(FLOOX_CLUSTER, new JSONObject()));
        JSONObject none = new JSONObject().put("ids", new JSONArray());
        assertEquals("cn", PairingMachine.target(map, null, none));
        map.getJSONObject("clusterMap").put("en", new JSONObject());
        assertEquals("en", PairingMachine.target(map, null, none));
        assertEquals("jp", PairingMachine.target(map, new JSONObject().put("clusterId", "jp"), none));
        // An entry on the Floox server is never returned to, whatever its id.
        map.getJSONObject("clusterMap").put("aa", host(SERVER + "/"));
        map.put("curClusterId", "aa");
        assertEquals("en", PairingMachine.target(map, new JSONObject().put("clusterId", "aa"),
                new JSONObject().put("ids", new JSONArray()).put("origin", PairingMachine.origin(SERVER))));
        map.put("clusterMap", new JSONObject().put(FLOOX_CLUSTER, new JSONObject()));
        assertThrows(IOException.class, () -> PairingMachine.target(map, null, none));
    }

    static JSONObject host(String url) throws Exception {
        return new JSONObject().put("clusterHost", new JSONObject().put("onyxHostBaseUrl", url));
    }

    static JSONObject markerEntry(String id, String url) throws Exception {
        return new JSONObject().put("serverId", id).put("lang", id).put("name", id).put("region", "self-hosted")
                .put("host", new JSONObject().put("onyxHostBaseUrl", url)).put("ossConfig", new JSONObject());
    }

    static final String OTHER_POWERSYNC = "powersync_otherserver01";

    /**
     * The tablet also lists another PowerSync server (elsewhere), an earlier PowerSync pairing with
     * this same Floox server under another id, and a hand-made Alexandria entry for it.
     */
    static World crowded() throws Exception {
        World w = new World();
        JSONArray marker = new JSONArray(new String(LAB_MARKER, StandardCharsets.UTF_8))
                .put(markerEntry(OTHER_POWERSYNC, "https://other.example"))
                .put(markerEntry("powersync_samehost0001", SERVER + "/"))
                .put(markerEntry("alexandria", "HTTP://FLOOX.TEST:18080/api"));
        w.tablet.marker = marker.toString().getBytes(StandardCharsets.UTF_8);
        w.tablet.refreshClusters();
        w.tablet.mutations = 0;
        return w;
    }

    static void assertOnlyUnrelatedLeft(World w) throws Exception {
        JSONObject entries = w.tablet.cluster.getJSONObject("clusterMap");
        assertEquals("en", w.tablet.cluster.getString("curClusterId"));
        assertEquals(java.util.Set.of("en", "cn", "lab", OTHER_POWERSYNC), FakeTablet.keys(entries));
        JSONArray marker = PairingMachine.parseMarker(w.tablet.marker);
        java.util.Set<String> ids = new java.util.HashSet<>();
        for (int i = 0; i < marker.length(); i++) ids.add(marker.getJSONObject(i).getString("serverId"));
        assertEquals(java.util.Set.of("lab", OTHER_POWERSYNC), ids);
        assertNull(w.store.read(PairingMachine.STATE));
        assertFalse(w.machine().status().canUnpair);
    }

    @Test
    public void unpairKeepsOtherServersAndRemovesSameServerLeftovers() throws Exception {
        World w = crowded();
        PairingMachine m = w.machine();
        m.pair(SERVER, "ABCD2345", false);
        assertTrue(m.status().paired);
        m.unpair();
        assertOnlyUnrelatedLeft(w);
    }

    @Test
    public void unpairWithoutStateTakesTheSelectedServerAsFloox() throws Exception {
        World w = crowded();
        w.machine().pair(SERVER, "ABCD2345", false);
        w.store.records.clear(); // app data cleared, or the state key lost
        PairingMachine m = w.machine();
        PairingMachine.Status st = m.status();
        assertFalse(st.paired);
        assertTrue(st.flooxEntries);
        m.unpair();
        assertOnlyUnrelatedLeft(w);
    }

    @Test
    public void otherPowerSyncServerAloneIsNotFloox() throws Exception {
        World w = crowded();
        w.tablet.marker = new JSONArray(new String(LAB_MARKER, StandardCharsets.UTF_8))
                .put(markerEntry(OTHER_POWERSYNC, "https://other.example")).toString().getBytes(StandardCharsets.UTF_8);
        w.tablet.refreshClusters();
        w.tablet.mutations = 0;
        PairingMachine.Status st = w.machine().status();
        assertFalse(st.flooxEntries);
        assertFalse(st.canUnpair);
        w.machine().unpair();
        assertEquals(0, w.tablet.mutations);
    }

    @Test
    public void stalePointerToAMissingEntryIsUndone() throws Exception {
        World w = crowded();
        w.tablet.cluster.put("curClusterId", "powersync_gone000001"); // its entry was removed by hand
        w.tablet.account = NativeBridge.Account.SIGNED_OUT;
        PairingMachine m = w.machine();
        assertTrue(m.status().canUnpair);
        m.unpair();
        assertEquals("en", w.tablet.cluster.getString("curClusterId"));
        // Nothing identifies the Floox server, so every listed entry stays.
        assertTrue(w.tablet.cluster.getJSONObject("clusterMap").has("powersync_samehost0001"));
        assertTrue(w.tablet.cluster.getJSONObject("clusterMap").has(OTHER_POWERSYNC));
        assertFalse(m.status().canUnpair);
    }
}
