import com.github.jengelman.gradle.plugins.shadow.tasks.ShadowJar

plugins {
    kotlin("jvm") version "1.9.24"
    id("com.github.johnrengelman.shadow") version "8.1.1"
    application
}

group = "com.riaddeveloper.aixfy.kotlincompiler"
version = "1.0.0"

repositories {
    mavenCentral()
}

dependencies {
    // Kotlin compiler engine and annotation processing (Kapt)
    implementation("org.jetbrains.kotlin:kotlin-compiler-embeddable:1.9.24")
    implementation("org.jetbrains.kotlin:kotlin-annotation-processing-embeddable:1.9.24")

    // Stdlib and reflection
    implementation("org.jetbrains.kotlin:kotlin-stdlib:1.9.24")
    implementation("org.jetbrains.kotlin:kotlin-reflect:1.9.24")

    // Compiler support libraries (Trove4j, Annotations)
    implementation("org.jetbrains.intellij.deps:trove4j:1.0.20200330")
    implementation("org.jetbrains:annotations:13.0")
}

application {
    mainClass.set("com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt")
}

tasks.named<ShadowJar>("shadowJar") {
    configurations = listOf(project.configurations.runtimeClasspath.get())
    archiveBaseName.set("kotlin-compiler")
    archiveClassifier.set("")
    archiveVersion.set("1.9.24")
    manifest {
        attributes["Main-Class"] = "com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt"
        attributes["AixfyC-Version"] = "1.0.0"
        attributes["Kotlin-Engine"] = "1.9.24"
    }

    exclude("META-INF/licenses/**")
    exclude("META-INF/maven/**")
    exclude("license/**")
    exclude("about.html")
    exclude("readme.txt")
    exclude("**/LICENSE*")
    exclude("**/NOTICE*")
    exclude("**/license*")
    exclude("**/notice*")
}

// Disable default jar task in favour of shadowJar
tasks.named("jar") { enabled = false }
tasks.named("build") { dependsOn("shadowJar") }

kotlin {
    jvmToolchain(11)
}
