# ProGuard rules for the AixfyC driver classes only
# (docs/jar-security.md §3). The Kotlin compiler engine jars stay in
# -libraryjars, never in -injars, so only
# com.riaddeveloper.aixfy.kotlincompiler.* is obfuscated here.
# Keep the entry point, and the MessageCollector methods the engine
# calls back into (they implement a library interface — kept
# explicitly so a rename can never silently break the override).
# Never ship the mapping file.
-dontwarn
-dontnote

# Obfuscate and package internal classes to hide original names and packages
-repackageclasses 'com.riaddeveloper.aixfy.kotlincompiler.internal'

# Keep the entry point so `java -jar` keeps working
-keep public class com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt { public static void main(java.lang.String[]); }

# Keep the Kotlin daemon entry point: the CLI starts it as
# `java -cp <aixfyc.jar> ...AixfyDaemonKt --state-file ...`.
# Without this the -repackageclasses below renames the class and
# the daemon can never be started.
-keep public class com.riaddeveloper.aixfy.kotlincompiler.AixfyDaemonKt { public static void main(java.lang.String[]); }

# Engine callbacks into the driver (K2JVMCompiler.exec reports
# through this MessageCollector)
-keepclassmembers class * implements org.jetbrains.kotlin.cli.common.messages.MessageCollector { *; }
