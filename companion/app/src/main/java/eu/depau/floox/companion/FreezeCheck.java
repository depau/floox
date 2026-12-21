package eu.depau.floox.companion;

import java.lang.reflect.Method;
import java.util.Collection;

/**
 * Detects whether BOOX's app freezer has this app on its auto-freeze list. The
 * BOOX launcher reads the same list through the framework class
 * android.onyx.optimization.EInkHelper#getAutoFreezeApps(). Returns null where
 * the class or method is missing (not a BOOX tablet, or another firmware).
 */
final class FreezeCheck {
    private FreezeCheck() {}

    static Boolean frozen(String packageName) {
        try {
            Method m = Class.forName("android.onyx.optimization.EInkHelper").getMethod("getAutoFreezeApps");
            Object apps = m.invoke(null);
            return apps instanceof Collection<?> c ? c.contains(packageName) : null;
        } catch (ReflectiveOperationException | RuntimeException | LinkageError e) {
            return null;
        }
    }
}
