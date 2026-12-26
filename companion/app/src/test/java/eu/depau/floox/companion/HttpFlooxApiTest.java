package eu.depau.floox.companion;

import org.json.JSONObject;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.util.HashMap;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.atomic.AtomicReference;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertThrows;
import static org.junit.Assert.assertTrue;

/** The HTTP client against a minimal local server (the Android unit-test classpath has no HttpServer). */
public class HttpFlooxApiTest {
    private ServerSocket socket;
    private Thread loop;
    private String base;
    private final AtomicReference<String> body = new AtomicReference<>(), auth = new AtomicReference<>();
    private String lastUpload, putAuth;
    private long putLength = -1;
    private boolean chunked;

    @Before
    public void start() throws Exception {
        socket = new ServerSocket(0, 10, InetAddress.getLoopbackAddress());
        base = "http://127.0.0.1:" + socket.getLocalPort();
        loop = new Thread(() -> {
            while (!socket.isClosed()) {
                try (Socket c = socket.accept()) { handle(c); } catch (Exception ignored) {}
            }
        });
        loop.setDaemon(true);
        loop.start();
    }

    private void handle(Socket c) throws Exception {
        BufferedReader in = new BufferedReader(new InputStreamReader(c.getInputStream(), StandardCharsets.ISO_8859_1));
        String[] request = in.readLine().split(" ");
        Map<String, String> headers = new HashMap<>();
        for (String line; !(line = in.readLine()).isEmpty(); ) {
            int i = line.indexOf(':');
            headers.put(line.substring(0, i).trim().toLowerCase(Locale.ROOT), line.substring(i + 1).trim());
        }
        char[] content = new char[Integer.parseInt(headers.getOrDefault("content-length", "0"))];
        for (int n = 0; n < content.length; ) n += in.read(content, n, content.length - n);
        int status;
        String reply = "";
        if (request[1].equals("/api/v1/boox/enroll") && request[0].equals("POST")) {
            body.set(new String(content));
            boolean ok = new JSONObject(body.get()).getString("code").equals("ABCD2345");
            boolean another = !new JSONObject(body.get()).optString("nativeUid").isEmpty();
            status = !ok ? 401 : another ? 409 : 200;
            reply = !ok ? "{\"code\":-1}" : another ? "{\"error\":\"native_identity_mismatch\",\"canMoveNotes\":true}" : "{\"version\":1}";
        } else if (request[1].equals("/api/v1/boox/device/notes") && request[0].equals("POST")) {
            body.set(new String(content));
            auth.set(headers.get("authorization"));
            status = "Bearer good".equals(auth.get()) ? 200 : 501;
            reply = "{\"deleted\":[],\"absent\":[\"n1\"],\"missing\":[]}";
        } else if (request[1].equals("/api/v1/boox/device/status")) {
            auth.set(headers.get("authorization"));
            status = "Bearer removed".equals(auth.get()) ? 401 : 200;
            reply = "Bearer good".equals(auth.get()) ? "{\"app\":{\"code\":226}}" : "{}";
        } else if (request[1].equals("/companion.apk")) {
            status = 200;
            reply = "the app";
        } else if (request[1].equals("/api/v1/boox/device/books") && request[0].equals("POST")) {
            body.set(new String(content));
            auth.set(headers.get("authorization"));
            status = "Bearer good".equals(auth.get()) ? 200 : 401;
            reply = "{\"books\":[{\"id\":\"b1\",\"path\":\"/storage/emulated/0/Books/x.epub\",\"size\":326222}]}";
        } else if (request[1].startsWith("/api/v1/boox/device/books/") && request[0].equals("PUT")) {
            putAuth = headers.get("authorization");
            putLength = Integer.parseInt(headers.getOrDefault("content-length", "-1"));
            chunked = headers.containsKey("transfer-encoding");
            lastUpload = new String(content);
            status = request[1].endsWith("/gone") ? 404
                    : request[1].endsWith("/wrong") ? 409
                    : request[1].endsWith("/toolarge") ? 413 : 204;
        } else status = 404;
        byte[] out = reply.getBytes(StandardCharsets.UTF_8);
        OutputStream o = c.getOutputStream();
        o.write(("HTTP/1.1 " + status + " X\r\nContent-Type: application/json\r\nContent-Length: " + out.length
                + "\r\nConnection: close\r\n\r\n").getBytes(StandardCharsets.ISO_8859_1));
        o.write(out);
        o.flush();
    }

    @After
    public void stop() throws Exception { socket.close(); }

