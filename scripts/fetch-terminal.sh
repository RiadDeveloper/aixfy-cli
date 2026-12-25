#!/bin/bash
# Fetch the in-app terminal binaries (arm64 bash + busybox and
# their shared-library closure) and lay them out for the Android
# app build:
#   $1 = the terminal-libs dir (closure .so files land here)
#   $2 = the tools dir (bash/busybox land here as native-bash /
#        native-busybox)
#
# Usage (from the repo root):
#   scripts/fetch-terminal.sh <terminal-libs-dir> tools
#
# Why this exists: Android 10+ refuses to exec any file under the
# app's files dir, so a shell can never be apt-installed into the
# Termux prefix. bash and busybox ship as native libraries in the
# APK (libaixfy_bash.so / libaixfy_busybox.so, exec'd from
# nativeLibraryDir, same seam as aapt2/clang); everything they
# only dlopen -- the DT_NEEDED closure -- ships in terminal-libs,
# which setup copies into <filesDir>/usr/lib/terminal and the
# shell puts first on LD_LIBRARY_PATH. The editor terminal panel
# drives bash on a PTY (aixfy-pty) with busybox applets, the
# Aixfy CLI and `aixfy git` as shell functions.
#
# Sources, pinned: Termux termux-main "stable" aarch64 .debs.
# Every .deb is SHA-256 checked before anything is used. The
# Termux repo is rolling: when a pinned .deb 404s, bump the
# versions below to whatever is current and re-run.
#
# Licenses: every package's copyright file is copied unmodified
# into $1/LICENSES/.
#
# Requires: curl, ar, tar, readelf, sha256sum.
set -euo pipefail

LIBS_DIR="${1:?usage: $0 <terminal-libs-dir> <tools-dir>}"
TOOLS_DIR="${2:?usage: $0 <terminal-libs-dir> <tools-dir>}"
mkdir -p "$LIBS_DIR" "$TOOLS_DIR"
LIBS_DIR="$(cd "$LIBS_DIR" && pwd)"
TOOLS_DIR="$(cd "$TOOLS_DIR" && pwd)"
BASE="https://packages.termux.dev/apt/termux-main"

# name|version|filename|sha256
PKGS=(
"bash|5.3.20|pool/main/b/bash/bash_5.3.20_aarch64.deb|26b5b3ab5b0ac0e3b372ac1e7ddd89270519c1eb25b88fe4175485c2de8086b2"
"busybox|1.38.0-1|pool/main/b/busybox/busybox_1.38.0-1_aarch64.deb|1bb7f1d4c00cadd0e1117b6dd7110311b8bf749ef00b486e96cfdc11c98f8fd9"
"readline|8.3.6|pool/main/r/readline/readline_8.3.6_aarch64.deb|616cc73009bc0223f61caed8dd09455714455aa5ea5e180126e2f69c4c775136"
"ncurses|6.6.20260307+really6.5.20250830|pool/main/n/ncurses/ncurses_6.6.20260307+really6.5.20250830_aarch64.deb|f44bbfdc3d42ec0217bffa978309390e59cea5a48a9a83226d4a496c42ad0b99"
"libandroid-support|29-1|pool/main/liba/libandroid-support/libandroid-support_29-1_aarch64.deb|f2f145d6135ad4843ac9670153be3e3944dc1e6f1736d46d2306c28f2b86f517"
"libiconv|1.19.1|pool/main/libi/libiconv/libiconv_1.19.1_aarch64.deb|a1c6323eff4f660e16ae6f5832356444b3269c19a4f61146355a49e7c4be5ed1"
"libandroid-selinux|14.0.0.11-2|pool/main/liba/libandroid-selinux/libandroid-selinux_14.0.0.11-2_aarch64.deb|bd12262a7adbad8b827a9ac9d43576e9eb5ecf419abb5ba4cc4ba48a20b6b7b7"
"pcre2|10.50|pool/main/p/pcre2/pcre2_10.50_aarch64.deb|969ac071b689f7b18aff3443270be8ad87d10c55378de7d0acae86399fb292ee"
# termux-licenses is fetched only for share/LICENSES/: most
# packages' doc copyright is a symlink into it, broken in a lone .deb.
"termux-licenses|2.2|pool/main/t/termux-licenses/termux-licenses_2.2_all.deb|a3265cd1cf7d04754f2fb683eaf5b21918263792fd714457127900c1d6d9bcd9"
)

