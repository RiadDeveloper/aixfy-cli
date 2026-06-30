import com.github.jengelman.gradle.plugins.shadow.tasks.ShadowJar
import java.net.URL

plugins {
    kotlin("jvm") version "1.9.24"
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
    implementation("org.gradle:gradle-tooling-api:8.14.5")
    implementation("org.slf4j:slf4j-simple:1.7.36")
    implementation("org.jetbrains.kotlin:kotlin-stdlib:1.9.24")
}

application {
    mainClass.set("com.riaddeveloper.aixfy.gradlepackage.MainKt")
}

val downloadGradleZip by tasks.creating {
    val destFile = file("src/main/resources/gradle-8.14.5-bin.zip")
    inputs.property("url", "https://services.gradle.org/distributions/gradle-8.14.5-bin.zip")
    outputs.file(destFile)
    doLast {
        if (!destFile.exists()) {
            destFile.parentFile.mkdirs()
            println("Downloading Gradle 8.14.5 zip for bundling...")
            URL("https://services.gradle.org/distributions/gradle-8.14.5-bin.zip").openStream().use { input ->
                destFile.outputStream().use { output ->
                    input.copyTo(output)
                }
            }
            println("Gradle 8.14.5 zip downloaded successfully.")
        }
    }
}

tasks.processResources {
    dependsOn(downloadGradleZip)
}

tasks.named<ShadowJar>("shadowJar") {
    configurations = listOf(project.configurations.runtimeClasspath.get())
    archiveBaseName.set("aixfy-gradle-8.14.5")
    archiveClassifier.set("")
    archiveVersion.set("")
    
    // Output directly to the Go CLI tools directory
    destinationDirectory.set(file("../lib/tools"))
    
    manifest {
        attributes["Main-Class"] = "com.riaddeveloper.aixfy.gradlepackage.MainKt"
    }
}

tasks.named("jar") { enabled = false }
tasks.named("build") { dependsOn("shadowJar") }

kotlin {
    jvmToolchain(11)
}

