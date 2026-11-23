import com.github.jengelman.gradle.plugins.shadow.tasks.ShadowJar

plugins {
    kotlin("jvm") version "2.4.21"
    id("com.github.johnrengelman.shadow") version "8.1.1"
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

tasks.named<ShadowJar>("shadowJar") {
    configurations = listOf(project.configurations.runtimeClasspath.get())
    archiveBaseName.set("aixfy-xtend-compiler")
    archiveClassifier.set("")
    archiveVersion.set("2.38.0")
    manifest {
        attributes["Main-Class"] = "com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt"
        attributes["AixfyXtend-Version"] = "1.0.0"
        attributes["Xtend-Engine"] = "2.38.0"
    }

    // Keep the engine's license/notice files: the Eclipse jars are
    // EPL-2.0 code redistributed unmodified inside this jar, and
    // their attribution travels with them. Only build metadata
    // (Maven POMs) is dropped.
    exclude("META-INF/maven/**")
}

// Disable default jar task in favour of shadowJar
tasks.named("jar") { enabled = false }
tasks.named("build") { dependsOn("shadowJar") }

kotlin {
    jvmToolchain(11)
}
