# aixfy-deannotate — the annotation-stripper for sources.jar
#
# Deannotate.java is a small ASM program that strips the MIT
# designer annotations from the compiled classes inside
# sources.jar (the processor already consumed them at compile
# time). It used to be compiled on the fly by the build itself
# (`java Deannotate.java`, JDK 11+ single-file source launch).
# That launch form does not exist under the Android JVM bridge
# (aixfy-jvm-runner) or on ART, so the class is precompiled here
# and shipped in the tool tree instead.
#
#   ./scripts/build-deannotate-class.sh   — compiles it into
#                                           tools/deannotate/Deannotate.class
#
# The Go side (pkg/commands/build.go, deannotateSources) runs the
# precompiled class when it exists and falls back to the old
# `java Deannotate.java` form when it does not, so a checkout
# without the compiled class still builds. The source of truth
# is aixfy-deannotate/Deannotate.java — it must stay identical
# to the deannotateCode string in build.go (the fallback path);
# if you change one, change the other and rebuild the class.
# The class is compiled with -source/-target 8 against ASM
# 9.11.1, so it runs on any JDK the tool supports.
