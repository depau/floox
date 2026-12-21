// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/ServerClient.java, Apache-2.0.
package eu.depau.floox.companion;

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

    final class HttpStatus extends IOException {
        public final int status;

        public HttpStatus(int status) {
            super("server answered HTTP " + status);
            this.status = status;
        }
    }

    final class Http implements FlooxApi {
        private static final int LIMIT = 262144;

        @Override
        public JSONObject enroll(String base, JSONObject body) throws Exception {
            HttpURLConnection c = open(base + "/api/v1/boox/enroll", "POST", null);
            try {
                c.setDoOutput(true);
                c.setRequestProperty("Content-Type", "application/json");
                try (OutputStream out = c.getOutputStream()) { out.write(body.toString().getBytes(StandardCharsets.UTF_8)); }
                int status = c.getResponseCode();
                if (status < 200 || status >= 300) throw new HttpStatus(status);
                try (InputStream in = c.getInputStream()) { return new JSONObject(readLimited(in)); }
            } finally { c.disconnect(); }
        }

        @Override
        public int status(String base, String companionToken) throws Exception {
            HttpURLConnection c = open(base + "/api/v1/boox/device/status", "GET", companionToken);
            try { return c.getResponseCode(); } finally { c.disconnect(); }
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
