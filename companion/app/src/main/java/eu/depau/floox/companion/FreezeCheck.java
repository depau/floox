package eu.depau.floox.companion;

import android.util.Log;

import java.lang.reflect.Method;
import java.util.Collection;
import java.util.List;
import java.util.function.Consumer;

/** Best-effort BOOX auto-freeze removal, verified by reading the list again. */
final class FreezeCheck {
    interface Probe {
        Boolean listed(String packageName) throws Exception;
        void remove(String packageName) throws Exception;
    }

    private static final FreezeCheck SYSTEM = new FreezeCheck(new Probe() {
        @Override public Boolean listed(String packageName) throws Exception {
            Method method = Class.forName("android.onyx.optimization.EInkHelper")
                    .getMethod("getAutoFreezeApps");
            Object apps = method.invoke(null);
            return apps instanceof Collection<?> c ? c.contains(packageName) : null;
        }

        @Override public void remove(String packageName) throws Exception {
            Method method = Class.forName("android.onyx.optimization.EInkHelper")
                    .getMethod("applyAppFreezeConfigsToService", List.class);
            // Launcher's unfreeze message: a list of JSON strings, not package names.
            // Android package names cannot contain quotes or backslashes.
            method.invoke(null, List.of("{\"autoFreeze\":false,\"pkg\":\"" + packageName + "\"}"));
        }
    }, message -> Log.i("FlooxCompanion", message));

    private final Probe probe;
    private final Consumer<String> log;
    private boolean attempted;

    FreezeCheck(Probe probe, Consumer<String> log) {
        this.probe = probe;
        this.log = log;
    }

    /** Null means unknown. A failed removal retains the existing frozen warning. */
    static Boolean frozen(String packageName) {
        return SYSTEM.check(packageName);
    }

    // Serialized with other native work by MainActivity's process-wide worker.
    Boolean check(String packageName) {
        Boolean listed = null;
        try {
            listed = probe.listed(packageName);
            if (!Boolean.TRUE.equals(listed) || attempted) return listed;
            attempted = true; // One vendor write attempt per process, including rejected calls.
            probe.remove(packageName);
            Boolean after = probe.listed(packageName);
            if (Boolean.FALSE.equals(after)) {
                log.accept("BOOX auto-freeze removal verified");
                return false;
            }
            log.accept("BOOX auto-freeze removal not verified; showing manual instructions");
            return true;
        } catch (Exception | LinkageError e) {
            // Log only the failure type, never vendor exception messages or account data.
            log.accept("BOOX auto-freeze check failed: " + e.getClass().getSimpleName());
            return listed;
        }
    }
}
