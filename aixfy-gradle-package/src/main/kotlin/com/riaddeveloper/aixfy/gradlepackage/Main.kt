package com.riaddeveloper.aixfy.gradlepackage

import org.gradle.tooling.GradleConnector
import java.io.File
import kotlin.system.exitProcess

fun main(args: Array<String>) {
    var projectDirStr = ""
    var gradleUserHomeStr = ""
    val tasks = mutableListOf<String>()
    var gradleVersion = "8.14.5"
    var verbose = false

    var i = 0
    while (i < args.size) {
        when (args[i]) {
            "-p", "--project" -> {
                if (i + 1 < args.size) {
                    projectDirStr = args[i + 1]
                    i++
                }
            }
            "-g", "--gradle-user-home" -> {
                if (i + 1 < args.size) {
                    gradleUserHomeStr = args[i + 1]
                    i++
                }
            }
            "-v", "--gradle-version" -> {
                if (i + 1 < args.size) {
                    gradleVersion = args[i + 1]
                    i++
                }
            }
            "--verbose" -> {
                verbose = true
            }
            "--parallel", "--no-problems-report", "-q" -> {
                // Ignore flags passed by the Go orchestrator
            }
            else -> {
                if (!args[i].startsWith("-")) {
                    tasks.add(args[i])
                }
            }
        }
        i++
    }

    if (projectDirStr.isBlank()) {
        System.err.println("Error: Project directory (-p or --project) is required.")
        exitProcess(1)
    }

    val projectDir = File(projectDirStr)
    if (!projectDir.exists() || !projectDir.isDirectory) {
        System.err.println("Error: Project directory does not exist or is not a directory: $projectDirStr")
        exitProcess(1)
    }

    if (tasks.isEmpty()) {
        System.err.println("Error: No tasks specified to run.")
        exitProcess(1)
    }

    val homeDir = if (gradleUserHomeStr.isNotBlank()) {
        File(gradleUserHomeStr)
    } else {
        File(System.getProperty("user.home"), ".aixfy-gradle")
    }

    val installationDir = File(homeDir, "gradle-$gradleVersion")
    if (!installationDir.exists() || !installationDir.isDirectory) {
        println("Aixfy Gradle Launcher: Preparing offline Gradle distribution...")
        try {
            extractResourceAndUnzip("gradle-$gradleVersion-bin.zip", homeDir)
            println("Aixfy Gradle Launcher: Offline Gradle distribution prepared successfully.")
        } catch (e: Exception) {
            System.err.println("Aixfy Gradle Launcher Error: Failed to extract embedded Gradle distribution: ${e.message}")
            e.printStackTrace()
            exitProcess(1)
        }
    }

    try {
        if (verbose) {
            println("Aixfy Gradle Launcher: Connecting to project at ${projectDir.absolutePath}")
            println("Using Gradle Version: $gradleVersion")
            println("Using Gradle Installation: ${installationDir.absolutePath}")
        }

        val connector = GradleConnector.newConnector()
        connector.useInstallation(installationDir)
        connector.forProjectDirectory(projectDir)
        connector.useGradleUserHomeDir(homeDir)

        val connection = connector.connect()
        try {
            val build = connection.newBuild()
            build.forTasks(*tasks.toTypedArray())
            
            // Redirect standard output and error back to the caller
            build.setStandardOutput(System.out)
            build.setStandardError(System.err)
            
            build.run()
            if (verbose) {
                println("Aixfy Gradle Launcher: Build completed successfully.")
            }
        } finally {
            connection.close()
        }
    } catch (e: Exception) {
        System.err.println("Aixfy Gradle Launcher Error: ${e.message}")
        e.printStackTrace()
        exitProcess(1)
    }
}

fun extractResourceAndUnzip(resourceName: String, destDir: File) {
    val stream = object {}.javaClass.getResourceAsStream("/$resourceName")
        ?: throw RuntimeException("Resource not found in classpath: /$resourceName")

    java.util.zip.ZipInputStream(stream).use { zipStream ->
        var entry = zipStream.nextEntry
        while (entry != null) {
            val file = File(destDir, entry.name)
            
            // Check for Zip Slip vulnerability
            val canonicalDestDir = destDir.canonicalPath
            val canonicalFile = file.canonicalPath
            if (!canonicalFile.startsWith(canonicalDestDir + File.separator) && canonicalFile != canonicalDestDir) {
                throw RuntimeException("Zip Slip security violation: ${entry.name}")
            }

            if (entry.isDirectory) {
                file.mkdirs()
            } else {
                file.parentFile.mkdirs()
                java.io.FileOutputStream(file).use { out ->
                    zipStream.copyTo(out)
                }
            }
            zipStream.closeEntry()
            entry = zipStream.nextEntry
        }
    }
}