    @Test
    public void enrollPostsJsonAndMapsRefusals() throws Exception {
        FlooxApi api = new FlooxApi.Http();
        assertEquals(1, api.enroll(base, new JSONObject().put("code", "ABCD2345")).getInt("version"));
        assertEquals("ABCD2345", new JSONObject(body.get()).getString("code"));
        FlooxApi.HttpStatus refused = assertThrows(FlooxApi.HttpStatus.class, () -> api.enroll(base, new JSONObject().put("code", "WXYZ7892")));
        assertEquals(401, refused.status);
        assertFalse(refused.canMoveNotes);
        refused = assertThrows(FlooxApi.HttpStatus.class, () -> api.enroll(base, new JSONObject().put("code", "ABCD2345").put("nativeUid", "a")));
        assertEquals(409, refused.status);
        assertTrue(refused.canMoveNotes);
    }

    @Test
    public void notesPostsWithTheCompanionToken() throws Exception {
        FlooxApi api = new FlooxApi.Http();
        assertEquals("n1", api.notes(base, "good", new JSONObject().put("finish", true)).getJSONArray("absent").getString(0));
        assertTrue(new JSONObject(body.get()).getBoolean("finish"));
        assertEquals(501, assertThrows(FlooxApi.HttpStatus.class, () -> api.notes(base, "old", new JSONObject())).status);
    }

    @Test
    public void booksPostsWithTheCompanionToken() throws Exception {
        FlooxApi api = new FlooxApi.Http();
        JSONObject books = api.books(base, "good").getJSONArray("books").getJSONObject(0);
        assertEquals("b1", books.getString("id"));
        assertEquals("/storage/emulated/0/Books/x.epub", books.getString("path"));
        assertEquals(326222, books.getLong("size"));
        assertEquals("Bearer good", auth.get());
        assertEquals(401, assertThrows(FlooxApi.HttpStatus.class, () -> api.books(base, "removed")).status);
    }

    @Test
    public void putBookStreamsExactlySizeBytes() throws Exception {
        FlooxApi api = new FlooxApi.Http();
        byte[] big = new byte[300000]; // larger than the fixed buffer: streamed, not held
        for (int i = 0; i < big.length; i++) big[i] = (byte) i;
        java.io.ByteArrayInputStream in = new java.io.ByteArrayInputStream(big);
        api.putBook(base, "good", "b1", in, 200000); // only the first 200000 bytes
        assertEquals("Bearer good", putAuth);
        assertEquals(200000, putLength);
        assertFalse(chunked); // a fixed length, so the server can size it before reading
        byte[] sent = lastUpload.getBytes(StandardCharsets.ISO_8859_1);
        assertEquals(200000, sent.length);
        assertEquals((byte) 0, sent[0]);
        assertEquals((byte) 199999, sent[199999]);
        assertEquals(404, assertThrows(FlooxApi.HttpStatus.class,
                () -> api.putBook(base, "good", "gone", new java.io.ByteArrayInputStream(new byte[1]), 1)).status);
        assertEquals(409, assertThrows(FlooxApi.HttpStatus.class,
                () -> api.putBook(base, "good", "wrong", new java.io.ByteArrayInputStream(new byte[1]), 1)).status);
        assertEquals(413, assertThrows(FlooxApi.HttpStatus.class,
                () -> api.putBook(base, "good", "toolarge", new java.io.ByteArrayInputStream(new byte[1]), 1)).status);
    }

    @Test
    public void olderServerHasNoBooksListing() throws Exception {
        // Unknown path: the test server answers 404, an older server's answer to the listing.
        assertEquals(404, assertThrows(FlooxApi.HttpStatus.class,
                () -> new FlooxApi.Http().books(base + "/x", "good")).status);
    }

    @Test
    public void statusSendsTheCompanionToken() throws Exception {
        FlooxApi api = new FlooxApi.Http();
        assertEquals(200, api.status(base, "good"));
        assertEquals("Bearer good", auth.get());
        assertEquals(401, api.status(base, "removed"));
    }

    @Test
    public void appCodeIsZeroWhenTheServerDoesNotSay() throws Exception {
        FlooxApi api = new FlooxApi.Http();
        assertEquals(226, api.appCode(base, "good"));
        assertEquals(0, api.appCode(base, "older server"));
        assertThrows(FlooxApi.HttpStatus.class, () -> api.appCode(base, "removed"));
    }

    @Test
    public void downloadsTheApp() throws Exception {
        java.io.File to = java.io.File.createTempFile("app", ".apk");
        try {
            new FlooxApi.Http().download(base + "/companion.apk", to);
            assertEquals("the app", new String(java.nio.file.Files.readAllBytes(to.toPath()), StandardCharsets.UTF_8));
            assertEquals(404, assertThrows(FlooxApi.HttpStatus.class, () -> new FlooxApi.Http().download(base + "/x", to)).status);
        } finally { to.delete(); }
    }
}
