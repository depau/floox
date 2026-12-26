package eu.depau.floox.companion;

import org.json.JSONException;
import org.json.JSONObject;

import java.lang.reflect.Method;
import java.util.Collection;
import java.util.List;

/**
 * BOOX's app freezer, through the framework class the BOOX launcher uses. New
 * apps go on its auto-freeze list, and are stopped five minutes after the user
 * leaves them ("Stay active in the background" in the app's Optimize settings),
 * which also cancels their background jobs.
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
     * Whether BOOX stops the app some time after the user leaves it; null where unknown, as for
     * {@link #frozen}.
     */
    static Boolean stopped(String packageName) {
        try {
            Object configs = Class.forName(HELPER).getMethod("getAppConfigFromService", List.class).invoke(null, List.of(packageName));
            JSONObject config = new JSONObject((String) ((List<?>) configs).get(0));
            // Milliseconds the app may run after the user left it, -1 for Unlimited.
            return config.getJSONObject("extraConfig").getLong("fullPMAccessTimeout") >= 0;
        } catch (ReflectiveOperationException | RuntimeException | LinkageError | JSONException e) {
            return null;
        }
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
