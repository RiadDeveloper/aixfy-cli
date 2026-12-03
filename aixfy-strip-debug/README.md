# aixfy-strip-debug — the debug-attribute / kotlin.Metadata stripper for shrunk jars

StripDebug.java is a small ASM program that strips debug attributes
(SourceFile, SourceDebugExtension, LineNumberTable,
LocalVariableTable, LocalVariableTypeTable) — and, unless
kotlin-reflect is in the jar, the kotlin.Metadata annotation — from
every class inside a jar, in place. It used to be compiled on the
fly by the build itself (`java StripDebug.java`, JDK 11+ single-file
source launch). That launch form does not exist under the Android
JVM bridge (aixfy-jvm-runner) or on ART, so the class is precompiled
here and shipped in the tool tree instead.

  ./scripts/build-strip-debug-class.sh   — compiles it into
                                          tools/strip-debug/StripDebug.class

The Go side (pkg/commands/strip_debug.go, runStripTool) runs the
precompiled class when it exists and falls back to the old
`java StripDebug.java` form when it does not, so a checkout
without the compiled class still builds. The source of truth
is aixfy-strip-debug/StripDebug.java — it must stay identical
to the stripDebugJava string in pkg/commands/strip_debug_java.go
(the fallback path); if you change one, change the other and
rebuild the class. The class is compiled with -source/-target 8
against ASM 9.11.1, so it runs on any JDK the tool supports.
