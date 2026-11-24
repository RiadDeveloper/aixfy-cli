# ProGuard rules for the Gradle launcher's OWN classes only
# (docs/jar-security.md §3). The Gradle tooling API (~140 MB) is
# never in -injars — it stays a -libraryjar, so only
# com.riaddeveloper.aixfy.gradlepackage.* is obfuscated here.
# Keep Main + main. Never ship the mapping file.
-dontwarn
-dontnote

# Obfuscate and package internal classes to hide original names and packages
-repackageclasses 'com.riaddeveloper.aixfy.gradlepackage.internal'

# Keep the entry point so `java -jar` keeps working
-keep public class com.riaddeveloper.aixfy.gradlepackage.MainKt { public static void main(java.lang.String[]); }
