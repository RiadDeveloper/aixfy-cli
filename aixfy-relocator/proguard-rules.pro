# ProGuard rules for the relocator (jar security, docs/jar-security.md §3).
# Own code only: the uber jar is our classes + kotlin-stdlib + ASM
# (the desugar jar is obfuscated the same way); no engine is bundled
# here, so nothing else needs keeping. Keep the entry point and the
# manifest Main-Class name. Never ship the mapping file.
-dontwarn
-dontnote

# Obfuscate and package internal classes to hide original names and packages
-repackageclasses 'com.riaddeveloper.aixfy.relocator.internal'

# Keep the entry point so `java -jar` keeps working
-keep public class com.riaddeveloper.aixfy.relocator.RelocatorKt { public static void main(java.lang.String[]); }
