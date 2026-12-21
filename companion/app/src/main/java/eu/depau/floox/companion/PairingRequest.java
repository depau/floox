package eu.depau.floox.companion;

import java.io.IOException;
import java.net.URI;
import java.net.URLDecoder;
import java.nio.charset.StandardCharsets;
import java.util.HashMap;
import java.util.Map;

/**
 * A validated server address and pairing code, from a
 * flooxcompanion://pair?server=&lt;url&gt;&amp;code=&lt;code&gt; link or from
 * the "server" and "code" extras of an am start intent.
 */
public final class PairingRequest {
    public static final String SCHEME = "flooxcompanion", HOST = "pair";
    public static final String EXTRA_SERVER = "server", EXTRA_CODE = "code";
    /**
     * The ADB-only entry point: an exported activity-alias guarded by
     * android.permission.DUMP, which the shell user holds and ordinary apps cannot get.
     */
    public static final String ADB_ALIAS = "eu.depau.floox.companion.AdbPair";
    /** Floox's enrollment code alphabet (internal/device/enroll.go). */
    static final String ALPHABET = "23456789ABCDEFGHJKMNPQRSTUVWXYZ";
    static final int CODE_LENGTH = 8;

    public final String server, code;
    public final boolean insecure;
    private final boolean automatic;

    private PairingRequest(String server, String code, boolean insecure, boolean automatic) {
        this.server = server;
        this.code = code;
        this.insecure = insecure;
        this.automatic = automatic;
    }

    public static PairingRequest of(String server, String code) throws IOException {
        ServerAddress address = ServerAddress.parse(server);
        return new PairingRequest(ServerAddress.base(server), normalizeCode(code), address.insecure(), false);
    }

    /**
     * True only for a launch through {@link #ADB_ALIAS} carrying valid server and code
     * extras: pairing then starts without showing or confirming the code.
     */
    public boolean isAutomatic() { return automatic; }

    /**
     * The request an activity launch carries, or null when it has no link and no extras.
     * {@code component} is the launched component's class name: only {@link #ADB_ALIAS}
     * with extras (and no link) is automatic; links and every other launch only fill the form.
     */
    public static PairingRequest fromLaunch(String component, String link, String server, String code) throws IOException {
        if (link != null) return fromUri(link);
        if (server == null && code == null) return null;
        PairingRequest r = of(server, code);
        return ADB_ALIAS.equals(component) ? new PairingRequest(r.server, r.code, r.insecure, true) : r;
    }

    public static String normalizeCode(String code) throws IOException {
        if (code == null) throw new IOException("pairing code missing");
        String c = code.trim().toUpperCase(java.util.Locale.ROOT);
        if (c.length() != CODE_LENGTH) throw new IOException("pairing code must be 8 characters");
        for (int i = 0; i < c.length(); i++)
            if (ALPHABET.indexOf(c.charAt(i)) < 0) throw new IOException("pairing code contains an invalid character");
        return c;
    }

    /** Parses a pairing link; anything but flooxcompanion://pair with both parameters is refused. */
    public static PairingRequest fromUri(String link) throws IOException {
        URI u;
        try { u = URI.create(link); } catch (IllegalArgumentException e) { throw new IOException("invalid pairing link"); }
        if (!SCHEME.equals(u.getScheme()) || !HOST.equals(u.getHost())
                || !(u.getRawPath() == null || u.getRawPath().isEmpty() || "/".equals(u.getRawPath())))
            throw new IOException("not a pairing link");
        Map<String, String> query = new HashMap<>();
        String raw = u.getRawQuery();
        if (raw != null) {
            for (String pair : raw.split("&")) {
                if (pair.isEmpty()) continue;
                int eq = pair.indexOf('=');
                String k = decode(eq < 0 ? pair : pair.substring(0, eq));
                String v = eq < 0 ? "" : decode(pair.substring(eq + 1));
                if (query.put(k, v) != null) throw new IOException("duplicate pairing link parameter " + k);
            }
        }
        return of(query.get(EXTRA_SERVER), query.get(EXTRA_CODE));
    }

    private static String decode(String s) throws IOException {
        try { return URLDecoder.decode(s, StandardCharsets.UTF_8.name()); } // the Charset overload needs API 33
        catch (IllegalArgumentException e) { throw new IOException("invalid pairing link encoding"); }
    }
}
