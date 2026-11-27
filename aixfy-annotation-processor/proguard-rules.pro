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

# K05 (helper/KotlinMetadata.kt): the kotlin.Metadata payload is served
# to kotlinx-metadata's readLenient() through a dynamic proxy that
# answers the annotation's method names (k/mv/bv/d1/d2/xs/pn/xi) as
# strings. If ProGuard renames those methods, every proxy call throws
# UnsupportedOperationException and the @Options recovery silently
# returns null — the helpers vanish with no error at all (proven live
# 2026-11-27: the first v2 rebuild produced no helpers for either
# shape). -keepnames (NOT -keep): -keep makes ProGuard activate its
# Kotlin metadata support, which cannot read Kotlin 2.4 metadata at
# all — proguard-core 9.1.1 declares kotlinx-metadata 0.6.0 (whose
# strict read rejects mv 2.4.0 with "Unsupported Kotlin metadata
# version"), while 0.9.0 removed the getAnnotationData() that
# proguard-core calls, and no newer kotlinx-metadata exists on Maven
# Central (0.9.0 is the latest standalone release). -keepnames only
# preserves the names, without arming that support.
-keepnames interface kotlin.Metadata { *; }

# K05 (same file): kotlinx-metadata reads its JVM extensions through
# java.util.ServiceLoader, which looks up
# META-INF/services/<interface binary name> and instantiates the
# class named inside it. ProGuard renames BOTH names (the interface
# and the implementation) but leaves the services file untouched —
# so readLenient() fails with "No MetadataExtensions instances found
# in the classpath" and the @Options recovery silently returns null
# (proven live 2026-11-27: the debug build showed exactly this
# cause). Keep both class names unobfuscated so the lookup works.
-keep class kotlinx.metadata.internal.extensions.MetadataExtensions { *; }
-keep class kotlinx.metadata.jvm.internal.JvmMetadataExtensions { *; }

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
