# ProGuard rules for the AixfyXtend driver classes only
# (docs/jar-security.md §3). The 42 Eclipse engine jars stay in
# -libraryjars, never in -injars, so only
# com.riaddeveloper.aixfy.xtendcompiler.* is obfuscated here;
# attribution (META-INF/AIXFYXTEND-NOTICE.txt) is kept. Keep the
# entry point, and the CountingCompiler constructor (Guice
# instantiates it reflectively) + reportIssues override (the engine
# calls it polymorphically — a rename would silently break it).
# Never ship the mapping file.
-dontwarn
-dontnote

# Obfuscate and package internal classes to hide original names and packages
-repackageclasses 'com.riaddeveloper.aixfy.xtendcompiler.internal'

# Keep the entry point so `java -jar` keeps working
-keep public class com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt { public static void main(java.lang.String[]); }

# Keep the daemon entry point so `java -cp <jar> ...AixfyXtendDaemonKt --state-file ...` keeps working
-keep public class com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendDaemonKt { public static void main(java.lang.String[]); }

# Engine callbacks into the driver (XtendBatchCompiler calls
# reportIssues; Guice constructs the subclass)
-keepclassmembers class com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendDriver$CountingCompiler { <init>(); public void reportIssues(java.lang.Iterable); }
