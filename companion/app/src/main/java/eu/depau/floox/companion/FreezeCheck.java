package eu.depau.floox.companion;

import java.lang.reflect.Method;
import java.util.Collection;
import java.util.List;

/**
 * BOOX's app freezer, through the framework class the BOOX launcher uses. New
 * apps go on its auto-freeze list.
 */
final class FreezeCheck {
    private static final String HELPER = "android.onyx.optimization.EInkHelper";

    private FreezeCheck() {}

    /**
     * Takes this app off the list. Android hides that call from apps, so the USB
     * setup runs this as the ADB shell, with app_process and the APK as class path.
     */
    public static void main(String[] args) throws InterruptedException {
        String app = FreezeCheck.class.getPackage().getName();
        try {
            Class.forName(HELPER).getMethod("applyAppFreezeConfigsToService", List.class)
                    .invoke(null, List.of("{\"autoFreeze\":false,\"pkg\":\"" + app + "\"}"));
        } catch (ReflectiveOperationException | LinkageError e) {
            System.err.println(e);
        }
        // The service applies the change after the call returns.
        for (int i = 0; i < 10 && Boolean.TRUE.equals(frozen(app)); i++) Thread.sleep(200);
        System.out.println(Boolean.FALSE.equals(frozen(app)) ? "unfrozen" : "still listed");
    }

    /**
     * Whether the app is on the list; null where the class or method is missing
     * (not a BOOX tablet, or another firmware).
     */
    static Boolean frozen(String packageName) {
        try {
            Method m = Class.forName(HELPER).getMethod("getAutoFreezeApps");
            Object apps = m.invoke(null);
            return apps instanceof Collection<?> c ? c.contains(packageName) : null;
        } catch (ReflectiveOperationException | RuntimeException | LinkageError e) {
            return null;
        }
    }
}
