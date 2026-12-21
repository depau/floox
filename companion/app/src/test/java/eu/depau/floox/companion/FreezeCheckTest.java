package eu.depau.floox.companion;

import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

public class FreezeCheckTest {
    private static final String PKG = "eu.depau.floox.companion";

    private static final class Fake implements FreezeCheck.Probe {
        Boolean listed = true;
        Boolean after = false;
        Exception failure;
        LinkageError linkageFailure;
        int writes;

        @Override public Boolean listed(String packageName) { return listed; }

        @Override public void remove(String packageName) throws Exception {
            writes++;
            if (failure != null) throw failure;
            if (linkageFailure != null) throw linkageFailure;
            listed = after;
        }
    }

    @Test public void acceptedRemovalClearsTheWarning() {
        Fake fake = new Fake();
        FreezeCheck check = new FreezeCheck(fake, message -> {});
        assertFalse(check.check(PKG));
        assertFalse(check.check(PKG));
        assertEquals(1, fake.writes);
    }

    @Test public void throwingCallKeepsTheWarningWithoutRetrying() {
        Fake fake = new Fake();
        fake.failure = new SecurityException("denied by service");
        FreezeCheck check = new FreezeCheck(fake, message -> {});
        assertTrue(check.check(PKG));
        assertTrue(check.check(PKG));
        assertEquals(1, fake.writes);
        // A subsequent manual removal still clears the warning.
        fake.listed = false;
        assertFalse(check.check(PKG));
    }

    @Test public void stillListedAfterTheCallKeepsTheWarningWithoutRetrying() {
        Fake fake = new Fake();
        fake.after = true;
        FreezeCheck check = new FreezeCheck(fake, message -> {});
        assertTrue(check.check(PKG));
        assertTrue(check.check(PKG));
        assertEquals(1, fake.writes);
    }

    @Test public void unreadableRecheckKeepsTheWarning() {
        Fake fake = new Fake();
        fake.after = null;
        assertTrue(new FreezeCheck(fake, message -> {}).check(PKG));
    }

    @Test public void missingVendorLinkageKeepsTheWarningWithoutCrashing() {
        Fake fake = new Fake();
        fake.linkageFailure = new NoClassDefFoundError("vendor dependency");
        assertTrue(new FreezeCheck(fake, message -> {}).check(PKG));
    }

    @Test public void unknownOrUnlistedAppDoesNotAttemptRemoval() {
        Fake fake = new Fake();
        FreezeCheck check = new FreezeCheck(fake, message -> {});
        fake.listed = null;
        assertNull(check.check(PKG));
        fake.listed = false;
        assertFalse(check.check(PKG));
        assertEquals(0, fake.writes);
        // The first actual detection, not an earlier unreadable check, triggers removal.
        fake.listed = true;
        assertFalse(check.check(PKG));
        assertEquals(1, fake.writes);
    }
}
