plugins { id("com.android.application") }

android {
    namespace = "eu.depau.floox.companion"
    compileSdk = 35

    defaultConfig {
        applicationId = "eu.depau.floox.companion"
        minSdk = 30
        targetSdk = 35
        versionCode = 1
        versionName = "0.1.0"
    }

    // Debug signing only, as decided 2026-12-21: the release keystore lives
    // outside the repository and is configured by the owner when needed.
    buildTypes {
        getByName("debug") { }
        getByName("release") { isMinifyEnabled = false }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}

dependencies {
    // No third-party dependencies: org.json is part of the Android platform and
    // junit is only a test dependency (mirrors the PowerSync client build).
    testImplementation("junit:junit:4.13.2")
    testImplementation("org.json:json:20240303")
}
