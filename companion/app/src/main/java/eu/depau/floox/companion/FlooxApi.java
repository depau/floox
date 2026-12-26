// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/ServerClient.java, Apache-2.0.
package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;

/** The Floox companion endpoints (internal/device/enroll.go and service.go). */
public interface FlooxApi {
    /** POST /api/v1/boox/enroll; a non-2xx reply throws {@link HttpStatus}. */
    JSONObject enroll(String base, JSONObject body) throws Exception;

    /** GET /api/v1/boox/device/status with the companion token; returns the HTTP status. */
    int status(String base, String companionToken) throws Exception;

    /**
     * The versionCode this app needs for the server, from the same endpoint's {"app": {"code"}}; 0 when
     * the server doesn't say. A non-2xx reply throws {@link HttpStatus}.
     */
    int appCode(String base, String companionToken) throws Exception;

    /**
     * POST /api/v1/boox/device/notes with the companion token: which of {"ids": [...], "files": [...]}
     * the account lacks, as {"deleted", "absent", "missing"}. "finish" tells the account's other
     * tablets, when nothing is lacking. A non-2xx reply throws {@link HttpStatus}: older servers
     * don't have it.
     */
    JSONObject notes(String base, String companionToken, JSONObject body) throws Exception;

    /**
     * POST /api/v1/boox/device/books with the companion token: the account's books
     * whose file is not on Floox, as {"books": [{"id", "path", "size"}]}, and how far it knows each
     * book was read and when, as {"read": [{"id", "progress", "lastAccess"}]}. Throws
     * {@link HttpStatus} on any other status: a 404 means an older server without the feature.
     */
    JSONObject books(String base, String companionToken) throws Exception;

    /**
     * POST /api/v1/boox/device/statistics with the companion token: rows of BOOX's reading log, which
     * the server stores once each. A non-2xx reply throws {@link HttpStatus}: older servers don't have it.
     */
    void statistics(String base, String companionToken, JSONArray events) throws Exception;

    /**
     * PUT /api/v1/boox/device/books/&lt;id&gt; with exactly {@code size} bytes of the file, streamed.
     * Any non-2xx status throws {@link HttpStatus}: 404 gone, 409/422 not this book's file, 413 too large.
     */
    void putBook(String base, String companionToken, String id, InputStream in, long size) throws Exception;

    final class HttpStatus extends IOException {
        public final int status;
        /** On a 409 from enroll: the server can take the tablet's notes into the account. */
        public final boolean canMoveNotes;

        public HttpStatus(int status) { this(status, false); }

        public HttpStatus(int status, boolean canMoveNotes) {
            super("server answered HTTP " + status);
            this.status = status;
            this.canMoveNotes = canMoveNotes;
        }
    }

    final class Http implements FlooxApi {
        private static final int LIMIT = 262144;
        private static final int BOOKS_LIMIT = 8 << 20, APK_LIMIT = 32 << 20;

        @Override
        public JSONObject enroll(String base, JSONObject body) throws Exception {
            return post(base + "/api/v1/boox/enroll", null, body);
        }

        @Override
        public JSONObject notes(String base, String companionToken, JSONObject body) throws Exception {
            return post(base + "/api/v1/boox/device/notes", companionToken, body);
        }

        @Override
        public void statistics(String base, String companionToken, JSONArray events) throws Exception {
            post(base + "/api/v1/boox/device/statistics", companionToken, events);
        }

        @Override
        public JSONObject books(String base, String companionToken) throws Exception {
            HttpURLConnection c = open(base + "/api/v1/boox/device/books", "POST", companionToken);
            try {
                c.setDoOutput(true);
                c.setRequestProperty("Content-Type", "application/json");
                try (OutputStream out = c.getOutputStream()) { out.write(new JSONObject().toString().getBytes(StandardCharsets.UTF_8)); }
                int status = c.getResponseCode();
                if (status < 200 || status >= 300) throw new HttpStatus(status);
                try (InputStream in = c.getInputStream()) { return new JSONObject(readLimited(in, BOOKS_LIMIT)); }
            } finally { c.disconnect(); }
        }

