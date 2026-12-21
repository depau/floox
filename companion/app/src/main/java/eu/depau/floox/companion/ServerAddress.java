// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/SafeURL.java, Apache-2.0.
package eu.depau.floox.companion;

import java.net.URI;
import java.io.IOException;

/** Server address parsing and validation. http:// is accepted with a warning. */
public final class ServerAddress {
    private final boolean insecure;

    private ServerAddress(boolean insecure) { this.insecure = insecure; }

    /** True when the address is plain HTTP: traffic to it is not encrypted. */
    public boolean insecure() { return insecure; }

    /**
     * Parses a server address into an origin (scheme, host, optional port; no path,
     * query, fragment or userinfo). http and https are both accepted, so self-hosted
     * instances can run on a tailnet or LAN address without TLS.
     */
    public static ServerAddress parse(String text) throws IOException {
        String trimmed;
        if (text == null || (trimmed = text.trim()).isEmpty()) throw new IOException("empty server address");
        // Treat a bare host[:port] as https, like a browser address bar.
        if (!trimmed.contains("://")) trimmed = "https://" + trimmed;
        URI u;
        try { u = URI.create(trimmed); } catch (IllegalArgumentException e) { throw new IOException("invalid server address"); }
        String scheme = u.getScheme();
        if (!"https".equals(scheme) && !"http".equals(scheme)) throw new IOException("server address must use http or https");
        if (u.getHost() == null || u.getUserInfo() != null || u.getRawQuery() != null || u.getRawFragment() != null
                || !(u.getPath() == null || u.getPath().isEmpty() || "/".equals(u.getPath()))
                || u.getPort() == 0 || u.getPort() < -1 || u.getPort() > 65535)
            throw new IOException("server address must be a plain origin");
        return new ServerAddress("http".equals(scheme));
    }

    /** The canonical origin string (scheme://authority), after validation. */
    public static String base(String text) throws IOException {
        parse(text); // validation
        String t = text.trim();
        if (!t.contains("://")) t = "https://" + t;
        URI u = URI.create(t);
        return u.getScheme() + "://" + u.getRawAuthority();
    }
}
