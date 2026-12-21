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

The APK is `app/build/outputs/apk/debug/app-debug.apk`. Builds are signed with the
debug key for now.

## Install and pair over ADB

```sh
adb install -r app/build/outputs/apk/debug/app-debug.apk
adb shell pm enable eu.depau.floox.companion   # BOOX may freeze new apps on install
adb shell appops set --uid eu.depau.floox.companion MANAGE_EXTERNAL_STORAGE allow
adb shell am start -n eu.depau.floox.companion/.AdbPair --es server https://floox.example --es code ABCD2345
```

Started through `.AdbPair`, the app pairs straight away without showing the code. If a
BOOX account is signed in, it first asks to confirm leaving the BOOX cloud. `.AdbPair` is
an activity alias that needs `android.permission.DUMP`: the ADB shell holds it and other
apps can't get it, so no other app can start a pairing this way.

To only fill in the form, start `.MainActivity` with the same extras, or open a link:
`flooxcompanion://pair?server=https%3A%2F%2Ffloox.example&code=ABCD2345`. Pairing then
starts when you confirm on the tablet.

Take the app off BOOX's freeze list: on the Home screen open the Apps tab, tap the
snowflake icon at the top right, and remove Floox Companion. The app shows a warning
while it is on the list.

## Unpairing

Unpairing returns the tablet to the BOOX server it used before pairing. It removes Floox's
server entry and any other entry pointing at the same Floox server, such as one left by an
earlier PowerSync pairing. Entries for other servers, PowerSync ones included, stay.

## Saved state

The pairing state is encrypted with a key held in the Android Keystore. If that key is
lost, the app forgets its saved state. It can still unpair, using what the tablet itself
shows as selected.
