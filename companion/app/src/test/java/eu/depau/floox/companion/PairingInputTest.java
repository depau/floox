package eu.depau.floox.companion;

import org.json.JSONObject;
import org.junit.Test;

import java.io.IOException;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertThrows;
import static org.junit.Assert.assertTrue;

public class PairingInputTest {
    @Test
    public void deepLinkIsParsedAndNormalised() throws Exception {
        PairingRequest r = PairingRequest.fromUri("flooxcompanion://pair?server=http%3A%2F%2Ffloox.test%3A18080%2F&code=abcd2345");
        assertEquals("http://floox.test:18080", r.server);
        assertEquals("ABCD2345", r.code);
        assertTrue(r.insecure);
        PairingRequest https = PairingRequest.fromUri("flooxcompanion://pair?code=WXYZ7892&server=https://floox.example");
        assertEquals("https://floox.example", https.server);
        assertFalse(https.insecure);
    }

    @Test
    public void badLinksAreRefused() {
        for (String link : new String[]{
                "https://pair?server=https://x&code=ABCD2345",            // wrong scheme
                "flooxcompanion://other?server=https://x&code=ABCD2345",  // wrong host
                "flooxcompanion://pair?server=https://x",                 // no code
                "flooxcompanion://pair?code=ABCD2345",                    // no server
                "flooxcompanion://pair?server=https://x&code=ABCD2345&code=WXYZ7892", // duplicate
                "flooxcompanion://pair?server=https://x&code=ABCD1234",   // 1 is not in the alphabet
                "flooxcompanion://pair?server=ftp://x&code=ABCD2345",
                "flooxcompanion://pair?server=https://x/path&code=ABCD2345",
                "flooxcompanion://pair?server=https://u:p@x&code=ABCD2345",
        }) assertThrows(link, IOException.class, () -> PairingRequest.fromUri(link));
    }

    @Test
    public void extrasAreValidatedLikeLinks() throws Exception {
        assertEquals("https://floox.example:8443", PairingRequest.of(" floox.example:8443 ", " abcd2345 ").server);
        assertThrows(IOException.class, () -> PairingRequest.of(null, "ABCD2345"));
        assertThrows(IOException.class, () -> PairingRequest.of("https://x", "ABC"));
    }

    @Test
    public void onlyTheAdbAliasWithExtrasIsAutomatic() throws Exception {
        String main = "eu.depau.floox.companion.MainActivity", link = "flooxcompanion://pair?server=https://x&code=ABCD2345";
        PairingRequest adb = PairingRequest.fromLaunch(PairingRequest.ADB_ALIAS, null, "floox.example", "abcd2345");
        assertTrue(adb.isAutomatic());
        assertEquals("https://floox.example", adb.server);
        assertEquals("ABCD2345", adb.code);
        // The same extras sent to the exported activity, a link (even through the alias) and the launcher never are.
        assertFalse(PairingRequest.fromLaunch(main, null, "floox.example", "ABCD2345").isAutomatic());
        assertFalse(PairingRequest.fromLaunch(null, null, "floox.example", "ABCD2345").isAutomatic());
        assertFalse(PairingRequest.fromLaunch(main, link, null, null).isAutomatic());
        assertFalse(PairingRequest.fromLaunch(PairingRequest.ADB_ALIAS, link, "floox.example", "ABCD2345").isAutomatic());
        assertFalse(PairingRequest.of("floox.example", "ABCD2345").isAutomatic());
        assertNull(PairingRequest.fromLaunch(main, null, null, null));
        assertNull(PairingRequest.fromLaunch(PairingRequest.ADB_ALIAS, null, null, null));
        // Invalid extras through the alias are refused, never paired.
        assertThrows(IOException.class, () -> PairingRequest.fromLaunch(PairingRequest.ADB_ALIAS, null, "floox.example", null));
        assertThrows(IOException.class, () -> PairingRequest.fromLaunch(PairingRequest.ADB_ALIAS, null, "ftp://x", "ABCD2345"));
    }

    @Test
    public void flooxEnrollmentReplyValidates() throws Exception {
        JSONObject p = EnrollmentProfile.validate("http://floox.test:8080", new JSONObject(Fixtures.text("enroll-reply.json")));
        assertEquals("http://floox.test:8080", p.getString("serverURL"));
        JSONObject marker = EnrollmentProfile.marker(p);
        assertEquals("powersync_0123456789abcdef", marker.getString("serverId"));
        assertEquals(marker.getString("serverId"), marker.getString("lang"));
    }

    @Test
    public void endpointsOutsideTheServerAreRefused() throws Exception {
        JSONObject p = new JSONObject(Fixtures.text("enroll-reply.json"));
        // Same host over another scheme or port, or a foreign host, is not the enrolled server.
        assertThrows(IOException.class, () -> EnrollmentProfile.validate("https://floox.test:8080", new JSONObject(p.toString())));
        JSONObject foreign = new JSONObject(p.toString());
        foreign.getJSONObject("cluster").getJSONObject("ossConfig").put("ossNoteEndPoint", "http://evil.test:8080");
        assertThrows(IOException.class, () -> EnrollmentProfile.validate("http://floox.test:8080", foreign));
        JSONObject badId = new JSONObject(p.toString());
        badId.getJSONObject("cluster").put("clusterId", "en");
        assertThrows(IOException.class, () -> EnrollmentProfile.validate("http://floox.test:8080", badId));
    }
}
