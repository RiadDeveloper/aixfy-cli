// Jar security (docs/jar-security.md §3): driver-only obfuscation
// needs the ProGuard Gradle plugin. The obfuscateDriverJar task
// below is intentionally NOT wired into the jar task yet: swapping
// the obfuscated driver classes into the jar output cannot be
// verified in the sandbox (Gradle cannot run there), and a wrong
// wiring would break the canonical build. The tested path is
// scripts/rebuild-aixfyxtend-jar.sh; wire this task into jar on a
// machine where Gradle runs, then verify the jar still works end to
// end before relying on it.
//
// SPLIT LAYOUT (2026-12-16): the jar task builds ONLY our driver
// classes (aixfy-xtend-compiler-2.38.0.jar, signed +
// token-gated). The Eclipse engine ships as ONE unsigned merged
// jar (xtend-engine-2.38.0.jar) built by the rebuild script —
// the services concatenation and plugin.properties key union it
// performs are not reproduced here, so Gradle alone does not
// produce a complete install; run the script for the engine.
buildscript {
    repositories {
        mavenCentral()
    }
    dependencies {
        classpath("com.guardsquare:proguard-gradle:7.4.2")
    }
}

plugins {
    kotlin("jvm") version "2.4.21"
    application
}

group = "com.riaddeveloper.aixfy.xtendcompiler"
version = "1.0.0"

repositories {
    mavenCentral()
}

dependencies {
    // Xtend compiler engine (Eclipse, EPL-2.0 — see README.md).
    // The driver in src/main/kotlin drives this engine in-process;
    // the engine itself is Eclipse's code, bundled unmodified.
    implementation("org.eclipse.xtend:org.eclipse.xtend.core:2.38.0")

    // Stdlib for the driver itself.
    implementation("org.jetbrains.kotlin:kotlin-stdlib:2.4.21")
}

application {
    mainClass.set("com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt")
}

// Driver-only jar: our classes, nothing of the engine.
tasks.named<Jar>("jar") {
    archiveBaseName.set("aixfy-xtend-compiler")
    archiveClassifier.set("")
    archiveVersion.set("2.38.0")
    manifest {
        attributes["Main-Class"] = "com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt"
        attributes["AixfyXtend-Version"] = "1.0.0"
        attributes["Xtend-Engine"] = "2.38.0"
    }
}
tasks.named("build") { dependsOn("jar") }

kotlin {
    jvmToolchain(11)
}

// Jar security (docs/jar-security.md §2): the HMAC key material is
// injected at build time as a generated source file (TokenSecret.kt);
// the build fails loudly when the keys are missing, and the
// generated file is gitignored (never committed). The rebuild script
// (scripts/rebuild-aixfyxtend-jar.sh) does the same generation.
val generateTokenSecret by tasks.registering(Exec::class) {
    commandLine("bash", "-c",
        "source \"${rootProject.projectDir}/../scripts/jar-security-keys.sh\" && " +
        "jarsec_generate_token_secret com.riaddeveloper.aixfy.xtendcompiler \"${projectDir}/src/main/kotlin/com/riaddeveloper/aixfy/xtendcompiler/TokenSecret.kt\"")
}
tasks.named("compileKotlin") { dependsOn(generateTokenSecret) }

// Jar security (docs/jar-security.md §3): obfuscate ONLY the driver
// classes. The 42 Eclipse engine jars stay in -libraryjars, never
// in -injars. Produces build/libs/aixfyxtend-driver-obfuscated.jar;
// see the buildscript note above for why it is not yet merged into
// the jar task here.
val driverClassesJar by tasks.registering(Jar::class) {
    archiveBaseName.set("aixfyxtend-driver-classes")
    archiveClassifier.set("")
    archiveVersion.set("")
    from(sourceSets.main.get().output)
}
val obfuscateDriverJar by tasks.registering(proguard.gradle.ProGuardTask::class) {
    dependsOn(driverClassesJar)
    injars(driverClassesJar.get().archiveFile)
    outjars(layout.buildDirectory.file("libs/aixfyxtend-driver-obfuscated.jar"))
    libraryjars(project.configurations.runtimeClasspath.get())
    val javaHome = System.getProperty("java.home")
    val jmodsDir = file("$javaHome/jmods")
    if (jmodsDir.exists()) {
        libraryjars(jmodsDir)
    }
    configuration("proguard-driver.pro")
}
