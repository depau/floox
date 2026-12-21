// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/{EndpointProfile,SafeURL}.java, Apache-2.0.
package eu.depau.floox.companion;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.IOException;
import java.net.URI;
import java.util.Map;

/** Validation of Floox's enrollment reply and the marker entry derived from it. */
public final class EnrollmentProfile {
    private EnrollmentProfile() {}

    /** Cluster entries owned by Floox (and PowerSync before it) carry this id prefix. */
    public static final String OWNED_PREFIX = "powersync_";

    /** Fields that may stay on stock Onyx; every other endpoint must be the enrolled server. */
    static final Map<String, String> STOCK = Map.of(
            "onyxCloudDataHostBaseUrl", "https://en-data.boox.com",
            "onyxLogHostBaseUrl", "https://en-lon.boox.com",
            "shopBookUrl", "https://push.boox.com");

    static final String[] HOSTS = {"onyxHostBaseUrl", "onyxCloudDataHostBaseUrl", "onyxLogHostBaseUrl",
            "onyxContentHostBaseUrl", "onyxSend2BooxHostBaseUrl", "shopBookUrl", "onyxMaterialHostBaseUrl",
            "onyxCouchbaseWSSHost", "onyxMessageReplicator"};
    static final String[] OSS_ENDPOINTS = {"ossNoteEndPoint", "ossDeprecatedEndPoint", "ossAIEndPoint", "ossLogEndpoint", "ossTestEndpoint"};
    static final String[] OSS_BUCKETS = {"ossNoteBucket", "ossDeprecatedBucket", "ossAIBucket", "ossLogBucket", "ossTestBucket"};

    public static boolean owned(String clusterId) {
        return clusterId != null && clusterId.startsWith(OWNED_PREFIX);
    }

    /** Validates the reply of POST /api/v1/boox/enroll against the server it came from. */
    public static JSONObject validate(String base, JSONObject p) throws IOException, JSONException {
        if (p.optInt("version") != 1 || p.toString().length() > 65536) throw new IOException("unsupported server profile");
        String library = p.getString("libraryId");
        if (library.isEmpty() || library.length() > 200) throw new IOException("invalid library id");
        java.util.UUID.fromString(p.getString("deviceId"));
        if (!p.getString("nativeUid").matches("[a-zA-Z0-9_-]{1,80}")) throw new IOException("invalid native library identity");
        JSONObject c = p.getJSONObject("cluster");
        String id = c.getString("clusterId");
        if (!id.matches(OWNED_PREFIX + "[a-z0-9]{8,32}") || !id.equals(c.getString("lang")))
            throw new IOException("invalid cluster identity");
        JSONObject h = c.getJSONObject("clusterHost");
        for (String k : HOSTS) {
            String v = h.getString(k);
            if (!v.equals(STOCK.get(k))) sameOrigin(base, v);
        }
        JSONObject o = c.getJSONObject("ossConfig");
        for (String k : OSS_ENDPOINTS) sameOrigin(base, o.getString(k));
        for (String k : OSS_BUCKETS)
            if (!o.getString(k).matches("[a-z0-9-]{3,63}")) throw new IOException("invalid storage bucket");
        JSONObject a = p.getJSONObject("account");
        if (a.getString("account").length() > 200 || a.getString("code").length() > 128 || a.getString("code").length() < 6
                || p.getString("companionToken").length() < 32)
            throw new IOException("invalid enrollment credentials");
        p.put("serverURL", base);
        return p;
    }

    /** An endpoint must be on the enrolled server's origin; ws(s) maps to http(s). */
    static void sameOrigin(String base, String endpoint) throws IOException {
        try {
            URI b = URI.create(base), u = URI.create(endpoint);
            String scheme = u.getScheme();
            if ("wss".equals(scheme)) scheme = "https";
            else if ("ws".equals(scheme)) scheme = "http";
            if (!b.getScheme().equals(scheme) || !b.getRawAuthority().equals(u.getRawAuthority())
                    || u.getUserInfo() != null || u.getRawQuery() != null || u.getRawFragment() != null)
                throw new IOException("endpoint is outside the enrolled server: " + endpoint);
        } catch (IllegalArgumentException | NullPointerException e) {
            throw new IOException("invalid server endpoint: " + endpoint);
        }
    }

    /** The /sdcard/onyx_test_server entry ksync merges into its cluster list on refresh. */
    public static JSONObject marker(JSONObject profile) throws JSONException {
        JSONObject c = profile.getJSONObject("cluster");
        return new JSONObject().put("serverId", c.getString("clusterId")).put("lang", c.getString("lang"))
                .put("name", c.getString("name")).put("region", c.getString("region"))
                .put("host", c.getJSONObject("clusterHost")).put("ossConfig", c.getJSONObject("ossConfig"));
    }
}
