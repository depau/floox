package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.Before;
import org.junit.Test;

import java.util.List;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertThrows;
import static org.junit.Assert.assertTrue;

public class ReadingSyncTest {
    private static final long HOUR = 3_600_000;
    private PairingMachineTest.World w;

    @Before
    public void pair() throws Exception {
        w = new PairingMachineTest.World();
        w.machine().pair(PairingMachineTest.SERVER, "ABCD2345", PairingMachine.Answer.ASK);
        w.floox.read = new JSONArray();
    }

    private boolean run(boolean force) throws Exception {
        return new ReadingSync(w.tablet, w.store, w.floox, (message, cause) -> {}).run(force);
    }

    private void there(String id, String progress, long lastAccess) throws Exception {
        w.floox.read.put(new JSONObject().put("id", id).put("progress", progress).put("lastAccess", lastAccess));
    }

    @Test
    public void syncsOnlyBooksThisTabletReadLast() throws Exception {
        w.tablet.readings.put("asleep", "79/100"); // BOOX sent the time but not the position
        there("asleep", "53/100", 5 * HOUR);
        w.tablet.read("asleep", 5, 5 * HOUR - 1000);
        w.tablet.readings.put("elsewhere", "10/100"); // read on another tablet since
        there("elsewhere", "60/100", 9 * HOUR);
        w.tablet.read("elsewhere", 1, 2 * HOUR);
        w.tablet.readings.put("never", "10/100"); // not in this tablet's log
        there("never", "60/100", 0);
        w.tablet.readings.put("same", "5/100");
        there("same", "5/100", HOUR);
        w.tablet.read("same", 1, HOUR);
        w.tablet.readings.put("unknown", "5/100"); // not in Floox
        w.tablet.read("unknown", 1, HOUR);
        assertTrue(run(false));
        assertEquals(List.of("asleep"), w.tablet.syncedBooks);
    }

    @Test
    public void sendsEachEventOnceAndAsksNothingWhenNothingWasRead() throws Exception {
        for (int type : new int[]{0, 1, 3, 1, 5}) w.tablet.read("b", type, HOUR); // 3: a dictionary lookup, 5: closed
        run(false);
        assertEquals(List.of(1L, 2L, 4L), w.floox.events);
        assertEquals(1, w.floox.bookListings);
        run(false);
        assertEquals(1, w.floox.bookListings);
        run(true); // the app was opened
        assertEquals(2, w.floox.bookListings);
        w.tablet.read("b", 1, HOUR);
        run(false);
        assertEquals(List.of(1L, 2L, 4L, 6L), w.floox.events);
    }

    @Test
    public void aFailureIsTriedAgain() throws Exception {
        w.tablet.read("b", 1, HOUR);
        w.floox.statisticsStatus = 501; // an older server
        assertThrows(FlooxApi.HttpStatus.class, () -> run(false));
        w.floox.statisticsStatus = 200;
        w.floox.booksStatus = 503;
        assertThrows(FlooxApi.HttpStatus.class, () -> run(false));
        w.floox.booksStatus = 200;
        w.tablet.readings.put("b", "2/100");
        there("b", "1/100", HOUR);
        w.tablet.bookSyncFails = true; // one book must not hold up the rest
        run(false);
        assertEquals(List.of(1L), w.floox.events);
    }

    @Test
    public void anotherUserDoesNotGetThePreviousReadings() throws Exception {
        w.tablet.read("b", 1, HOUR);
        run(false);
        JSONObject state = w.store.read(PairingMachine.STATE);
        state.getJSONObject("profile").put("companionToken", "paired-again");
        w.store.write(PairingMachine.STATE, state);
        run(false); // the same user, maybe on a new server
        assertEquals(List.of(1L, 1L), w.floox.events);

        String other = "ffffffffffffffffffffffff";
        state.getJSONObject("profile").put("companionToken", "other").put("nativeUid", other);
        w.store.write(PairingMachine.STATE, state);
        w.tablet.account = new NativeBridge.Account(true, other, w.tablet.account.clusterId);
        run(false);
        w.tablet.read("b", 1, HOUR);
        run(false);
        assertEquals(List.of(1L, 1L, 2L), w.floox.events);
        state.getJSONObject("profile").put("companionToken", "other-again");
        w.store.write(PairingMachine.STATE, state);
        run(false);
        assertEquals(List.of(1L, 1L, 2L, 2L), w.floox.events);
    }

    @Test
    public void doesNothingUnlessPaired() throws Exception {
        w.tablet.read("b", 1, HOUR);
        w.tablet.account = NativeBridge.Account.SIGNED_OUT; // still paired by record: keep trying
        assertTrue(run(true));
        w.machine().unpair();
        assertFalse(run(true));
        assertTrue(w.floox.events.isEmpty());
        assertEquals(0, w.floox.bookListings);
    }
}
