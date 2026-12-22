package eu.depau.floox.companion;

import org.json.JSONObject;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import java.io.File;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;

import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

public class StateStoreTest {
    @Rule public TemporaryFolder tmp = new TemporaryFolder();

    /** A software AES key standing in for the AndroidKeyStore one. */
    static final class MemoryKeys implements StateStore.Keys {
        SecretKey key;
        boolean invalidated;

        @Override public SecretKey get() { return invalidated ? new Invalid() : key; }

        @Override public SecretKey generate() throws Exception {
            KeyGenerator g = KeyGenerator.getInstance("AES");
            g.init(256);
            invalidated = false;
            return key = g.generateKey();
        }

        @Override public void delete() { key = null; invalidated = false; }
    }

    /** What a permanently invalidated keystore key does: refuses cipher init. */
    static final class Invalid implements SecretKey {
        @Override public String getAlgorithm() { return "Invalid"; }
        @Override public String getFormat() { return null; }
        @Override public byte[] getEncoded() { return null; }
    }

    private StateStore.FileStore store(MemoryKeys keys) { return new StateStore.FileStore(tmp.getRoot(), new StateStore.AesGcm(keys)); }

    @Test
    public void roundTripIsEncryptedAndAtomic() throws Exception {
        MemoryKeys keys = new MemoryKeys();
        StateStore.FileStore s = store(keys);
        assertNull(s.read("pairing"));
        s.write("pairing", new JSONObject().put("a", 1).put("secret", "s3cret-code-1"));
        s.write("pairing", new JSONObject().put("a", 2).put("secret", "s3cret-code-1"));
        assertEquals(2, s.read("pairing").getInt("a"));
        assertEquals(1, tmp.getRoot().list().length);
        byte[] raw = Files.readAllBytes(s.file("pairing").toPath());
        assertEquals(StateStore.FileStore.VERSION, raw[0]);
        assertFalse(new String(raw, StandardCharsets.ISO_8859_1).contains("s3cret"));
        // A fresh store over the same key reads it back (app restart).
        assertEquals(2, store(keys).read("pairing").getInt("a"));
        s.delete("pairing");
        assertNull(s.read("pairing"));
        s.delete("pairing");
    }

    @Test
    public void lostKeyMeansNoState() throws Exception {
        MemoryKeys keys = new MemoryKeys();
        StateStore.FileStore s = store(keys);
        s.write("pairing", new JSONObject().put("a", 1));
        keys.delete(); // keystore wiped, e.g. app restored onto another device
        assertNull(s.read("pairing"));
        assertFalse(s.file("pairing").exists());
        s.write("pairing", new JSONObject().put("a", 3)); // a new key is made
        assertEquals(3, s.read("pairing").getInt("a"));
    }

    @Test
    public void invalidatedKeyMeansNoStateAndIsReplaced() throws Exception {
        MemoryKeys keys = new MemoryKeys();
        StateStore.FileStore s = store(keys);
        s.write("pairing", new JSONObject().put("a", 1));
        keys.invalidated = true;
        assertNull(s.read("pairing"));
        keys.invalidated = true;
        s.write("pairing", new JSONObject().put("a", 4));
        assertFalse(keys.invalidated);
        assertEquals(4, s.read("pairing").getInt("a"));
    }

    @Test
    public void corruptSwappedOrUnknownRecordsReadAsMissing() throws Exception {
        MemoryKeys keys = new MemoryKeys();
        StateStore.FileStore s = store(keys);
        File f = s.file("pairing");

        s.write("pairing", new JSONObject().put("a", 1));
        byte[] raw = Files.readAllBytes(f.toPath());
        raw[raw.length - 1] ^= 1;
        Files.write(f.toPath(), raw);
        assertNull(s.read("pairing"));

        // A record moved under another name does not authenticate.
        s.write("installation", new JSONObject().put("id", "x"));
        Files.copy(s.file("installation").toPath(), f.toPath());
        assertNull(s.read("pairing"));

        Files.write(f.toPath(), new byte[]{9, 1, 2, 3});
        assertNull(s.read("pairing"));
        Files.write(f.toPath(), new byte[0]);
        assertNull(s.read("pairing"));
        assertFalse(f.exists());
        assertEquals("x", s.read("installation").getString("id"));
    }

    @Test
    public void lostStateLeavesTheLiveTabletInCharge() throws Exception {
        PairingMachineTest.World w = new PairingMachineTest.World();
        MemoryKeys keys = new MemoryKeys();
        StateStore.FileStore s = store(keys);
        new PairingMachine(w.tablet, s, w.floox).pair(PairingMachineTest.SERVER, "ABCD2345", PairingMachine.Answer.ASK);
        assertTrue(new PairingMachine(w.tablet, s, w.floox).status().paired);
        keys.delete();
        PairingMachine m = new PairingMachine(w.tablet, s, w.floox);
        PairingMachine.Status st = m.status();
        assertFalse(st.paired);
        assertTrue(st.flooxEntries);
        assertTrue(st.canUnpair);
        m.unpair();
        assertTrue(w.tablet.ownedEverywhere().isEmpty());
        assertFalse(m.status().canUnpair);
    }
}
