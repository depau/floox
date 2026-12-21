// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/ServerClient.java, Apache-2.0.
package eu.depau.floox.companion;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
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
     * POST /api/v1/boox/device/notes with the companion token: which of {"ids": [...], "files": [...]}
     * the account lacks, as {"deleted", "absent", "missing"}. "finish" tells the account's other
     * tablets, when nothing is lacking. A non-2xx reply throws {@link HttpStatus}: older servers
     * don't have it.
     */
    JSONObject notes(String base, String companionToken, JSONObject body) throws Exception;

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

        @Override
        public JSONObject enroll(String base, JSONObject body) throws Exception {
            return post(base + "/api/v1/boox/enroll", null, body);
        }

        @Override
        public JSONObject notes(String base, String companionToken, JSONObject body) throws Exception {
            return post(base + "/api/v1/boox/device/notes", companionToken, body);
        }

        private static JSONObject post(String url, String token, JSONObject body) throws Exception {
            HttpURLConnection c = open(url, "POST", token);
            try {
                c.setDoOutput(true);
                c.setRequestProperty("Content-Type", "application/json");
                try (OutputStream out = c.getOutputStream()) { out.write(body.toString().getBytes(StandardCharsets.UTF_8)); }
                int status = c.getResponseCode();
                if (status < 200 || status >= 300) throw new HttpStatus(status, status == 409 && canMoveNotes(c));
                try (InputStream in = c.getInputStream()) { return new JSONObject(readLimited(in)); }
            } finally { c.disconnect(); }
        }

        @Override
        public int status(String base, String companionToken) throws Exception {
            HttpURLConnection c = open(base + "/api/v1/boox/device/status", "GET", companionToken);
            try { return c.getResponseCode(); } finally { c.disconnect(); }
        }

        private static boolean canMoveNotes(HttpURLConnection c) {
            try (InputStream in = c.getErrorStream()) { return in != null && new JSONObject(readLimited(in)).optBoolean("canMoveNotes"); }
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

        private static String readLimited(InputStream in) throws IOException {
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            byte[] b = new byte[4096];
            int n;
            while ((n = in.read(b)) != -1) {
                if (out.size() + n > LIMIT) throw new IOException("server reply too large");
                out.write(b, 0, n);
            }
            return out.toString(StandardCharsets.UTF_8.name());
        }
    }
}
