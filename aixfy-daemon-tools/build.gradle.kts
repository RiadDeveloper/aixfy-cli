// Aixfy daemon tools: the warm-JVM javac and D8 daemon servers
// (T4/T5). Pure Java, no Kotlin, no engine jars. The tested
// build path is scripts/rebuild-daemon-tools-jar.sh (javac
// --release 11 -> ProGuard -> jarsigner -> smoke); this file
// only documents the project for IDE/Gradle use, mirroring
// aixfy-xtend-compiler/build.gradle.kts, and is intentionally
// NOT the canonical build (Gradle cannot run in the sandbox).
plugins {
    java
}

group = "com.riaddeveloper.aixfy.daemon"
version = "1.0.0"

java {
    sourceCompatibility = JavaVersion.VERSION_11
    targetCompatibility = JavaVersion.VERSION_11
}

repositories {
    mavenCentral()
}

dependencies {
    // D8 only, compile-time: the daemon runs with d8.jar on its
    // classpath from the install tree, never from here.
    compileOnly(files("${rootDir}/../optimizers/r8/d8.jar"))
}
