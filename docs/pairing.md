# Pairing

> [!IMPORTANT]
> **Back up your notes before you pair.**
> On the tablet: Notes → ⋮ → Notes Settings → Backup and Restore.

## Notes from another account

BOOX shows only the notes of the account in use. When you pair your first tablet, Floox keeps the
account its notes belong to, so they stay visible. If you then pair a second tablet that has notes
from a different account, BOOX hides them while it is paired; Floox Companion asks before that
happens. Hidden notes are not deleted.

## Keep Floox Companion installed

After pairing it still does two things, every 15 minutes while the tablet is online and awake, and
whenever you open it:

- It sends your place in books that BOOX closed without syncing. That happens when the tablet sleeps
  while a book is open.
- It sends the reading statistics for Library → Statistics. BOOX itself only syncs them with its
  servers in China and has no setting for it elsewhere.

The statistics include what was read on the tablet before pairing. If the tablet later moves to
another Floox user, that user only gets what is read from then on.

BOOX stops an app a few minutes after you leave it, so the app asks you to change one setting. On the
Home screen, open the Apps tab, hold Floox Companion, tap Optimize, and under Others set **Stay active
in the background** to Unlimited. Without it, both only happen when you open the app.

After updating the app from a version without this, open it once.

## Update Floox Companion

When you update Floox and the app changed, the tablet shows a notification, and Floox Companion an
**Update** button. The app downloads the update from your server and Android asks you to confirm it.
Pairing and settings stay. The first time, Android also asks you to allow installs from Floox
Companion, unless you paired over USB. The notification needs Stay active in the background, as above.

Version 1.4.0 and older can't update themselves. On the tablet, open `/companion.apk` on your server in
the browser once and install it over the old one.

If you use [Obtainium](https://obtainium.imranr.dev) on the tablet, it can update the app from GitHub
instead: open this page there and
[add Floox Companion to Obtainium](https://apps.obtainium.imranr.dev/redirect?r=obtainium://app/%7B%22id%22%3A%22eu.depau.floox.companion%22%2C%22url%22%3A%22https%3A%2F%2Fgithub.com%2Fdepau%2Ffloox%22%2C%22author%22%3A%22depau%22%2C%22name%22%3A%22Floox%20Companion%22%2C%22additionalSettings%22%3A%22%7B%5C%22includePrereleases%5C%22%3Afalse%2C%5C%22fallbackToOlderReleases%5C%22%3Atrue%2C%5C%22verifyLatestTag%5C%22%3Afalse%2C%5C%22sortMethodChoice%5C%22%3A%5C%22date%5C%22%2C%5C%22versionDetection%5C%22%3Atrue%2C%5C%22apkFilterRegEx%5C%22%3A%5C%22%5Efloox-companion%5C%5C%5C%5C.apk%24%5C%22%7D%22%7D).
It follows the releases, not the nightly versions.

## Floox Companion says it's frozen

BOOX freezes apps in the background. Tap the snowflake at the top right of the Apps tab on the home
screen and take Floox Companion off the list.
