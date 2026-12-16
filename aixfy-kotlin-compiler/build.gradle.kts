// Jar security (docs/jar-security.md §3): driver-only obfuscation
// needs the ProGuard Gradle plugin. The obfuscateDriverJar task
// below is intentionally NOT wired into the jar task yet: swapping
// the obfuscated driver classes into the jar output cannot be
// verified in the sandbox (Gradle cannot run there), and a wrong
// wiring would break the canonical build. The tested path is
// scripts/rebuild-aixfyc-jar.sh; wire this task into jar on a
// machine where Gradle runs, then verify the jar still works end to
// end before relying on it.
//
// SPLIT LAYOUT (2026-12-16): the jar task builds ONLY our driver
// classes (kotlin-compiler-2.4.21.jar, signed + token-gated); the
// JetBrains engine jars are copied UNSIGNED, byte-identical to
// upstream, into compilers/kotlin-compiler/engine/ by the
// copyEngineJars task. Signing the old fat jar made the JVM verify
// a SHA-256 digest on every engine class load; the Go side
// hash-verifies the engine jars against the signed tools manifest
// instead (docs/jar-security.md).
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

group = "com.riaddeveloper.aixfy.kotlincompiler"
version = "1.0.0"

repositories {
    mavenCentral()
}

dependencies {
    // Kotlin compiler engine and annotation processing (Kapt)
    implementation("org.jetbrains.kotlin:kotlin-compiler-embeddable:2.4.21")
    implementation("org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:2.4.21")

    // Stdlib and reflection
    implementation("org.jetbrains.kotlin:kotlin-stdlib:2.4.21")
    implementation("org.jetbrains.kotlin:kotlin-reflect:2.4.21")

    // Compiler support libraries (Trove4j, Annotations)
    implementation("org.jetbrains.intellij.deps:trove4j:1.0.20200330")
    implementation("org.jetbrains:annotations:13.0")
}

application {
    mainClass.set("com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt")
}

// Driver-only jar: our classes, nothing of the engine. The
// engine jars ride the runtime classpath (copyEngineJars below
// installs them beside the driver).
tasks.named<Jar>("jar") {
    archiveBaseName.set("kotlin-compiler")
    archiveClassifier.set("")
    archiveVersion.set("2.4.21")
    manifest {
        attributes["Main-Class"] = "com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt"
        attributes["AixfyC-Version"] = "1.0.0"
        attributes["Kotlin-Engine"] = "2.4.21"
    }
}
tasks.named("build") { dependsOn("jar") }

// Copy the nine upstream engine jars, unsigned and unmodified,
// into compilers/kotlin-compiler/engine/ in the old shadow-merge
// order the Go classpath uses (LibService.KotlinEngineJarNames).
val engineJarNames = listOf(
    "kotlin-compiler-embeddable-2.4.21.jar",
    "kotlin-annotation-processing-embeddable-2.4.21.jar",
    "kotlin-stdlib-2.4.21.jar",
    "kotlin-reflect-2.4.21.jar",
    "kotlin-daemon-embeddable-2.4.21.jar",
    "kotlin-script-runtime-2.4.21.jar",
    "kotlinx-coroutines-core-jvm-1.8.0.jar",
    "trove4j-1.0.20200330.jar",
    "annotations-13.0.jar",
)
val copyEngineJars by tasks.registering(Copy::class) {
    from(project.configurations.runtimeClasspath.get().files.filter { it.name in engineJarNames })
    into(rootProject.projectDir.resolve("../compilers/kotlin-compiler/engine"))
}

kotlin {
    jvmToolchain(11)
}

// Jar security (docs/jar-security.md §2): the HMAC key material is
// injected at build time as a generated source file (TokenSecret.kt);
// the build fails loudly when the keys are missing, and the
// generated file is gitignored (never committed). The rebuild script
// (scripts/rebuild-aixfyc-jar.sh) does the same generation.
val generateTokenSecret by tasks.registering(Exec::class) {
    commandLine("bash", "-c",
        "source \"${rootProject.projectDir}/../scripts/jar-security-keys.sh\" && " +
        "jarsec_generate_token_secret com.riaddeveloper.aixfy.kotlincompiler \"${projectDir}/src/main/kotlin/com/riaddeveloper/aixfy/kotlincompiler/TokenSecret.kt\"")
}
tasks.named("compileKotlin") { dependsOn(generateTokenSecret) }

// Jar security (docs/jar-security.md §3): obfuscate ONLY the driver
// classes. The Kotlin compiler engine jars stay in -libraryjars,
// never in -injars. Produces
// build/libs/aixfyc-driver-obfuscated.jar; see the buildscript note
// above for why it is not yet merged into the jar task here.
val driverClassesJar by tasks.registering(Jar::class) {
    archiveBaseName.set("aixfyc-driver-classes")
    archiveClassifier.set("")
    archiveVersion.set("")
    from(sourceSets.main.get().output)
}
val obfuscateDriverJar by tasks.registering(proguard.gradle.ProGuardTask::class) {
    dependsOn(driverClassesJar)
    injars(driverClassesJar.get().archiveFile)
    outjars(layout.buildDirectory.file("libs/aixfyc-driver-obfuscated.jar"))
    libraryjars(project.configurations.runtimeClasspath.get())
    val javaHome = System.getProperty("java.home")
    val jmodsDir = file("$javaHome/jmods")
    if (jmodsDir.exists()) {
        libraryjars(jmodsDir)
    }
    configuration("proguard-driver.pro")
}
