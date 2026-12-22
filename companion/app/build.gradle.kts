plugins { id("com.android.application") }

android {
    namespace = "eu.depau.floox.companion"
    compileSdk = 35
    sourceSets["main"].assets.srcDir("../font-licenses")

    defaultConfig {
        applicationId = "eu.depau.floox.companion"
        minSdk = 30
        targetSdk = 35
        // Set by CI from .github/scripts/version.sh.
        versionCode = System.getenv("FLOOX_VERSION_CODE")?.toInt() ?: 1
        versionName = System.getenv("FLOOX_VERSION") ?: "0.1.0"
    }

    // The release key lives outside the repository: CI decodes it from its secrets. Without
    // COMPANION_KEYSTORE_FILE the release APK is left unsigned.
    signingConfigs {
        System.getenv("COMPANION_KEYSTORE_FILE")?.let { store ->
            create("release") {
                storeFile = file(store)
                storePassword = System.getenv("COMPANION_KEYSTORE_PASSWORD")
                keyAlias = System.getenv("COMPANION_KEY_ALIAS")
                keyPassword = System.getenv("COMPANION_KEY_PASSWORD")
            }
        }
    }

    buildTypes {
        getByName("release") {
            isMinifyEnabled = false
            signingConfig = signingConfigs.findByName("release")
        }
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
