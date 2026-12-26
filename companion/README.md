# Floox Companion

Android app that pairs a BOOX tablet with a Floox server, replacing PowerSync. It
points the tablet's own sync service (ksync) at Floox and back, as an ordinary app:
no root and no system changes beyond ksync's own settings.

Package `eu.depau.floox.companion`, Android 11 (API 30) and later.

## Build

Needs JDK 17 or later and the Android SDK (platform 35). Point Gradle at the SDK
with `ANDROID_HOME`, or a `local.properties` file (not committed):

```sh
echo "sdk.dir=$HOME/Android/Sdk" > local.properties
./gradlew :app:assembleDebug :app:testDebugUnitTest
```

The APK is `app/build/outputs/apk/debug/app-debug.apk`. `FLOOX_VERSION` and
`FLOOX_VERSION_CODE` set its versionName and versionCode (default `0.1.0` and 1).

## Releases

CI publishes the APK as `floox-companion.apk` on GitHub: every push to `main` replaces the
`nightly` prerelease, and each `vX.Y.Z` tag (on the commit of a nightly that passed CI)
gets its own release. Floox serves the APK publicly at `/companion.apk`: nightly images
fetch the nightly asset, release images fetch their version, and unversioned builds fetch
the latest release. If a nightly or versioned asset is missing (404), Floox falls back to
the latest release. Downloads and fallback decisions are cached for ten minutes.

Published APKs are signed with the release key, which CI takes from the repository secrets
`COMPANION_KEYSTORE` (the keystore, base64), `COMPANION_KEYSTORE_PASSWORD`,
`COMPANION_KEY_ALIAS` and `COMPANION_KEY_PASSWORD`. Without them CI builds a debug-signed
APK and publishes nothing. Locally, `COMPANION_KEYSTORE_FILE` (a path) and the same three
passwords sign `./gradlew :app:assembleRelease`; without them it builds unsigned.

## Install and pair over ADB

```sh
adb install -r app/build/outputs/apk/debug/app-debug.apk
adb shell pm enable eu.depau.floox.companion   # BOOX may freeze new apps on install
adb shell appops set --uid eu.depau.floox.companion MANAGE_EXTERNAL_STORAGE allow
adb shell appops set --uid eu.depau.floox.companion REQUEST_INSTALL_PACKAGES allow   # its own updates
adb shell am start -n eu.depau.floox.companion/.AdbPair --es server https://floox.example --es code ABCD2345
```

Started through `.AdbPair`, the app pairs straight away without showing the code. If a
BOOX account is signed in, it first asks to confirm leaving the BOOX cloud. On a tablet that is
paired with another Floox server or user, it asks before replacing that pairing. `.AdbPair` is
an activity alias that needs `android.permission.DUMP`: the ADB shell holds it and other
apps can't get it, so no other app can start a pairing this way.

To only fill in the form, start `.MainActivity` with the same extras, or open a link:
`flooxcompanion://pair?server=https%3A%2F%2Ffloox.example&code=ABCD2345`. Pairing then
starts when you confirm on the tablet.

Take the app off BOOX's freeze list: on the Home screen open the Apps tab, tap the
snowflake icon at the top right, and remove Floox Companion. The app shows a warning
while it is on the list.

## Notes of another account

BOOX shows only the notes of the account in use. When the tablet's notes belong to another
account than the Floox user's, the app asks before pairing:

- **Move notes** gives them to the Floox account and shows the upload on the status page.
  Nothing is deleted, but the old account no longer has them on this tablet. Unpairing gives
  them back.
- **Keep them hidden** leaves them as they are. "Move notes" on the status page moves them later.

Notes that were deleted in Floox can't be moved, since syncing would delete them on the tablet
too. Servers and BOOX firmware that don't support moving only offer to hide the notes.

## Books only on this tablet

A tablet that synced its books with another server before, such as Alexandria or the Onyx
cloud, thinks they are uploaded and never sends the files again, not even with "Upload source
file". When Floox lacks files this tablet has, the status page says how many and offers
**Upload books**. Keep the app open meanwhile. Stopping is fine: the next upload sends only
what is still missing.

## Reading positions and statistics

While the tablet is paired, `ReadingJob` runs every 15 minutes with a network connection, and once
whenever the app is opened. It makes no request when BOOX's reading log has no new rows.

- **Positions.** BOOX compares the page at closing with the page when the book last came to the front,
  so what was read before the tablet slept is not synced. Its library sync then sends the new reading
  time with the old position. For each book whose position differs from Floox's, and which this
  tablet's log shows was read here last, the app calls the reader's own `IReaderSyncService.syncDocument`.
- **Statistics.** BOOX pushes them only to a server whose region is China, which would also switch
  translation, handwriting and speech to Chinese services. The app reads the log through BOOX's content
  provider and sends the opened, page, annotation, closed and finished rows. The server stores each once.

BOOX stops an app five minutes after the user leaves it, which also cancels its jobs. The status page
asks to set "Stay active in the background" to Unlimited while that limit is on. Apps can't change it.

Both need BOOX's log: Library → ⋮ → Library Settings → Enable Reading Statistics, on by default.

## Updates

The device status reply of a Floox server says which versionCode the tablet's app needs: that of the
last commit that changed the app (`companion` in `.github/scripts/version.sh`), so servers without a
change to it don't ask for an update. The app checks when it is opened and once a day in the
background, where it also posts one notification per version. **Update** downloads `/companion.apk` from
the server and hands it to Android's installer. The user confirms each update, and Android refuses an
APK with another signature.

## Unpairing

Unpairing returns the tablet to the BOOX server it used before pairing. It removes Floox's
server entry and any other entry pointing at the same Floox server, such as one left by an
earlier PowerSync pairing. Entries for other servers, PowerSync ones included, stay.

## Saved state

The pairing state is encrypted with a key held in the Android Keystore. If that key is
lost, the app forgets its saved state. It can still unpair, using what the tablet itself
shows as selected.
