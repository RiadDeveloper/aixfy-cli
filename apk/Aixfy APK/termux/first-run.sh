#!/usr/bin/env bash
# Aixfy Termux first-run setup.
#
# Runs INSIDE the extracted Termux prefix, executed by TermuxSetup.java as:
#   $PREFIX/bin/bash first-run.sh
# with the environment from TermuxSetup.env() (PREFIX, PATH, proxy vars,
# AIXFY_HOME, ...). packages.txt must sit next to this script.
#
# Re-run safe: every step is idempotent (apt reinstall is a no-op, config
# files are rewritten with identical content, symlinks use ln -sfn).
# Exit 0 only when every apt-managed tool is present; a missing java is a
# WARNING, not a failure, because java comes from the CLI bundle, not apt.

set -u
cd "$(dirname "$0")"

PREFIX="${PREFIX:-}"
if [ -z "$PREFIX" ]; then
    echo "ERROR: PREFIX is not set (run this script via TermuxSetup.java)." >&2
    exit 1
fi
export PREFIX
export PATH="$PREFIX/bin:$PREFIX/bin/applets:$PATH"

# --- Loopback HTTP(S) proxy (fix from aixfy-android commit 25a2ce1) --------
# Pure-Go binaries (the aixfy CLI is CGO_ENABLED=0) read /etc/resolv.conf,
# which does not exist on Android, so their DNS falls back to [::1]:53 and
# fails. The app runs a loopback CONNECT proxy on 127.0.0.1 and points
# HTTP(S)_PROXY at it; the proxy resolves names through Android system DNS.
# TermuxSetup.env() passes the proxy URL in; persist it so every later
# shell inside the prefix gets it too.
if [ -n "${HTTP_PROXY:-}" ]; then
    mkdir -p "$PREFIX/etc/profile.d"
    {
        echo "# Written by Aixfy first-run.sh — loopback proxy (see 25a2ce1)."
        echo "export HTTP_PROXY='$HTTP_PROXY'"
        echo "export HTTPS_PROXY='${HTTPS_PROXY:-$HTTP_PROXY}'"
        echo "export http_proxy='$HTTP_PROXY'"
        echo "export https_proxy='${HTTPS_PROXY:-$HTTP_PROXY}'"
        echo "export NO_PROXY='127.0.0.1,localhost'"
        echo "export no_proxy='127.0.0.1,localhost'"
    } > "$PREFIX/etc/profile.d/aixfy-proxy.sh"
    echo "proxy: persisted $HTTP_PROXY to etc/profile.d/aixfy-proxy.sh"
else
    echo "proxy: no HTTP_PROXY in environment, skipping (app must publish one before CliBridge calls env())."
fi

# Fallback nameserver for the pure-Go resolver. Harmless for Termux's own
# tools (Bionic reads Android system DNS, not this file); it only gives
# CGO_ENABLED=0 binaries something to read if the proxy is ever unset.
if [ ! -s "$PREFIX/etc/resolv.conf" ]; then
    printf 'nameserver 8.8.8.8\nnameserver 1.1.1.1\n' > "$PREFIX/etc/resolv.conf"
    echo "dns: wrote fallback resolv.conf (8.8.8.8, 1.1.1.1)."
fi

mkdir -p "$PREFIX/tmp" "$PREFIX/home"

# --- Needed symlinks (re-run safe: -sfn overwrites, never duplicates) ------
# The bootstrap's own SYMLINKS.txt is applied by TermuxSetup.java at
# extract time; these are the few Aixfy needs on top of it.
if [ ! -e "$PREFIX/bin/sh" ]; then
    ln -sfn bash "$PREFIX/bin/sh"
    echo "symlink: bin/sh -> bash"
fi
# No java symlink: the bundle java ($AIXFY_HOME/jdk/bin/java) is a
# files-dir binary Android refuses to exec, so linking it onto PATH
# only hands every tool that resolves `java` (the Gradle daemon,
# the apksigner wrapper script, the Maven POM probe) a binary that
# dies with EACCES. Nothing in the CLI needs PATH java — every JVM
# spawn goes through the jvm-runner — and the verification report
# below already treats a missing java as a warning, not a failure.
# (Removed 2026-12-07: the old block linked the first executable
# candidate under $AIXFY_HOME/jdk/bin/java et al. to $PREFIX/bin/java.)

# --- Toolchain install -------------------------------------------------------
echo "apt: updating package lists..."
apt-get update

echo "apt: installing packages from packages.txt..."
missing=0
while IFS= read -r spec || [ -n "$spec" ]; do
    # Skip blanks and comments.
    case "$spec" in ''|\#*) continue ;; esac
    name="${spec%%=*}"
    if apt-get install -y "$spec"; then
        echo "apt: installed $spec"
    else
        echo "apt: pinned $spec not available, retrying unpinned $name..."
        if apt-get install -y "$name"; then
            echo "apt: installed $name (unpinned fallback)"
        else
            echo "apt: FAILED to install $name" >&2
            missing=1
        fi
    fi
done < packages.txt

# --- Verification report -----------------------------------------------------
echo ""
echo "=== Aixfy Termux setup report ==="
echo "PREFIX: $PREFIX"
ok=0
total=0
for tool in clang clang++ cmake gradle git aapt2 apksigner adb; do
    total=$((total + 1))
    if path="$(command -v "$tool" 2>/dev/null)"; then
        ver="$("$tool" --version 2>/dev/null | head -n 1 || true)"
        echo "OK   $tool ($path) ${ver:-}"
        ok=$((ok + 1))
    else
        echo "MISS $tool"
    fi
done
# java is bundle-provided, not apt-provided: warn, do not fail.
if path="$(command -v java 2>/dev/null)"; then
    echo "OK   java ($path) $(java -version 2>&1 | head -n 1)"
else
    echo "WARN java not found — expected from the CLI bundle (AIXFY_HOME); openjdk-17 is intentionally NOT apt-installed."
fi
echo "tools: $ok/$total apt tools present"
if [ "$missing" -ne 0 ] || [ "$ok" -ne "$total" ]; then
    echo "RESULT: INCOMPLETE — re-run this script to retry."
    exit 1
fi
echo "RESULT: OK"
