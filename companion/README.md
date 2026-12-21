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
adb shell am start -n eu.depau.floox.companion/.MainActivity --es server https://floox.example --es code ABCD2345
```

A link works too: `flooxcompanion://pair?server=https%3A%2F%2Ffloox.example&code=ABCD2345`.
Both only fill in the form; pairing starts when you confirm on the tablet.

Exempt the app in the BOOX launcher's Freeze settings; the app shows a warning while
it is on the freeze list.
