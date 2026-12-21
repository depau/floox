package eu.depau.floox.companion;

import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.StandardCopyOption;

/** Durable named JSON records; each write replaces a record atomically. */
public interface StateStore {
    JSONObject read(String name) throws Exception;

    void write(String name, JSONObject value) throws Exception;

    void delete(String name) throws Exception;

    /** Files in the app's private directory (allowBackup is off). */
    final class FileStore implements StateStore {
        private final File dir;

        public FileStore(File dir) { this.dir = dir; }

        private File file(String name) { return new File(dir, name + ".json"); }

        @Override
        public synchronized JSONObject read(String name) throws Exception {
            File f = file(name);
            if (!f.exists()) return null;
            return new JSONObject(new String(java.nio.file.Files.readAllBytes(f.toPath()), StandardCharsets.UTF_8));
        }

        @Override
        public synchronized void write(String name, JSONObject value) throws Exception {
            File tmp = new File(dir, name + ".json.tmp");
            try (FileOutputStream out = new FileOutputStream(tmp)) {
                out.write(value.toString().getBytes(StandardCharsets.UTF_8));
                out.getFD().sync();
            }
            java.nio.file.Files.move(tmp.toPath(), file(name).toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
        }

        @Override
        public synchronized void delete(String name) throws IOException {
            java.nio.file.Files.deleteIfExists(file(name).toPath());
        }
    }
}
