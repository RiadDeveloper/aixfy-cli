# Suppress warnings from dependencies
-dontwarn
-dontnote

# Obfuscate and package internal classes to hide original names and packages
-repackageclasses 'com.riaddeveloper.aixfy.annotationprocessor.internal'

# We MUST keep the annotation classes completely untouched because
# they are used by the extension code and need to be found by reflection/compilation!
-keep class com.google.appinventor.components.annotations.** { *; }
-keep class com.google.appinventor.components.common.** { *; }

# Keep the annotation processor entrypoint and generator
-keep public class com.riaddeveloper.aixfy.annotationprocessor.AixfyProcessor { *; }
-keep public class com.riaddeveloper.aixfy.annotationprocessor.MetadataGenerator { *; }

# Keep model, block, and utility classes so they aren't obfuscated (to preserve JSON serialization keys and types)
-keep class com.riaddeveloper.aixfy.annotationprocessor.model.** { *; }
-keep class com.riaddeveloper.aixfy.annotationprocessor.block.** { *; }
-keep class com.riaddeveloper.aixfy.annotationprocessor.util.** { *; }

# Keep standard enum methods so Java compiler/JVM recognizes enums correctly
-keepclassmembers enum * {
    public static **[] values();
    public static ** valueOf(java.lang.String);
}

# Keep AutoService metadata in META-INF so Java compiler discovers the processor
-keepattributes Signature,ElementPrecision,AnnotationDefault,*Annotation*