for cmd in curl ar tar readelf sha256sum; do
    command -v "$cmd" >/dev/null || { echo "fetch-terminal: $cmd not found" >&2; exit 1; }
done

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

for entry in "${PKGS[@]}"; do
    IFS='|' read -r name version file sha <<<"$entry"
    deb="$WORK/$name.deb"
    echo "Fetching $name $version"
    curl -fsSL --max-time 300 -o "$deb" "$BASE/$file"
    echo "$sha  $deb" | sha256sum -c - >/dev/null || {
        echo "fetch-terminal: SHA-256 mismatch for $name ($file)" >&2
        exit 1
    }
    mkdir -p "$WORK/$name"
    (cd "$WORK/$name" && ar x "$deb" && tar xf data.tar.*)
done

USR() { echo "$WORK/$1/data/data/com.termux/files/usr"; }

# The two exec'd binaries. busybox's real binary is its shared
# library (libbusybox.so.<version>, a PIE); the bin/busybox stub
# only links it, so ship the library itself.
install -m 755 "$(USR bash)/bin/bash" "$TOOLS_DIR/native-bash"
install -m 755 "$(USR busybox)"/lib/libbusybox.so.1.38.0 "$TOOLS_DIR/native-busybox"

# The DT_NEEDED closure, each file named by its SONAME (that is
# what the loader looks up on LD_LIBRARY_PATH).
rm -f "$LIBS_DIR"/*.so "$LIBS_DIR"/*.so.*
install -m 644 "$(USR libandroid-support)/lib/libandroid-support.so" "$LIBS_DIR/"
install -m 644 "$(USR readline)/lib/libreadline.so.8.3" "$LIBS_DIR/libreadline.so.8"
install -m 644 "$(USR ncurses)/lib/libncursesw.so.6.5" "$LIBS_DIR/libncursesw.so.6"
install -m 644 "$(USR libiconv)/lib/libiconv.so" "$LIBS_DIR/"
install -m 644 "$(USR libandroid-selinux)/lib/libandroid-selinux.so" "$LIBS_DIR/"
install -m 644 "$(USR pcre2)/lib/libpcre2-8.so" "$LIBS_DIR/"

# Licenses, unmodified.
mkdir -p "$LIBS_DIR/LICENSES"
for entry in "${PKGS[@]}"; do
    IFS='|' read -r name _ _ _ <<<"$entry"
    [ "$name" = "termux-licenses" ] && continue
    src="$(USR "$name")/share/doc/$name/copyright"
    if [ ! -e "$src" ] && [ ! -L "$src" ]; then
        # libandroid-support ships no doc dir at all.
        printf '%s: no copyright file in the Termux package.\n' "$name" \
            > "$LIBS_DIR/LICENSES/$name-copyright.txt"
    elif [ -f "$src" ]; then
        cp -L "$src" "$LIBS_DIR/LICENSES/$name-copyright.txt"
    else
        # Broken symlink into termux-licenses' share/LICENSES/.
        target="$(basename "$(readlink "$src")")"
        cp "$(USR termux-licenses)/share/LICENSES/$target" \
            "$LIBS_DIR/LICENSES/$name-copyright.txt"
    fi
done

# Every shipped ELF must be 16 KB aligned (the APK packager check
# enforces it again; failing here names the culprit sooner).
for f in "$TOOLS_DIR/native-bash" "$TOOLS_DIR/native-busybox" "$LIBS_DIR"/*.so*; do
    align="$(readelf -lW "$f" | awk '/LOAD/ {print $NF}' | sort -u)"
    if [ "$align" != "0x4000" ]; then
        echo "fetch-terminal: $f LOAD alignment is $align, want 0x4000" >&2
        exit 1
    fi
done

echo "Terminal binaries: $TOOLS_DIR/native-bash, $TOOLS_DIR/native-busybox"
echo "Closure: $LIBS_DIR"
ls -la "$TOOLS_DIR/native-bash" "$TOOLS_DIR/native-busybox" "$LIBS_DIR"
