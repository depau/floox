package eu.depau.floox.companion;

import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.StandardCopyOption;
import java.security.GeneralSecurityException;
import java.security.InvalidKeyException;
import java.security.KeyStore;
import java.security.UnrecoverableKeyException;
import java.util.Arrays;

import javax.crypto.AEADBadTagException;
import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;
import javax.crypto.spec.GCMParameterSpec;

/** Durable named JSON records; each write replaces a record atomically. */
public interface StateStore {
    /** The record, or null when there is none or it can no longer be decrypted. */
    JSONObject read(String name) throws Exception;

    void write(String name, JSONObject value) throws Exception;

    void delete(String name) throws Exception;

    /** A record that can never be decrypted again: its key is gone or the bytes are corrupt. */
    final class Unreadable extends Exception {
        Unreadable(String message, Throwable cause) { super(message, cause); }
    }

    /** Authenticated encryption of a record; {@code aad} binds it to its name. */
    interface Cipher {
        byte[] seal(byte[] plain, byte[] aad) throws Exception;

        /** Throws {@link Unreadable} when the record cannot be decrypted with any key we still have. */
        byte[] open(byte[] sealed, byte[] aad) throws Exception;
    }

    /**
     * Encrypted files in the app's private directory (allowBackup is off), one per record:
     * a format version byte, then the cipher's output. A record that cannot be read
     * (unknown version, corrupt, key lost or invalidated) is deleted and read as missing:
     * the pairing machine then works from the tablet's live state alone, as after the
     * app's data was cleared.
     */
    final class FileStore implements StateStore {
        static final byte VERSION = 1;
        private final File dir;
        private final Cipher cipher;

        public FileStore(File dir, Cipher cipher) {
            this.dir = dir;
            this.cipher = cipher;
        }

        File file(String name) { return new File(dir, name + ".state"); }

        private static byte[] aad(String name) { return ("floox-companion-state/" + VERSION + "/" + name).getBytes(StandardCharsets.UTF_8); }

        @Override
        public synchronized JSONObject read(String name) throws Exception {
            File f = file(name);
            if (!f.exists()) return null;
            byte[] raw = Files.readAllBytes(f.toPath());
            try {
                if (raw.length < 1 || raw[0] != VERSION) throw new Unreadable("unknown state format", null);
                byte[] plain = cipher.open(Arrays.copyOfRange(raw, 1, raw.length), aad(name));
                try { return new JSONObject(new String(plain, StandardCharsets.UTF_8)); }
                catch (JSONException e) { throw new Unreadable("corrupt state", e); }
            } catch (Unreadable e) {
                Files.deleteIfExists(f.toPath());
                return null;
            }
        }

        @Override
        public synchronized void write(String name, JSONObject value) throws Exception {
            byte[] sealed = cipher.seal(value.toString().getBytes(StandardCharsets.UTF_8), aad(name));
            File tmp = new File(dir, name + ".state.tmp");
            try (FileOutputStream out = new FileOutputStream(tmp)) {
                out.write(VERSION);
                out.write(sealed);
                out.getFD().sync();
            }
            Files.move(tmp.toPath(), file(name).toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
        }

        @Override
        public synchronized void delete(String name) throws IOException {
            Files.deleteIfExists(file(name).toPath());
        }
    }

    /** Where the AES key lives. */
    interface Keys {
        /** The key, or null when there is none. */
        SecretKey get() throws Exception;

        SecretKey generate() throws Exception;

        void delete() throws Exception;
    }

    /** AES-256-GCM, 12-byte IV chosen by the provider, stored as IV || ciphertext+tag. */
    final class AesGcm implements Cipher {
        static final int IV = 12, TAG_BITS = 128;
        private final Keys keys;

        public AesGcm(Keys keys) { this.keys = keys; }

        @Override
        public byte[] seal(byte[] plain, byte[] aad) throws Exception {
            javax.crypto.Cipher c = javax.crypto.Cipher.getInstance("AES/GCM/NoPadding");
            try { c.init(javax.crypto.Cipher.ENCRYPT_MODE, key()); }
            catch (InvalidKeyException e) {
                // Permanently invalidated: every record sealed with it is lost anyway.
                keys.delete();
                c = javax.crypto.Cipher.getInstance("AES/GCM/NoPadding");
                c.init(javax.crypto.Cipher.ENCRYPT_MODE, keys.generate());
            }
            c.updateAAD(aad);
            byte[] iv = c.getIV(), body = c.doFinal(plain);
            byte[] out = Arrays.copyOf(iv, IV + body.length);
            System.arraycopy(body, 0, out, IV, body.length);
            return out;
        }

        @Override
        public byte[] open(byte[] sealed, byte[] aad) throws Exception {
            if (sealed.length < IV + TAG_BITS / 8) throw new Unreadable("truncated state", null);
            SecretKey key;
            try { key = keys.get(); }
            catch (UnrecoverableKeyException e) { keys.delete(); throw new Unreadable("state key lost", e); }
            if (key == null) throw new Unreadable("state key missing", null);
            javax.crypto.Cipher c = javax.crypto.Cipher.getInstance("AES/GCM/NoPadding");
            try { c.init(javax.crypto.Cipher.DECRYPT_MODE, key, new GCMParameterSpec(TAG_BITS, sealed, 0, IV)); }
            catch (InvalidKeyException e) { keys.delete(); throw new Unreadable("state key invalidated", e); }
            c.updateAAD(aad);
            try { return c.doFinal(sealed, IV, sealed.length - IV); }
            catch (AEADBadTagException e) { throw new Unreadable("state does not authenticate", e); }
        }

        private SecretKey key() throws Exception {
            SecretKey k;
            try { k = keys.get(); }
            catch (UnrecoverableKeyException e) { keys.delete(); k = null; }
            return k != null ? k : keys.generate();
        }
    }

    /** The non-exportable AES key in AndroidKeyStore that encrypts the saved state. */
    final class KeystoreCipher implements Keys {
        static final String ALIAS = "floox-companion-state", PROVIDER = "AndroidKeyStore";

        private KeystoreCipher() {}

        public static Cipher create() { return new AesGcm(new KeystoreCipher()); }

        private static KeyStore store() throws GeneralSecurityException, IOException {
            KeyStore ks = KeyStore.getInstance(PROVIDER);
            ks.load(null);
            return ks;
        }

        @Override public SecretKey get() throws Exception { return (SecretKey) store().getKey(ALIAS, null); }

        @Override public SecretKey generate() throws Exception {
            KeyGenerator g = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, PROVIDER);
            g.init(new KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
                    .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                    .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                    .setKeySize(256)
                    .build());
            return g.generateKey();
        }

        @Override public void delete() throws Exception { store().deleteEntry(ALIAS); }
    }
}
