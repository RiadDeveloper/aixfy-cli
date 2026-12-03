# aixfy-obfuscate-strings — the string-constant obfuscator for sources.jar

ObfuscateStrings.java is a small ASM program that hides the
extension's string constants: every non-empty LDC string in the
extension's own classes becomes a decryptor call, and the
decryptor helper class is injected into the jar. It used to be
compiled on the fly by the build itself
(`java ObfuscateStrings.java`, JDK 11+ single-file source launch).
That launch form does not exist under the Android JVM bridge
(aixfy-jvm-runner) or on ART, so the class is precompiled here
and shipped in the tool tree instead.

  ./scripts/build-obfuscate-strings-class.sh   — compiles it into
                                                tools/obfuscate-strings/ObfuscateStrings.class

The Go side (pkg/commands/obfuscate_strings.go, obfuscateStrings)
runs the precompiled class when it exists and falls back to the old
`java ObfuscateStrings.java` form when it does not, so a checkout
without the compiled class still builds. The source of truth
is aixfy-obfuscate-strings/ObfuscateStrings.java — it must stay
identical to the obfuscateStringsJava string in
pkg/commands/obfuscate_strings_java.go (the fallback path); if you
change one, change the other and rebuild the class. The class is
compiled with -source/-target 8 against ASM 9.11.1, so it runs on
any JDK the tool supports.
