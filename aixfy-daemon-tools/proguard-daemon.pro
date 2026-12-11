# ProGuard rules for the aixfy-daemon-tools classes only
# (docs/jar-security.md §3). d8.jar stays a -libraryjar, never
# an -injar, so only com.riaddeveloper.aixfy.daemon.* is
# obfuscated here. Keep the three daemon entry points so
# `java -cp <jar> ...AixfyJavacDaemon` / `...AixfyD8Daemon` /
# `...AixfyR8Daemon`
# keep working (the Go client spawns them by class name).
# Never ship the mapping file.
-dontwarn
-dontnote

# Keep the daemon entry points
-keep public class com.riaddeveloper.aixfy.daemon.AixfyJavacDaemon { public static void main(java.lang.String[]); }
-keep public class com.riaddeveloper.aixfy.daemon.AixfyD8Daemon { public static void main(java.lang.String[]); }
-keep public class com.riaddeveloper.aixfy.daemon.AixfyR8Daemon { public static void main(java.lang.String[]); }
