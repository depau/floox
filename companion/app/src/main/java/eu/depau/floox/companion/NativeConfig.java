// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/NativeConfig.java, Apache-2.0.
package eu.depau.floox.companion;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.util.ArrayList;
import java.util.Iterator;
import java.util.TreeMap;

/** Parsing and canonical form of the two ksync system-config blobs. */
public final class NativeConfig {
    private NativeConfig() {}

    /** Order-independent textual form, used for read-back comparison after writes. */
    public static String canonical(Object v) throws JSONException {
        if (v instanceof JSONObject o) {
            TreeMap<String, String> keys = new TreeMap<>();
            Iterator<String> i = o.keys();
            while (i.hasNext()) { String k = i.next(); keys.put(k, canonical(o.get(k))); }
            return keys.toString();
        }
        if (v instanceof JSONArray a) {
            ArrayList<String> r = new ArrayList<>();
            for (int i = 0; i < a.length(); i++) r.add(canonical(a.get(i)));
            return r.toString();
        }
        return new JSONArray().put(v).toString();
    }

    /** Parses a raw config value; an empty ONYX_SYSTEM_CONFIG_KEY is a factory-fresh tablet. */
    public static JSONObject parse(String key, String raw) throws JSONException {
        if ("ONYX_SYSTEM_CONFIG_KEY".equals(key) && raw.isEmpty())
            return new JSONObject().put("configMap", new JSONObject());
        JSONObject config = new JSONObject(raw);
        if ("ONYX_SYSTEM_CONFIG_KEY".equals(key) && !config.has("configMap"))
            config.put("configMap", new JSONObject());
        return config;
    }

    /** Reads a sync flag from configMap; absent flags count as off, anything else is invalid. */
    public static String flag(JSONObject map, String key) throws JSONException {
        if (!map.has(key)) return "false";
        Object value = map.get(key);
        if (!(value instanceof String) || !(value.equals("true") || value.equals("false")))
            throw new JSONException("Invalid native sync flag");
        return (String) value;
    }
}
