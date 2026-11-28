import com.github.jengelman.gradle.plugins.shadow.tasks.ShadowJar
import java.net.URL

// Jar security (docs/jar-security.md §3): driver-only obfuscation
// needs the ProGuard Gradle plugin. The obfuscateDriverJar task
// below is intentionally NOT wired into shadowJar yet: swapping the
// obfuscated driver classes into the shadow output needs
// exclude/merge-back wiring that cannot be verified in the sandbox
// (Gradle cannot run there), and a wrong wiring would break the
// canonical build. The tested path is
// scripts/rebuild-gradle-launcher-jar.sh; wire this task into
// shadowJar on a machine where Gradle runs, then verify the jar
// still works end to end before relying on it.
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
    id("com.github.johnrengelman.shadow") version "8.1.1"
    application
}

group = "com.riaddeveloper.aixfy.gradlepackage"
version = "1.0.0"

repositories {
    mavenCentral()
    maven {
        url = uri("https://repo.gradle.org/gradle/libs-releases")
    }
}

dependencies {
    implementation("org.gradle:gradle-tooling-api:9.9.3")
    implementation("org.slf4j:slf4j-simple:1.7.36")
    implementation("org.jetbrains.kotlin:kotlin-stdlib:2.4.21")
}

application {
    mainClass.set("com.riaddeveloper.aixfy.gradlepackage.MainKt")
}

val downloadGradleZip by tasks.creating {
    val destFile = file("src/main/resources/gradle-9.9.3-bin.zip")
    inputs.property("url", "https://services.gradle.org/distributions/gradle-9.9.3-bin.zip")
    outputs.file(destFile)
    doLast {
        if (!destFile.exists()) {
            destFile.parentFile.mkdirs()
            println("Downloading Gradle 9.9.3 zip for bundling...")
            URL("https://services.gradle.org/distributions/gradle-9.9.3-bin.zip").openStream().use { input ->
                destFile.outputStream().use { output ->
                    input.copyTo(output)
                }
            }
            println("Gradle 9.9.3 zip downloaded successfully.")
        }
    }
}

tasks.processResources {
    dependsOn(downloadGradleZip)
}

tasks.named<ShadowJar>("shadowJar") {
    configurations = listOf(project.configurations.runtimeClasspath.get())
    archiveBaseName.set("aixfy-gradle-9.9.3")
    archiveClassifier.set("")
    archiveVersion.set("")
    
    // Output directly to the Go CLI tools directory
    destinationDirectory.set(file("../tools"))
    
    manifest {
        attributes["Main-Class"] = "com.riaddeveloper.aixfy.gradlepackage.MainKt"
    }
}

tasks.named("jar") { enabled = false }
tasks.named("build") { dependsOn("shadowJar") }

kotlin {
    jvmToolchain(11)
}

// Jar security (docs/jar-security.md §2): the HMAC key material is
// injected at build time as a generated source file (TokenSecret.kt);
// the build fails loudly when the keys are missing, and the
// generated file is gitignored (never committed). The rebuild script
// (scripts/rebuild-gradle-launcher-jar.sh) does the same generation.
val generateTokenSecret by tasks.registering(Exec::class) {
    commandLine("bash", "-c",
        "source \"${rootProject.projectDir}/../scripts/jar-security-keys.sh\" && " +
        "jarsec_generate_token_secret com.riaddeveloper.aixfy.gradlepackage \"${projectDir}/src/main/kotlin/com/riaddeveloper/aixfy/gradlepackage/TokenSecret.kt\"")
}
tasks.named("compileKotlin") { dependsOn(generateTokenSecret) }

// Jar security (docs/jar-security.md §3): obfuscate ONLY the driver
// classes. The Gradle tooling API (~140 MB) + slf4j + stdlib stay in
// -libraryjars, never in -injars. Produces
// build/libs/aixfy-gradle-driver-obfuscated.jar; see the buildscript
// note above for why it is not yet merged into shadowJar here.
val driverClassesJar by tasks.registering(Jar::class) {
    archiveBaseName.set("aixfy-gradle-driver-classes")
    archiveClassifier.set("")
    archiveVersion.set("")
    from(sourceSets.main.get().output)
}
val obfuscateDriverJar by tasks.registering(proguard.gradle.ProGuardTask::class) {
    dependsOn(driverClassesJar)
    injars(driverClassesJar.get().archiveFile)
    outjars(layout.buildDirectory.file("libs/aixfy-gradle-driver-obfuscated.jar"))
    libraryjars(project.configurations.runtimeClasspath.get())
    val javaHome = System.getProperty("java.home")
    val jmodsDir = file("$javaHome/jmods")
    if (jmodsDir.exists()) {
        libraryjars(jmodsDir)
    }
    configuration("proguard-driver.pro")
}

