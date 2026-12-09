# aixfy-jvm-runner — a tiny native `java` launcher for Android
#
# Android ships no `java` binary and (Android 10+) no exec of
# files in the app's writable home directory, so the Aixfy CLI
# cannot spawn a JDK the usual way. This program is the bridge:
# it takes argv shaped like the `java` launcher, dlopens the
# bundled OpenJDK's libjvm.so, creates a JVM in-process with
# JNI_CreateJavaVM, invokes the requested main class, and exits
# with its exit code. Stdout/stderr/exit code flow through
# untouched, so the CLI's ProcessRunner cannot tell it apart
# from `java`.
#
#   aixfy-jvm-runner -version
#   aixfy-jvm-runner -cp <cp> <MainClass> [args...]
#   aixfy-jvm-runner -jar <jar> [args...]
#   aixfy-jvm-runner --javac @<argsfile> [args...]
#
# `--javac` is the javac form: the CLI invokes javac as
# `<javacExe> @<argsfile>` and the Go side marks the call with
# `--javac` (pkg/utils/process_runner_android.go). The runner
# expands the @file and invokes com.sun.tools.javac.Main with
# `--add-modules jdk.compiler` — the `javac` C launcher does
# the same thing, only from a binary that cannot be shipped.
#
# `-version` is answered from the JDK's own `release` file
# (JAVA_VERSION / JAVA_VERSION_DATE), printed in `java
# -version` format to stderr, so the CLI's version probes parse
# it unchanged. No JVM is started for it.
#
# JDK discovery, in order: AIXFY_JDK_HOME, then jdk/ next to the
# tool tree the runner lives in (the bundle layout: the runner
# sits in tools/, the JDK in jdk/ at the same root), then
# JAVA_HOME. libjvm.so is found at $JDK/lib/server/libjvm.so
# (with $JDK/lib/client and the desktop $JDK/lib/<arch>/server
# layouts as fallbacks, so the same source builds a host test
# binary). The JDK's own sibling libs (libjli, libjava, …) are
# found through libjvm.so's RUNPATH plus the runner's
# LD_LIBRARY_PATH handling: the runner prepends
# $JDK/lib/server, $JDK/lib and the Termux support-lib dir
# (jdk/lib/termux, holding libandroid-shmem.so etc.) to
# LD_LIBRARY_PATH and re-execs itself once when they were
# missing — dlopen needs them resolvable before libjvm.so loads.
# The runner preserves whatever LD_LIBRARY_PATH it inherited
# after those dirs: the app sets it to the Termux prefix lib
# dir ($PREFIX/lib, see TermuxSetup.env), which is where the
# JDK's remaining non-JDK-tree deps live — libc++_shared.so
# (needed by libandroid-spawn.so, hence by libjava.so) and
# libz.so.1 (needed by libzip.so / libjli.so). Without that
# inherited value the JVM dies at init with `dlopen failed:
# library "libc++_shared.so" not found`.
#
# HONEST LIMIT (read before claiming anything on-device): this
# is compiled and exercised against a desktop JDK in the sandbox
# (see scripts/build-jvm-runner.sh --host-test). Whether Android
# allows dlopen(libjvm.so) from app storage, and whether the
# Termux OpenJDK's Bionic libs load under the app's SELinux
# domain, can only be proven on a real phone — the Phase 2 spike.
# If dlopen from app storage is blocked, the fallback is to ship
# libjvm.so + siblings as jniLibs (nativeLibraryDir, which is
# dlopen-able) and keep only the JDK data files in app storage.
#
# Build: scripts/build-jvm-runner.sh (NDK clang, arm64).
# No jar code is changed by this program, and it never logs
# environment variables (the AIXFY_TOKEN it inherits is a
# one-time secret — see docs/jar-security.md).
#
# Heap pointer tagging: the runner disables bionic heap tagging
# for its own process at startup (mallopt
# M_BIONIC_SET_HEAP_TAGGING_LEVEL / M_HEAP_TAGGING_LEVEL_NONE).
# Android 11+ tags native heap pointers on TBI-capable devices
# and aborts when a tagged pointer is freed after its tag was
# stripped; the bundled OpenJDK's native code does that, so
# without this every javac run aborts on such devices (vivo
# Y33s, Android 13) while building fine elsewhere (Galaxy A50,
# Android 11). The manifest carries the same opt-out
# (android:allowNativeHeapPointerTagging="false") for the app
# process; the runner needs its own because it is an exec'd
# child, not a zygote child.
