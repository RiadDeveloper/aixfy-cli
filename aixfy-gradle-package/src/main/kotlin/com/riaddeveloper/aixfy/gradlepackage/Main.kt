package com.riaddeveloper.aixfy.gradlepackage

import org.gradle.tooling.GradleConnector
import org.gradle.tooling.events.OperationType
import org.gradle.tooling.events.ProgressListener
import org.gradle.tooling.events.download.FileDownloadStartEvent
import java.io.File
import java.util.EnumSet
import kotlin.system.exitProcess

fun main(args: Array<String>) {
    // Token gate FIRST: this jar only runs under the aixfy CLI.
    try {
        TokenGate.requireValidToken()
    } catch (e: IllegalStateException) {
        System.err.println(e.message)
        exitProcess(1)
    }
    var projectDirStr = ""
    var gradleUserHomeStr = ""
    val tasks = mutableListOf<String>()
    var gradleVersion = "9.9.3"
    var verbose = false
    var maxHeapFlag = ""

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
            "--max-heap" -> {
                if (i + 1 < args.size) {
                    maxHeapFlag = args[i + 1]
                    i++
                }
            }
            "--parallel", "--no-problems-report", "-q" -> {
                // Ignore flags passed by the Go orchestrator
            }
            else -> {
                if (args[i].startsWith("-")) {
                    // An unknown dash-flag used to be silently ignored,
                    // so a typo'd flag (e.g. --gradle-versoin) ran the
                    // build with the wrong settings and no complaint.
                    // Fail loudly instead.
                    System.err.println(
                        "Error: unknown flag '${args[i]}' (known flags: -p/--project, " +
                        "-g/--gradle-user-home, -v/--gradle-version, --max-heap, --verbose, --parallel, " +
                        "--no-problems-report, -q)."
                    )
                    exitProcess(1)
                }
                tasks.add(args[i])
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

    // The version goes straight into a directory name
    // ("gradle-$gradleVersion") and, on a missing marker, into
    // deleteRecursively(): reject anything but a plain version
    // string, or a value containing '/' or ".." could escape the
    // Gradle home. (The "gradle-" prefix already confines it to one
    // path segment, but fail fast on nonsense instead.)
    if (!gradleVersion.matches(Regex("^[A-Za-z0-9._-]+$"))) {
        System.err.println("Error: invalid Gradle version '$gradleVersion' (expected a plain version like 9.9.3).")
        exitProcess(1)
    }

    // Gradle daemon heap: --max-heap wins, then AIXFY_GRADLE_MAX_HEAP,
    // then the 2g default. The old hardcoded -Xmx2g could not start a
    // daemon at all on a low-memory machine, and there was no way to
    // lower it short of editing the launcher. Only a plain size is
    // accepted — anything else warns and falls back to 2g, so a typo
    // can never smuggle extra JVM flags into the daemon command line.
    val maxHeap: String = run {
        val raw = maxHeapFlag.ifBlank { System.getenv("AIXFY_GRADLE_MAX_HEAP") ?: "" }.ifBlank { "2g" }
        if (!raw.matches(Regex("^\\d+[gGmM]$"))) {
            System.err.println(
                "Warning: ignoring invalid Gradle daemon heap '$raw' " +
                "(from ${if (maxHeapFlag.isNotBlank()) "--max-heap" else "AIXFY_GRADLE_MAX_HEAP"}; " +
                "expected a size like 512m or 2g) - using 2g."
            )
            "2g"
        } else {
            raw
        }
    }

    val homeDir = if (gradleUserHomeStr.isNotBlank()) {
        File(gradleUserHomeStr)
    } else {
        File(System.getProperty("user.home"), ".aixfy-gradle")
    }

    val installationDir = File(homeDir, "gradle-$gradleVersion")
    val markerFile = File(installationDir, ".aixfy-extracted-ok")
    // Serialize extraction with a lock file: two builds starting at
    // once used to both deleteRecursively() + extract the same
    // gradle-$version dir, corrupting each other's installation.
    // The lock is held for the whole check-and-extract, so the second
    // build sees the finished marker and skips straight to connecting.
    homeDir.mkdirs()
    // Close the lock stream itself, not just its channel: the old
    // code use'd only the channel, leaking the FileOutputStream.
    java.io.FileOutputStream(File(homeDir, "gradle-$gradleVersion.lock")).use { lockStream ->
        lockStream.channel.use { channel ->
            channel.lock().use {
                extractIfNeeded(installationDir, markerFile, gradleVersion, homeDir)
            }
        }
    }

    try {
        if (verbose) {
            println("Aixfy Gradle Launcher: Connecting to project at ${projectDir.absolutePath}")
            println("Using Gradle Version: $gradleVersion")
            println("Using Gradle Installation: ${installationDir.absolutePath}")
            println("Using Gradle daemon heap: -Xmx$maxHeap")
        }

        val connector = GradleConnector.newConnector()
        connector.useInstallation(installationDir)
        connector.forProjectDirectory(projectDir)
        connector.useGradleUserHomeDir(homeDir)

        // A cold daemon start is otherwise silent for a long time
        // (JVM start + daemon handshake), so say so before the
        // connect that blocks on it.
        println("Aixfy Gradle Launcher: Connecting to Gradle daemon...")
        val connection = connector.connect()
        try {
            val build = connection.newBuild()
            build.forTasks(*tasks.toTypedArray())

            // Live download progress: the Tooling API reports every
            // file Gradle downloads through its progress listener,
            // and without one the sync prints nothing at all while
            // 48 artifacts come down — the silence the user
            // reported. One line per file when its download starts
            // ("Downloading play-services-ads-lite-25.5.0.aar
            // (#12)..."), with a running count. The API carries no
            // byte counts (FileDownloadProgressEvent has no sizes),
            // so a per-file percent is not available here — the
            // Maven path, where Go owns the HTTP download, is the
            // one that shows bytes and percent. Finish events are
            // deliberately not printed: the "Resolved N artifacts"
            // line after the build already closes the phase, and a
            // second line per file would only double the output.
            var downloadCount = 0
            build.addProgressListener(
                ProgressListener { event ->
                    if (event is FileDownloadStartEvent) {
                        downloadCount++
                        val fileName = event.descriptor.uri.toString().substringAfterLast('/')
                        println("Downloading $fileName (#$downloadCount)...")
                    }
                },
                EnumSet.of(OperationType.FILE_DOWNLOAD)
            )

            // Force IPv4 for the Gradle daemon: on hosts where localhost
            // resolves to ::1 first, the daemon socket and the daemon's own
            // HTTP downloads can be intercepted/reset, failing the build
            // with "Could not receive a message from the daemon" even
            // though plain localhost TCP works fine.
            // setJvmArguments REPLACES the daemon's whole JVM-argument
            // list (heap settings from gradle.properties / defaults
            // included), so the IPv4 flag alone dropped them: pass an
            // explicit heap flag alongside it.
            build.setJvmArguments("-Djava.net.preferIPv4Stack=true", "-Xmx$maxHeap")
            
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

fun extractIfNeeded(installationDir: File, markerFile: File, gradleVersion: String, homeDir: File) {
    if (!installationDir.exists() || !installationDir.isDirectory || !markerFile.isFile) {
        if (installationDir.exists()) {
            // A previous extraction was interrupted (crash, disk full,
            // killed process): the half-extracted directory used to satisfy
            // the exists-check forever, poisoning every later build until
            // the user deleted it by hand. Drop it and extract again.
            println("Aixfy Gradle Launcher: Previous Gradle extraction looks incomplete (no marker file); re-extracting...")
            installationDir.deleteRecursively()
        }
        println("Aixfy Gradle Launcher: Preparing offline Gradle distribution...")
        try {
            extractResourceAndUnzip("gradle-$gradleVersion-bin.zip", homeDir)
            // Marker last: it only exists when the extraction fully succeeded.
            markerFile.writeText("gradle-$gradleVersion extracted ok\n")
            println("Aixfy Gradle Launcher: Offline Gradle distribution prepared successfully.")
        } catch (e: Exception) {
            System.err.println("Aixfy Gradle Launcher Error: Failed to extract embedded Gradle distribution: ${e.message}")
            e.printStackTrace()
            exitProcess(1)
        }
    }
}

/**
 * Lists the Gradle distributions embedded in this jar (gradle-*-bin.zip
 * resources), best effort: used to make the missing-resource error say
 * which versions are actually available. Works whether the code runs
 * from a jar or from an exploded classes directory.
 */
fun listEmbeddedGradleDistributions(): List<String> {
    val result = mutableListOf<String>()
    try {
        val uri = object {}.javaClass.protectionDomain.codeSource?.location?.toURI() ?: return result
        val file = File(uri)
        val pattern = Regex("gradle-.*-bin\\.zip")
        if (file.isDirectory) {
            file.listFiles { f -> pattern.matches(f.name) }?.forEach { result += it.name }
        } else if (file.isFile) {
            java.util.jar.JarFile(file).use { jar ->
                jar.entries().asSequence().map { it.name }
                    .filter { pattern.matches(it) }.forEach { result += it }
            }
        }
    } catch (_: Exception) {
        // Best effort only; a listing failure must not mask the real error.
    }
    return result.sorted()
}

fun extractResourceAndUnzip(resourceName: String, destDir: File) {
    // Name the distributions this jar actually embeds when the
    // requested one is missing: the old "Resource not found" error
    // never said which versions were available, so a version typo
    // looked identical to a corrupt jar.
    val stream = object {}.javaClass.getResourceAsStream("/$resourceName")
        ?: throw RuntimeException(
            "Resource not found in classpath: /$resourceName " +
            "(embedded Gradle distributions in this jar: ${listEmbeddedGradleDistributions().ifEmpty { listOf("<none>") }})"
        )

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
                // Zip entries carry no Unix mode through ZipInputStream, so
                // the extracted Gradle scripts would not be executable.
                // Restore the bit for the launcher scripts. Entries are
                // prefixed with the distribution dir (gradle-9.9.3/bin/...),
                // so startsWith("bin/") never matched and the extracted
                // `gradle` script was left non-executable.
                if (entry.name.contains("/bin/") || entry.name.endsWith(".bat") || entry.name.endsWith(".sh")) {
                    file.setExecutable(true)
                }
            }
            zipStream.closeEntry()
            entry = zipStream.nextEntry
        }
    }
}
