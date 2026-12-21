// Derived from Aragonite PowerSync client/src/main/java/dev/aragonite/powersync/client/NativeBridge.java (hex reply decoding), Apache-2.0.
package eu.depau.floox.companion;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Decodes the textual hex dump printed by /system/bin/service call into the raw
 * reply parcel bytes. The dump shows little-endian words, up to four per line.
 */
public final class ServiceCallHex {
    private ServiceCallHex() {}

    private static final Pattern LINES =
            Pattern.compile("(?m)^\\s*0x[0-9a-fA-F]+:\\s*((?:[0-9a-fA-F]{8}(?:\\s+|$)){1,4})");
    private static final Pattern PARCEL =
            Pattern.compile("Parcel\\(\\s*((?:[0-9a-fA-F]{8}\\s+)+)");

    public static byte[] decode(String raw) throws IOException {
        ByteArrayOutputStream decoded = new ByteArrayOutputStream();
        Matcher m = LINES.matcher(raw);
        while (m.find())
            for (String w : m.group(1).trim().split("\\s+"))
                decoded.write(word(w));
        if (decoded.size() == 0) {
            m = PARCEL.matcher(raw);
            if (m.find())
                for (String w : m.group(1).trim().split("\\s+"))
                    decoded.write(word(w));
        }
        return decoded.toByteArray();
    }

    private static byte[] word(String hex) throws IOException {
        long value;
        try { value = Long.parseLong(hex, 16); } catch (NumberFormatException e) {
            throw new IOException("malformed service reply");
        }
        if (value < 0 || value > 0xFFFFFFFFL) throw new IOException("malformed service reply");
        return ByteBuffer.allocate(4).order(ByteOrder.LITTLE_ENDIAN).putInt((int) value).array();
    }

    /**
     * Extracts the UTF-16LE string payload of a service call reply at the given byte
     * offset of its (length, bytes) pair; offsets 0 and 4 are the exception code and
     * string length of a raw reply.
     */
    public static String stringAt(byte[] reply, int stringOffset) throws IOException {
        if (stringOffset < 0 || stringOffset + 8 > reply.length) throw new IOException("short reply");
        int n = ByteBuffer.wrap(reply).order(ByteOrder.LITTLE_ENDIAN).getInt(stringOffset + 4);
        if (n < 0 || n > 524288 || stringOffset + 8L + n * 2L > reply.length)
            throw new IOException("malformed string length");
        return new String(reply, stringOffset + 8, n * 2, java.nio.charset.StandardCharsets.UTF_16LE);
    }

    /** The int at a byte offset of a raw reply, little-endian. */
    public static int intAt(byte[] reply, int offset) {
        return ByteBuffer.wrap(reply).order(ByteOrder.LITTLE_ENDIAN).getInt(offset);
    }
}
