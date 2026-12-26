package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.Test;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;

import eu.depau.floox.companion.PairingMachine.Answer;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertThrows;
import static org.junit.Assert.assertTrue;

public class PairingMachineTest {
    static final String SERVER = "http://floox.test:18080";
    static final String ONYX_UID = "aaaaaaaaaaaaaaaaaaaaaaaa";
    /** Native changes of a pairing that moves no notes. */
    static final int PAIR_CHANGES = 9;
    static final String FLOOX_UID = "bbbbbbbbbbbbbbbbbbbbbbbb", OTHER_UID = "cccccccccccccccccccccccc";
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
        m.pair(SERVER, "abcd2345", Answer.ASK);
        assertEquals(ONYX_UID, w.floox.lastBody.getString("nativeUid"));
        assertTrue(w.floox.lastBody.getBoolean("preserveNativeIdentity"));
        assertEquals("fake-device-1", w.floox.lastBody.getString("nativeDeviceId"));
        assertPaired(w);
        assertEquals(1, w.tablet.noteSyncs);
        assertEquals("true", w.tablet.flagAtNoteSync);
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
                w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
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
        assertEquals(PAIR_CHANGES, points);
    }

    @Test
    public void crashAfterEveryPairStepThenUnpairReturnsToBaseline() throws Exception {
        for (int n = 1; n <= PAIR_CHANGES; n++) {
            World w = new World();
            w.tablet.crashAt = n;
            assertThrows(FakeTablet.Crash.class, () -> w.machine().pair(SERVER, "ABCD2345", Answer.ASK));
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
            w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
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

        // Forgotten by the app, but the tablet syncs with it.
        assertEquals("http://old.test", assertThrows(PairingMachine.ReplacesPairing.class, () -> m.pair(SERVER, "ABCD2345", Answer.ASK)).current);
        m.pair(SERVER, "ABCD2345", Answer.REPLACE);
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
        new PairingMachine(w.tablet, w.store, w.floox).pair(SERVER, "ABCD2345", Answer.ASK);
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
        m.pair(SERVER, "ABCD2345", Answer.ASK);
        m.pair(SERVER, "WXYZ7892", Answer.ASK);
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
        IOException e = assertThrows(IOException.class, () -> m.pair(SERVER, "ABCD2345", Answer.ASK));
        assertFalse(e instanceof FlooxApi.HttpStatus);
        assertEquals(0, w.tablet.mutations);
        assertThrows(PairingMachine.FreshCodeRequired.class, () -> m.pair(SERVER, "abcd2345", Answer.ASK));
        m.pair(SERVER, "WXYZ7892", Answer.ASK);
        assertPaired(w);
    }

    @Test
    public void wrongCodeLeavesTheTabletAlone() throws Exception {
        World w = new World();
        FlooxApi.HttpStatus bad = assertThrows(FlooxApi.HttpStatus.class, () -> w.machine().pair(SERVER, "QQQQQQQQ", Answer.ASK));
        assertEquals(401, bad.status);
        assertEquals(0, w.tablet.mutations);
        assertEquals(w.clusterBefore, NativeConfig.canonical(w.tablet.cluster));
    }

    /** Both a signed-in account and one that only left its notes behind, on firmware that doesn't share the note list. */
    @Test
    public void notesOfAnotherAccountAreNotHiddenWithoutAsking() throws Exception {
        for (boolean signedIn : new boolean[]{true, false}) {
            World w = new World(signedIn);
            w.tablet.notesClosed = true;
            w.tablet.filesAccount = ONYX_UID;
            w.floox.uid = "bbbbbbbbbbbbbbbbbbbbbbbb"; // the Floox user already has another library identity
            assertFalse(assertThrows(PairingMachine.NotesWouldHide.class, () -> w.machine().pair(SERVER, "ABCD2345", Answer.ASK)).canMove);
            assertEquals(0, w.tablet.mutations);
            assertEquals(w.clusterBefore, NativeConfig.canonical(w.tablet.cluster));
            w.machine().pair(SERVER, "ABCD2345", Answer.HIDE); // confirmed: the same code still works
            assertTrue(w.machine().status().paired);
            assertEquals("bbbbbbbbbbbbbbbbbbbbbbbb", w.tablet.account.uid);
        }
    }

    @Test
    public void signedOutTabletKeepsTheAccountItsNotesBelongTo() throws Exception {
        World w = new World(false);
        w.tablet.addNote("note1", ONYX_UID, 1, 1);
        w.tablet.filesAccount = OTHER_UID; // files stay behind when notes change owner
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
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
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        assertEquals("", w.floox.lastBody.getString("nativeUid"));
        assertFalse(w.floox.lastBody.getBoolean("preserveNativeIdentity"));
        assertTrue(w.machine().status().paired);
        assertEquals("0123456789abcdef01234567", w.tablet.account.uid);
    }

    @Test
    public void removedInFlooxShowsRemovedAndUnpairs() throws Exception {
        World w = new World();
        PairingMachine m = w.machine();
        m.pair(SERVER, "ABCD2345", Answer.ASK);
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
        m.pair(SERVER, "ABCD2345", Answer.ASK);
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
        m.pair(SERVER, "ABCD2345", Answer.ASK);
        assertTrue(m.status().paired);
        m.unpair();
        assertOnlyUnrelatedLeft(w);
    }

    @Test
    public void unpairWithoutStateTakesTheSelectedServerAsFloox() throws Exception {
        World w = crowded();
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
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

    /** A tablet with notes of two accounts, pairing with a Floox user that already has another ID. */
    static World withNotes(boolean signedIn) throws Exception {
        World w = new World(signedIn);
        w.floox.uid = FLOOX_UID;
        FakeTablet t = w.tablet;
        t.addNote("folder", ONYX_UID, 0, 1);
        t.addNote("note1", ONYX_UID, 1, 1);
        t.addNote("note2", ONYX_UID, 1, 1);
        t.addNote("bin", ONYX_UID, 1, 0);
        t.addNote("purged", ONYX_UID, 1, 2);
        t.addNote("other", OTHER_UID, 1, 1);
        t.tags.put("tag1", new String[]{"note1", ONYX_UID});
        t.tags.put("tag2", new String[]{"other", OTHER_UID});
        t.files.put("note1", java.util.List.of("note1/shape/a.zip", "note1/point/b"));
        t.files.put("note2", java.util.List.of("note2/shape/c.zip"));
        t.filesAccount = ONYX_UID;
        return w;
    }

    static Map<String, String> owners(World w) {
        Map<String, String> out = new TreeMap<>();
        w.tablet.notes.forEach((id, n) -> out.put(id, n.owner));
        w.tablet.tags.forEach((id, t) -> out.put(id, t[1]));
        return out;
    }

    static final Map<String, String> ORIGINAL = Map.of("folder", ONYX_UID, "note1", ONYX_UID, "note2", ONYX_UID,
            "bin", ONYX_UID, "purged", ONYX_UID, "other", OTHER_UID, "tag1", ONYX_UID, "tag2", OTHER_UID);
    static final Map<String, String> MOVED = Map.of("folder", FLOOX_UID, "note1", FLOOX_UID, "note2", FLOOX_UID,
            "bin", FLOOX_UID, "purged", ONYX_UID, "other", OTHER_UID, "tag1", FLOOX_UID, "tag2", OTHER_UID);

    static PairingMachine.NotesWouldHide refused(World w, Answer answer) {
        return refused(w.machine(), answer);
    }

    static PairingMachine.NotesWouldHide refused(PairingMachine m, Answer answer) {
        return assertThrows(PairingMachine.NotesWouldHide.class, () -> m.pair(SERVER, "ABCD2345", answer));
    }

    static void assertMoved(World w) throws Exception {
        assertEquals(MOVED, owners(w));
        PairingMachine.Status st = w.machine().status();
        assertTrue(st.paired);
        assertEquals(FLOOX_UID, w.tablet.account.uid);
        assertEquals(0, st.hiddenNotebooks);
        assertEquals("true", w.tablet.flagAtNoteSync);
    }

    @Test
    public void movesNotesToTheFlooxAccountAndBack() throws Exception {
        for (boolean signedIn : new boolean[]{true, false}) {
            World w = withNotes(signedIn);
            PairingMachine.NotesWouldHide ask = refused(w, Answer.ASK);
            assertTrue(ask.canMove);
            assertEquals(2, ask.notebooks);
            assertEquals(0, w.tablet.mutations);
            w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
            assertMoved(w);
            w.tablet.addNote("new", FLOOX_UID, 1, 1); // written, or synced, after pairing
            w.machine().unpair();
            assertBaseline(w);
            assertEquals(FLOOX_UID, w.tablet.notes.remove("new").owner);
            assertEquals(ORIGINAL, owners(w));
        }
    }

    @Test
    public void crashAfterEveryChangeOfAMoveThenResumeOrUnpair() throws Exception {
        for (boolean undo : new boolean[]{false, true}) {
            int points = 0;
            for (int n = 1; ; n++) {
                World w = withNotes(true);
                w.tablet.crashAt = n;
                try {
                    w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
                    break;
                } catch (FakeTablet.Crash expected) {
                    points++;
                }
                w.tablet.crashAt = 0;
                assertEquals("pair", w.machine().status().operation);
                if (!undo) {
                    w.machine().resume();
                    assertMoved(w);
                }
                w.machine().unpair();
                assertBaseline(w);
                assertEquals(ORIGINAL, owners(w));
            }
            assertTrue("crash points: " + points, points >= PAIR_CHANGES + 5);
        }
    }

    @Test
    public void crashAfterEveryChangeOfUnpairingAMoveThenResume() throws Exception {
        int points = 0;
        for (int n = 1; ; n++) {
            World w = withNotes(true);
            w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
            w.tablet.crashAt = w.tablet.mutations + n;
            try {
                w.machine().unpair();
                break;
            } catch (FakeTablet.Crash expected) {
                points++;
            }
            w.tablet.crashAt = 0;
            w.machine().resume();
            assertBaseline(w);
            assertEquals(ORIGINAL, owners(w));
        }
        assertTrue("crash points: " + points, points >= 10);
    }

    @Test
    public void failedSignInLeavesSignedOutNotesThatUnpairingReturns() throws Exception {
        World w = withNotes(true);
        w.tablet.crashAt = 10; // everything before the sign-in: 5 steps, 4 notes and a tag
        assertThrows(FakeTablet.Crash.class, () -> w.machine().pair(SERVER, "ABCD2345", Answer.MOVE));
        w.tablet.crashAt = 0;
        w.tablet.credentials.clear();
        assertThrows(IOException.class, () -> w.machine().resume());
        assertEquals("share_user", w.tablet.ownerOf("note1"));
        assertEquals("share_user", w.tablet.ownerOf("bin"));
        assertEquals(ONYX_UID, w.tablet.ownerOf("purged"));
        w.machine().unpair();
        assertBaseline(w);
        assertEquals(ORIGINAL, owners(w));
    }

    @Test
    public void notesDeletedInFlooxNeverMove() throws Exception {
        World w = withNotes(true);
        w.floox.deleted.add("folder");
        PairingMachine m = w.machine();
        refused(m, Answer.ASK);
        PairingMachine.NotesWouldHide e = refused(m, Answer.MOVE);
        assertFalse(e.canMove);
        assertTrue(e.problem.contains("deleted"));
        assertEquals(0, w.tablet.mutations);
        assertEquals(ORIGINAL, owners(w));
        assertNull(w.store.read(PairingMachine.STATE));
        // The redeemed code still pairs with the notes hidden, but never without asking.
        refused(m, Answer.ASK);
        m.pair(SERVER, "ABCD2345", Answer.HIDE);
        assertTrue(m.status().paired);
        assertEquals(1, w.floox.issued);
        assertEquals(ORIGINAL, owners(w));
    }

    /** Moving it would put Floox's live copy in the bin too. */
    @Test
    public void binnedNoteThatIsLiveInFlooxStaysBehind() throws Exception {
        World w = withNotes(true);
        w.floox.live.add("bin");
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        Map<String, String> expected = new TreeMap<>(MOVED);
        expected.put("bin", ONYX_UID);
        assertEquals(expected, owners(w));
        assertFalse(NotesMove.ids(w.store.read(PairingMachine.STATE).getJSONObject("move")).contains("bin"));
        assertEquals(0, w.machine().status().hiddenNotebooks);
        w.machine().unpair();
        assertBaseline(w);
        assertEquals(ORIGINAL, owners(w));

        w = withNotes(true);
        w.floox.deleted.add("bin"); // in both bins: moves, and blocks nothing
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        assertMoved(w);

        // Live on a second server: stays with the first one's account, and still goes back when unpairing.
        w.floox.uid = "dddddddddddddddddddddddd";
        w.floox.deleted.clear();
        w.floox.live.add("bin");
        w.machine().pair("http://second.test", "WXYZ7892", Answer.MOVE);
        assertEquals(FLOOX_UID, w.tablet.ownerOf("bin"));
        assertEquals("dddddddddddddddddddddddd", w.tablet.ownerOf("note1"));
        w.machine().unpair();
        assertEquals(ORIGINAL, owners(w));
    }

    @Test
    public void anythingWrongBeforeTheFirstChangeMovesNothing() throws Exception {
        for (int status : new int[]{404, 501}) {
            World w = withNotes(true);
            w.floox.notesStatus = status;
            assertFalse(refused(w, Answer.MOVE).canMove);
            assertEquals(0, w.tablet.mutations);
        }
        World w = withNotes(true);
        w.tablet.notesReadOnly = true;
        assertFalse(refused(w, Answer.MOVE).canMove);
        assertEquals(0, w.floox.issued); // the code is still good
        assertEquals(0, w.tablet.mutations);

        w = withNotes(true);
        w.floox.canMoveNotes = false; // an older server, or notes of another user of this one
        assertFalse(refused(w, Answer.ASK).canMove);

        w = withNotes(true);
        w.floox.notesFailure = new java.net.SocketTimeoutException();
        PairingMachine m = w.machine();
        assertTrue(refused(m, Answer.MOVE).canMove);
        assertEquals(0, w.tablet.mutations);
        w.floox.notesFailure = null;
        m.pair(SERVER, "ABCD2345", Answer.MOVE); // the same code, once the server answers
        assertMoved(w);
    }

    @Test
    public void aNoteSavedUnderTheOldAccountMovesOnTheSecondTry() throws Exception {
        World w = withNotes(true);
        w.tablet.revert.put("note1", ONYX_UID);
        w.tablet.reverts = 1;
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        assertMoved(w);
    }

    @Test
    public void notesLeftAfterTwoTriesAreReportedAndCanMoveLater() throws Exception {
        for (String owner : new String[]{ONYX_UID, "share_user"}) {
            World w = withNotes(true);
            w.tablet.revert.put("note1", owner);
            w.tablet.reverts = 2;
            w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
            PairingMachine.Status st = w.machine().status();
            assertTrue(st.paired);
            assertEquals(1, st.hiddenNotebooks);
            assertFalse(st.notesUploaded);
            w.machine().moveNotes();
            w.tablet.tags.get("tag1")[1] = FLOOX_UID;
            assertMoved(w);
            w.machine().unpair();
            assertEquals(ORIGINAL, owners(w));
        }
    }

    @Test
    public void hiddenNotesOfAPairedTabletMoveLater() throws Exception {
        World w = withNotes(true);
        w.machine().pair(SERVER, "ABCD2345", Answer.HIDE);
        assertEquals(ORIGINAL, owners(w));
        assertEquals(2, w.machine().status().hiddenNotebooks);
        w.floox.notesStatus = 501;
        assertEquals(0, w.machine().status().hiddenNotebooks); // no button for a server that can't
        w.floox.notesStatus = 200;
        int before = w.tablet.mutations;
        w.floox.deleted.add("note2");
        assertThrows(PairingMachine.NotesWouldHide.class, () -> w.machine().moveNotes());
        assertEquals(before, w.tablet.mutations);
        w.floox.deleted.clear();
        w.machine().moveNotes();
        assertMoved(w); // the third account's notes are not offered
        w.machine().unpair();
        assertBaseline(w);
        assertEquals(ORIGINAL, owners(w));
    }

    @Test
    public void pairingAgainAfterAMoveDoesNotAsk() throws Exception {
        for (boolean signedOut : new boolean[]{false, true}) {
            World w = withNotes(true);
            w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
            if (signedOut) w.tablet.logout(); // ksync's files still name the old account
            w.machine().pair(SERVER, "WXYZ7892", Answer.ASK);
            assertMoved(w);
            w.machine().unpair();
            assertBaseline(w);
            assertEquals(ORIGINAL, owners(w));
        }
    }

    @Test
    public void newCodeAfterAnInterruptedMoveFinishesIt() throws Exception {
        World w = withNotes(true);
        w.tablet.crashAt = 10; // 5 steps, 4 notes and a tag: all released, not signed in
        assertThrows(FakeTablet.Crash.class, () -> w.machine().pair(SERVER, "ABCD2345", Answer.MOVE));
        w.tablet.crashAt = 0;
        assertEquals("share_user", w.tablet.ownerOf("note2"));
        w.machine().pair(SERVER, "WXYZ7892", Answer.ASK);
        assertMoved(w);
        w.machine().unpair();
        assertBaseline(w);
        assertEquals(ORIGINAL, owners(w));
    }

    @Test
    public void unpairingAfterASecondServerReturnsNotesToTheirFirstAccount() throws Exception {
        World w = withNotes(true);
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        w.floox.uid = "dddddddddddddddddddddddd";
        assertTrue(assertThrows(PairingMachine.NotesWouldHide.class, () -> w.machine().pair("http://second.test", "WXYZ7892", Answer.REPLACE)).canMove);
        w.machine().pair("http://second.test", "WXYZ7892", Answer.MOVE);
        assertEquals("dddddddddddddddddddddddd", w.tablet.ownerOf("note1"));
        w.machine().unpair();
        assertEquals(ORIGINAL, owners(w));
    }

    @Test
    public void accountWithoutNotesIsNotAskedAbout() throws Exception {
        World w = withNotes(true);
        w.tablet.notes.keySet().removeIf(id -> w.tablet.ownerOf(id).equals(ONYX_UID));
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        assertEquals(FLOOX_UID, w.tablet.account.uid);
    }

    @Test
    public void unpairingWorksWhenTheNotesCannotBeReturnedYet() throws Exception {
        World w = withNotes(true);
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        w.tablet.notesClosed = true;
        assertThrows(PairingMachine.NotesNotReturned.class, () -> w.machine().unpair());
        assertEquals(w.clusterBefore, NativeConfig.canonical(w.tablet.cluster));
        assertTrue(w.tablet.ownedEverywhere().isEmpty());
        assertTrue(w.machine().status().notesToReturn);
        assertThrows(PairingMachine.NotesNotReturned.class, () -> w.machine().unpair());
        w.tablet.notesClosed = false;
        w.machine().unpair();
        assertBaseline(w);
        assertEquals(ORIGINAL, owners(w));
    }

    @Test
    public void uploadIsDoneWhenTheServerHasEveryNoteAndFile() throws Exception {
        World w = withNotes(true);
        w.tablet.notes.put("unsynced", new NativeBridge.Note("unsynced", ONYX_UID, 1, 1, false));
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        PairingMachine.Status st = w.machine().status();
        assertEquals("0 of 2", st.uploadedNotebooks + " of " + st.movedNotebooks);
        assertEquals(1, st.unsyncedNotebooks);
        w.floox.live.addAll(Arrays.asList("note1", "note2"));
        w.floox.objects.addAll(Arrays.asList("note1/shape/a.zip", "note2/shape/c.zip"));
        st = w.machine().status();
        assertEquals("1 of 2", st.uploadedNotebooks + " of " + st.movedNotebooks);
        w.floox.objects.add("note1/point/b");
        assertFalse(w.machine().status().notesUploaded); // the folder is not there yet
        assertTrue(w.floox.finished.isEmpty());
        w.floox.live.add("folder");
        st = w.machine().status();
        assertTrue(st.notesUploaded);
        assertEquals("2 of 2", st.uploadedNotebooks + " of " + st.movedNotebooks);
        assertEquals(java.util.Set.of("folder", "note1", "note2"), w.floox.finished);
        int requests = w.floox.noteRequests.size();
        assertTrue(w.machine().status().notesUploaded);
        assertEquals(requests, w.floox.noteRequests.size());
        w.floox.notesStatus = 501;
        assertTrue(w.machine().status().paired);
    }

    @Test
    public void uploadIsAskedForAgainOnlyWhileIncomplete() throws Exception {
        World w = withNotes(true);
        w.machine().uploadNotes(); // not paired
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        assertEquals(1, w.tablet.noteSyncs);
        w.machine().status(); // checking alone starts nothing
        assertEquals(1, w.tablet.noteSyncs);
        w.machine().uploadNotes();
        assertEquals(2, w.tablet.noteSyncs);
        w.floox.live.addAll(Arrays.asList("folder", "note1", "note2"));
        w.floox.objects.addAll(Arrays.asList("note1/shape/a.zip", "note1/point/b", "note2/shape/c.zip"));
        assertTrue(w.machine().status().notesUploaded);
        w.machine().uploadNotes();
        assertEquals(2, w.tablet.noteSyncs);

        w = new World();
        w.tablet.noteSyncFails = true; // only a warning
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        assertPaired(w);

        w = withNotes(true);
        w.tablet.noteSyncFails = true;
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        assertEquals(MOVED, owners(w));
        w.machine().uploadNotes();
        assertTrue(w.machine().status().paired);
        w.tablet.noteSyncFails = false;
        w.tablet.account = new NativeBridge.Account(true, ONYX_UID, "en"); // another account since
        w.machine().uploadNotes();
        assertEquals(0, w.tablet.noteSyncs);
    }

    @Test
    public void requestsFitTheServersLimits() throws Exception {
        World w = withNotes(true);
        java.util.List<String> files = new java.util.ArrayList<>();
        for (int i = 0; i < 1000; i++) files.add("note1/shape/" + "x".repeat(200) + i + ".zip");
        w.tablet.files.put("note1", files);
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        w.floox.noteRequests.clear();
        w.machine().status();
        int sent = 0;
        for (JSONObject body : w.floox.noteRequests) {
            assertTrue(body.toString().length() <= 65536);
            JSONArray batch = body.optJSONArray("files");
            if (batch == null) continue;
            assertTrue(batch.length() <= 400);
            sent += batch.length();
        }
        assertEquals(1001, sent);
    }

    /** Step numbers saved before the notes steps existed point one step too early. */
    @Test
    public void operationInterruptedByAnAppUpdateResumes() throws Exception {
        for (int step = 0; step <= 8; step++) {
            World w = new World();
            if (step > 0) {
                w.tablet.crashAt = step; // the steps before it ran
                int saved = step;
                assertThrows(FakeTablet.Crash.class, () -> w.machine().pair(SERVER, "ABCD2345", Answer.ASK));
                w.tablet.crashAt = 0;
                JSONObject s = w.store.read(PairingMachine.STATE);
                s.put("op", new JSONObject().put("kind", "pair").put("step", saved));
                w.store.write(PairingMachine.STATE, s);
                w.machine().resume();
            } else w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
            assertPaired(w);
        }
        for (int step = 0; step <= 8; step++) {
            World w = new World();
            w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
            if (step > 0) {
                w.tablet.crashAt = w.tablet.mutations + Math.min(step, 5);
                assertThrows(FakeTablet.Crash.class, () -> w.machine().unpair());
                w.tablet.crashAt = 0;
                JSONObject s = w.store.read(PairingMachine.STATE);
                // Old numbering: no RETURN_NOTES, so everything from the third step on was one less.
                int now = s.getJSONObject("op").getInt("step");
                s.getJSONObject("op").put("step", now >= 2 ? now - 1 : now);
                w.store.write(PairingMachine.STATE, s);
            }
            w.machine().unpair();
            assertBaseline(w);
        }
    }

    @Test
    public void noteFilesAreNamedAsKsyncUploadsThem() throws Exception {
        java.io.File root = java.nio.file.Files.createTempDirectory("ksync").toFile();
        String[] kept = {"document/n1/shape/p#r#1.zip", "document/n1/virtual/page/pb/v", "document/n1/virtual/doc/pb/n1", "document/n1/resource/data/i.png", "point/n1/p/p#r#points"};
        String[] skipped = {"document/n1/shape/p#r.zip", "document/n1/stash/archivedShape/1/p#r#1.zip", "document/n1/template/json/t", "document/n2/shape/p#r#1.zip", "point/n1/p/tmp"};
        for (String[] group : new String[][]{kept, skipped})
            for (String f : group) {
                java.io.File file = new java.io.File(root, f);
                file.getParentFile().mkdirs();
                java.nio.file.Files.write(file.toPath(), new byte[]{1});
            }
        assertTrue(new java.io.File(root, "document/n1/shape/p#empty#2.zip").createNewFile());
        assertEquals(java.util.Set.of("n1/shape/p#r#1.zip", "n1/virtual/page/pb/v", "n1/virtual/doc/pb/n1", "n1/resource/data/i.png", "n1/point/p#r#points"),
                new java.util.HashSet<>(NotesMove.files(root, "n1")));
        assertThrows(IllegalArgumentException.class, () -> NotesMove.files(root, "../n1"));
    }

    @Test
    public void stoppingAnOperationOfAPairedTabletIsKnownToLoseThePairing() throws Exception {
        World w = withNotes(true);
        assertFalse(w.machine().status().pairedBefore);
        w.tablet.crashAt = 3;
        assertThrows(FakeTablet.Crash.class, () -> w.machine().pair(SERVER, "ABCD2345", Answer.HIDE));
        assertFalse(w.machine().status().pairedBefore); // a first pairing
        w.tablet.crashAt = w.tablet.mutations + 2;
        assertThrows(FakeTablet.Crash.class, () -> w.machine().pair(SERVER, "WXYZ7892", Answer.HIDE));
        assertFalse(w.machine().status().pairedBefore); // still the first one
        w.tablet.crashAt = 0;
        w.machine().resume();
        assertTrue(w.machine().status().pairedBefore);

        w.tablet.crashAt = w.tablet.mutations + 2;
        assertThrows(FakeTablet.Crash.class, () -> w.machine().moveNotes());
        assertTrue(w.machine().status().pairedBefore);
        w.tablet.crashAt = 0;
        w.machine().resume();

        w.tablet.crashAt = w.tablet.mutations + 2;
        assertThrows(FakeTablet.Crash.class, () -> w.machine().pair(SERVER, "HJKM3456", Answer.ASK));
        assertTrue(w.machine().status().pairedBefore);
        w.tablet.crashAt = 0;
        w.machine().unpair();
        assertFalse(w.machine().status().pairedBefore);
        assertEquals(ORIGINAL, owners(w));
    }

    static PairingMachine.ReplacesPairing replaces(World w, String server, String code) throws Exception {
        String before = NativeConfig.canonical(w.tablet.cluster), state = String.valueOf(w.store.read(PairingMachine.STATE));
        int mutations = w.tablet.mutations, issued = w.floox.issued;
        PairingMachine.ReplacesPairing e = assertThrows(PairingMachine.ReplacesPairing.class, () -> w.machine().pair(server, code, Answer.ASK));
        assertEquals(mutations, w.tablet.mutations);
        assertEquals(before, NativeConfig.canonical(w.tablet.cluster));
        assertEquals(state, String.valueOf(w.store.read(PairingMachine.STATE)));
        assertEquals(issued, w.floox.issued); // the code is still unused
        return e;
    }

    @Test
    public void anotherServerReplacesAPairingOnlyAfterAsking() throws Exception {
        World w = new World();
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK); // an Onyx account is not a pairing
        JSONObject sent = w.floox.lastBody;
        PairingMachine.ReplacesPairing e = replaces(w, "http://second.test", "WXYZ7892");
        assertEquals(SERVER, e.current);
        assertFalse(e.otherUser);
        assertTrue(sent == w.floox.lastBody); // the new server heard nothing yet
        assertPaired(w);
        w.machine().pair("http://second.test", "WXYZ7892", Answer.REPLACE);
        assertEquals("http://second.test", w.machine().status().server);
        w.machine().unpair();
        assertBaseline(w);
    }

    @Test
    public void anotherUserOfTheServerReplacesAPairingOnlyAfterAsking() throws Exception {
        World w = withNotes(true);
        w.machine().pair(SERVER, "ABCD2345", Answer.MOVE);
        w.machine().pair("http://FLOOX.test:18080", "WXYZ7892", Answer.ASK); // the same user
        assertMoved(w);
        w.floox.uid = "dddddddddddddddddddddddd";
        PairingMachine.ReplacesPairing e = replaces(w, SERVER, "HJKM3456");
        assertTrue(e.otherUser);
        // Then the notes, one question at a time.
        assertThrows(PairingMachine.NotesWouldHide.class, () -> w.machine().pair(SERVER, "HJKM3456", Answer.REPLACE));
        w.machine().pair(SERVER, "HJKM3456", Answer.HIDE);
        assertEquals("dddddddddddddddddddddddd", w.tablet.account.uid);
        w.machine().unpair();
        assertEquals(ORIGINAL, owners(w));
    }

    @Test
    public void onlyALivePairingIsAskedAbout() throws Exception {
        World w = new World();
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        w.floox.status = 401; // removed in Floox
        w.machine().pair("http://second.test", "WXYZ7892", Answer.ASK);
        w.floox.status = 200;
        w.machine().unpair();
        w.machine().pair(SERVER, "HJKM3456", Answer.ASK);
        assertTrue(w.machine().status().paired);

        w = new World();
        w.tablet.crashAt = 7; // a first pairing, interrupted after the sign-in
        World first = w;
        assertThrows(FakeTablet.Crash.class, () -> first.machine().pair(SERVER, "ABCD2345", Answer.ASK));
        w.tablet.crashAt = 0;
        w.machine().pair("http://second.test", "WXYZ7892", Answer.ASK);

        w.tablet.crashAt = w.tablet.mutations + 3; // the pairing with the second server, interrupted while it is renewed
        assertThrows(FakeTablet.Crash.class, () -> first.machine().pair("http://second.test", "HJKM3456", Answer.ASK));
        w.tablet.crashAt = 0;
        w.floox.codes.add("AAAA2222");
        assertEquals("http://second.test", replaces(w, SERVER, "AAAA2222").current);
    }

    /** A paired world with the tablet's file for each book Floox lacks. */
    static void lacking(World w, String id, String name, int size) throws Exception {
        String path = "/storage/emulated/0/Books/" + name;
        w.floox.lacking.put(path, new String[]{id, String.valueOf(size)});
        w.tablet.bookFiles.put(path, new byte[size]);
    }

    @Test
    public void statusCountsOnlyTheBooksWhoseFileIsHere() throws Exception {
        World w = new World();
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        lacking(w, "b1", "one.epub", 100);
        lacking(w, "b2", "two.epub", 100);
        w.tablet.bookFiles.put("/storage/emulated/0/Books/two.epub", new byte[50]); // shrunk meanwhile
        w.floox.lacking.put("/storage/emulated/0/Books/gone.epub", new String[]{"b3", "100"}); // no file here
        w.floox.lacking.put("/storage/emulated/0/Books/out.epub", new String[]{"b4", "100"});
        w.tablet.bookFiles.put("/data/out.epub", new byte[100]); // outside /storage/
        assertEquals(1, w.machine().status().missingBooks); // only one.epub

        w.floox.lacking.put("/storage/emulated/0/Books/note.pdf", new String[]{"b5", "100"});
        w.tablet.bookFiles.put("/storage/emulated/0/Books/note.pdf", new byte[150]); // notes saved into it
        assertEquals(2, w.machine().status().missingBooks); // one.epub and the grown pdf

        w.floox.lacking.clear();
        assertEquals(0, w.machine().status().missingBooks);
    }

    @Test
    public void statusCountsNoMissingBooksWhenTheServerCannotSay() throws Exception {
        World w = new World();
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        lacking(w, "b1", "one.epub", 100);
        w.floox.booksStatus = 404; // an older server
        assertEquals(0, w.machine().status().missingBooks);
        w.floox.booksStatus = 500;
        assertEquals(0, w.machine().status().missingBooks);
        w.floox.booksStatus = 200;
        assertEquals(1, w.machine().status().missingBooks);
    }

    @Test
    public void uploadBooksSkipsWhatIsNotTheBooksFile() throws Exception {
        World w = new World();
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        lacking(w, "b1", "one.epub", 100);
        lacking(w, "b2", "three.epub", 100);
        lacking(w, "b3", "two.epub", 100);
        w.floox.lacking.put("/storage/emulated/0/Books/elsewhere.epub", new String[]{"b4", "100"}); // on another tablet
        List<String> seen = new ArrayList<>();
        int skipped = w.machine().uploadBooks((done, total) -> {
            seen.add(done + "/" + total);
            if (done == 1) w.tablet.bookFiles.put("/storage/emulated/0/Books/two.epub", new byte[50]); // changed meanwhile
            return true;
        });
        assertEquals(1, skipped);
        assertEquals(Arrays.asList("0/3", "1/3", "2/3"), seen);
        assertEquals(new java.util.TreeSet<>(Arrays.asList("b1", "b2")), w.floox.bookFiles.keySet());
        assertEquals(0, w.machine().status().missingBooks);
    }

    @Test
    public void uploadBooksStopsWhenAsked() throws Exception {
        World w = new World();
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        lacking(w, "b1", "one.epub", 100);
        lacking(w, "b2", "two.epub", 100);
        assertEquals(0, w.machine().uploadBooks((done, total) -> done < 1));
        assertEquals(1, w.machine().status().missingBooks);
    }

    @Test
    public void uploadBooksStopsOnAServerFailure() throws Exception {
        World w = new World();
        w.machine().pair(SERVER, "ABCD2345", Answer.ASK);
        lacking(w, "b1", "one.epub", 100);
        w.floox.putBookFailure = new FlooxApi.HttpStatus(500);
        assertThrows(FlooxApi.HttpStatus.class, () -> w.machine().uploadBooks((done, total) -> true));
        assertEquals(1, w.machine().status().missingBooks);
    }
}