        @Override
        public void putBook(String base, String companionToken, String id, InputStream in, long size) throws Exception {
            HttpURLConnection c = open(base + "/api/v1/boox/device/books/" + id, "PUT", companionToken);
            try {
                c.setDoOutput(true);
                c.setFixedLengthStreamingMode(size);
                c.setReadTimeout(300000); // a big book over slow Wi-Fi takes a while
                try (OutputStream out = c.getOutputStream()) {
                    byte[] b = new byte[8192];
                    for (long left = size; left > 0; ) {
                        int n = in.read(b, 0, (int) Math.min(b.length, left));
                        if (n < 0) throw new IOException("the book file ended before its size");
                        out.write(b, 0, n);
                        left -= n;
                    }
                }
                int status = c.getResponseCode();
                if (status < 200 || status >= 300) throw new HttpStatus(status);
            } finally { c.disconnect(); }
        }

        private static JSONObject post(String url, String token, Object body) throws Exception {
            HttpURLConnection c = open(url, "POST", token);
            try {
                c.setDoOutput(true);
                c.setRequestProperty("Content-Type", "application/json");
                try (OutputStream out = c.getOutputStream()) { out.write(body.toString().getBytes(StandardCharsets.UTF_8)); }
                int status = c.getResponseCode();
                if (status < 200 || status >= 300) throw new HttpStatus(status, status == 409 && canMoveNotes(c));
                try (InputStream in = c.getInputStream()) { return new JSONObject(readLimited(in, LIMIT)); }
            } finally { c.disconnect(); }
        }

        @Override
        public int status(String base, String companionToken) throws Exception {
            HttpURLConnection c = open(base + "/api/v1/boox/device/status", "GET", companionToken);
            try { return c.getResponseCode(); } finally { c.disconnect(); }
        }

        @Override
        public int appCode(String base, String companionToken) throws Exception {
            HttpURLConnection c = open(base + "/api/v1/boox/device/status", "GET", companionToken);
            try {
                int status = c.getResponseCode();
                if (status < 200 || status >= 300) throw new HttpStatus(status);
                try (InputStream in = c.getInputStream()) {
                    JSONObject app = new JSONObject(readLimited(in, LIMIT)).optJSONObject("app");
                    return app == null ? 0 : app.optInt("code");
                }
            } finally { c.disconnect(); }
        }

        /** GET of the app's APK. */
        void download(String url, File to) throws IOException {
            HttpURLConnection c = open(url, "GET", null);
            c.setReadTimeout(90000); // the server may have to fetch it first
            try {
                int status = c.getResponseCode();
                if (status != 200) throw new HttpStatus(status);
                try (InputStream in = c.getInputStream(); OutputStream out = new FileOutputStream(to)) {
                    byte[] b = new byte[8192];
                    long size = 0;
                    for (int n; (n = in.read(b)) != -1; out.write(b, 0, n))
                        if ((size += n) > APK_LIMIT) throw new IOException("server reply too large");
                }
            } finally { c.disconnect(); }
        }

        private static boolean canMoveNotes(HttpURLConnection c) {
            try (InputStream in = c.getErrorStream()) { return in != null && new JSONObject(readLimited(in, LIMIT)).optBoolean("canMoveNotes"); }
            catch (IOException | JSONException e) { return false; }
        }

        private static HttpURLConnection open(String url, String method, String token) throws IOException {
            HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
            c.setConnectTimeout(15000);
            c.setReadTimeout(15000);
            c.setInstanceFollowRedirects(false);
            c.setRequestMethod(method);
            c.setRequestProperty("Accept", "application/json");
            if (token != null) c.setRequestProperty("Authorization", "Bearer " + token);
            return c;
        }

        private static String readLimited(InputStream in, int limit) throws IOException {
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            byte[] b = new byte[4096];
            int n;
            while ((n = in.read(b)) != -1) {
                if (out.size() + n > limit) throw new IOException("server reply too large");
                out.write(b, 0, n);
            }
            return out.toString(StandardCharsets.UTF_8.name());
        }
    }
}
