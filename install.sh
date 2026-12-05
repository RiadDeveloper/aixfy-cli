#!/bin/bash
# install.sh — install AIXFY (Linux / macOS), per-user, no sudo.
#
# What it installs, and where:
#   $HOME/.aixfy            (or $AIXFY_INSTALL / --install-dir)
#     aixfy                 the binary (aixfy.exe on Windows — see install.ps1)
#     icon.png              the default extension icon shipped with aixfy
#     platform/             the bundled compile SDK (android-<level>/android.jar)
#     runtime/              the App Inventor runtime jars (AndroidRuntime.jar, ...)
#     compilers/            the Kotlin + Xtend compilers
#     optimizers/           ProGuard + R8/D8
#     tools/                processor, desugar, relocator, Gradle launcher, ...
#   The binary and the tool dirs sit side by side in ONE directory,
#   exactly like the portable dist/ folder (package.sh). That is
#   deliberate: aixfy locates the tool tree next to its own
#   executable, so a bin/ + sibling tool-dirs layout would not work
#   without changing the resolution. PATH points at the install root
#   itself.
#
# User data lives in the install root too (portable mode: the tool
# treats the executable's directory as its home), and is never
# touched here:
#   <install root>/dependencies/      downloaded extension dependencies
#   <install root>/cache/              CacheBox indexes
#   <install root>/icon.png           the user's own default icon — the
#     installer only writes this file when it does not exist yet
#   <install root>/temp/              upgrade staging
#   A legacy non-portable install (binary somewhere else, no tool
#   tree next to it) keeps the same files under the per-user data dir
#   instead (Linux ~/.config/aixfy, macOS ~/Library/Application
#   Support/aixfy, Windows %APPDATA%\aixfy).
#   Gradle keeps its own module cache in ~/.aixfy-gradle.
#   See docs/INSTALL.md for the full layout.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli-go/main/install.sh | bash
#   ./install.sh [--install-dir DIR] [--version vX.Y.Z] [--from-dir dist/]
#                [-y|--yes|--setup-path] [--no-modify-path] [--force]
#
#   --from-dir DIR   install from a local dist/ tree (binary + tool dirs) —
#                    no download. Used for local testing and air-gapped
#                    installs: ./package.sh && ./install.sh --from-dir dist/
#   --version vX.Y.Z (or X.Y.Z) install that release (default: latest release).
#   -y / --yes       add the install dir to PATH without asking.
#   --no-modify-path do not touch shell rc files; print the manual line.
#   --force          install even if a checksum file is missing.
#   AIXFY_INSTALL    install location (overrides the default).
#   GH_TOKEN / GITHUB_TOKEN  token for the private repo (release downloads; GH_TOKEN wins).
#
# PATH handling (follows Deno/Bun/Flyctl): on a TTY it asks before
# editing your rc file (default yes); with -y, --no-modify-path or a
# non-TTY it does what the flag says. The edit is an idempotent,
# clearly-marked block — running the installer twice never duplicates
# it. bash -> ~/.bashrc (or ~/.bash_profile when that exists / macOS),
# zsh -> ~/.zshrc, fish -> ${XDG_CONFIG_HOME:-~/.config}/fish/config.fish.
#
# The installer NEVER installs a JDK. If javac is missing it says so
# and tells you where to get one (Adoptium Temurin 17+); aixfy needs
# your own JDK to build. Run `aixfy doctor` after installing a JDK.
set -euo pipefail

TOTAL_STEPS=6
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
  C_RESET=$'\033[0m'
  C_CYAN=$'\033[36m'
  C_GREEN=$'\033[32m'
  C_YELLOW=$'\033[33m'
  C_RED=$'\033[31m'
  C_GRAY=$'\033[90m'
  C_BOLD=$'\033[1m'
else
  C_RESET="" C_CYAN="" C_GREEN="" C_YELLOW="" C_RED="" C_GRAY="" C_BOLD=""
fi

step() {
  printf "\n%s[%d/%d] %s%s\n" "$C_CYAN$C_BOLD" "$1" "$TOTAL_STEPS" "$2" "$C_RESET"
}

info() {
  printf "  %s%s%s\n" "$C_GRAY" "$1" "$C_RESET"
}

ok() {
  printf "  %s[OK]%s %s\n" "$C_GREEN" "$C_RESET" "$1"
}

warn() {
  printf "  %s[!]%s %s\n" "$C_YELLOW" "$C_RESET" "$1"
}

REPO="RiadDeveloper/aixfy-cli-go"
# Mirror repo: holds the same releases with identical assets. If the
# primary has no release (it vanished twice before), the installer
# falls back to the mirror instead of failing.
MIRROR_REPO="RiadDeveloper/aixfy-cli"
DEFAULT_INSTALL_DIR="${AIXFY_INSTALL:-$HOME/.aixfy}"
INSTALL_DIR="$DEFAULT_INSTALL_DIR"
VERSION=""
FROM_DIR=""
SETUP_PATH=""   # yes | no | "" (ask on TTY)
FORCE=false

# need_value <option> <value>: an option that takes a value must be
# given one. Without this, `set -u` aborts on the unset $2 with a
# bare "unbound variable" line and no hint what the user did wrong.
# Callers pass "${2:-}" so the check itself never trips set -u.
need_value() {
  if [ -z "$2" ]; then
    echo "Error: option '$1' needs a value (e.g. $1 <value>)."
    exit 1
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --install-dir) need_value "$1" "${2:-}"; INSTALL_DIR="$2"; shift 2 ;;
    --install-dir=*) INSTALL_DIR="${1#*=}"; shift ;;
    --version) need_value "$1" "${2:-}"; VERSION="$2"; shift 2 ;;
    --version=*) VERSION="${1#*=}"; shift ;;
    --from-dir) need_value "$1" "${2:-}"; FROM_DIR="$2"; shift 2 ;;
    --from-dir=*) FROM_DIR="${1#*=}"; shift ;;
    -y|--yes|--setup-path) SETUP_PATH="yes"; shift ;;
    --no-modify-path) SETUP_PATH="no"; shift ;;
    --force) FORCE=true; shift ;;
    -h|--help) sed -n '2,40p' "$0"; exit 0 ;;
    *) echo "Error: unknown option '$1' (see --help)."; exit 1 ;;
  esac
done

# An empty value via the --opt= form slips past need_value (that
# check only covers the space form) — INSTALL_DIR must never be
# empty, or every path below it breaks cryptically. (VERSION and
# FROM_DIR may legitimately stay empty: latest release / download.)
if [ -z "$INSTALL_DIR" ]; then
  echo "Error: option '--install-dir' needs a value (e.g. --install-dir=<value>)."
  exit 1
fi

# C3-L1: normalise --version the way `aixfy upgrade --to` does
# (normalizeReleaseTag in pkg/commands/upgrade.go): accept 1.0.0
# and v1.0.0, reject a bare "v" / doubled "v" / non-version shapes
# locally, before any network call. The API 404 for a bare "1.0.0"
# used to misdirect with a token hint — no token would help,
# because "1.0.0" is not a tag.
if [ -n "$VERSION" ]; then
  # C4-L2: trim surrounding whitespace first — a pasted version
  # (" 1.0.0 ") normalises the same way normalizeReleaseTag and
  # install.ps1 accept it; without the trim the shape check below
  # rejects it for the space.
  # C5-L3: sed works line by line, so a LEADING newline survives
  # the trim as an empty first line (command substitution strips
  # only trailing newlines) and the shape check rejects the
  # version for the whitespace — while TrimSpace/Trim() strip
  # newlines on both ends. Fold newlines to spaces first, so the
  # sed trim sees them; an interior newline becomes a space and
  # is still rejected by the shape check below.
  VERSION="$(printf '%s' "$VERSION" | tr '\n' ' ' | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')"
  if [ -z "$VERSION" ]; then
    echo "Error: invalid version '$VERSION' — use a plain version number like 1.0.0."
    exit 1
  fi
  case "$VERSION" in
    v*|V*) _version_num="${VERSION#?}" ;;
    *) _version_num="$VERSION" ;;
  esac
  if [ -z "$_version_num" ]; then
    echo "Error: invalid version '$VERSION' — use a plain version number like 1.0.0."
    exit 1
  fi
  case "$_version_num" in
    v*|V*)
      echo "Error: invalid version '$VERSION' — use a plain version number like 1.0.0."
      exit 1
      ;;
    *[[:space:]/\\]*)
      echo "Error: invalid version '$VERSION' — use a plain version number like 1.0.0."
      exit 1
      ;;
  esac
  if ! printf '%s' "$_version_num" | grep -Eq '^[0-9]+(\.[0-9]+)*([-+][0-9A-Za-z.-]+)?$'; then
    echo "Error: invalid version '$VERSION' — use a plain version number like 1.0.0."
    exit 1
  fi
  VERSION="v$_version_num"
fi

# A leading ~ in --install-dir is the user's home, not a directory
# literally named ~.
case "$INSTALL_DIR" in
  "~"|"~/"*) INSTALL_DIR="$HOME${INSTALL_DIR#\~}" ;;
  "~"*)
    # C2-L3: ~user/ is that user's home (the Go side resolves the
    # same shape in ExpandHome). getent answers it on Linux;
    # macOS answers the same question with dscl. An unresolvable
    # user fails loudly here instead of installing into a junk
    # directory literally named ~user under the current directory.
    _tilde_user="${INSTALL_DIR#\~}"
    _tilde_user="${_tilde_user%%/*}"
    case "$_tilde_user" in
      ""|*[!a-zA-Z0-9_.-]*)
        echo "Error: bad user '$_tilde_user' in --install-dir '$INSTALL_DIR' — expected ~user[/...] with a plain username."
        exit 1
        ;;
    esac
    _tilde_home=""
    # The `|| true` matters: with `set -euo pipefail` a failing
    # lookup (getent exits 2 for an unknown user) would kill the
    # script silently here, before the loud error below runs.
    if command -v getent >/dev/null 2>&1; then
      _tilde_home="$(getent passwd "$_tilde_user" 2>/dev/null | cut -d: -f6 || true)"
    elif command -v dscl >/dev/null 2>&1; then
      _tilde_home="$(dscl . -read "/Users/$_tilde_user" NFSHomeDirectory 2>/dev/null | awk '{print $2}' || true)"
    fi
    if [ -z "$_tilde_home" ]; then
      echo "Error: no such user '$_tilde_user' — cannot expand '~$_tilde_user' in --install-dir."
      exit 1
    fi
    INSTALL_DIR="$_tilde_home${INSTALL_DIR#\~$_tilde_user}"
    ;;
esac

# C2-L2: strip trailing slashes from the install dir (install.ps1
# does the same with TrimEnd). With --install-dir /tmp/foo/, the
# stage would land at /tmp/foo/.tmp instead of the sibling
# /tmp/foo.tmp the uninstall expects, the PATH line would carry
# the slash so uninstall never matches it, and a reinstall would
# append a duplicate PATH block. The root "/" itself keeps its
# slash.
while [ "${#INSTALL_DIR}" -gt 1 ] && [ "${INSTALL_DIR%/}" != "$INSTALL_DIR" ]; do
  INSTALL_DIR="${INSTALL_DIR%/}"
done

# C3-M1: refuse an install dir `aixfy uninstall` can never remove.
# isSafeToRemove (pkg/commands/uninstall.go) refuses an empty,
# relative, or filesystem-root path, $HOME itself, and any ancestor
# of home — so installing there would scatter the tool tree into a
# dir the tool can never uninstall (and --install-dir ~ is an easy
# mistake for "the default location"). /tmp and /var/tmp pass that
# guard, which is worse: a later uninstall would RemoveAll the
# whole shared temp dir. Refuse them here too, before anything is
# staged or downloaded.
# C4-M1: canonicalise the install dir before the guard below.
# canonical_install_dir <path>: resolve "." and ".." segments
# lexically, without touching the filesystem, so the guard sees
# the dir the install would actually land in — $HOME/.., $HOME/.
# and $HOME/x/../.. used to pass the literal comparisons and
# scatter the tool tree into an ancestor of home, home itself,
# and the filesystem root. Pure shell, so it also works where
# realpath -m is unavailable (macOS ships a BSD realpath with
# no -m — see resolve_install_path); a realpath -m pass
# afterwards additionally resolves symlinks where GNU realpath
# exists (e.g. /tmp -> /private/tmp on macOS).
canonical_install_dir() {
  local _p="$1" _seg _old_ifs="$IFS" _joined _i _n
  local _parts=() _clean=()
  # noglob: a dir name carrying glob characters must split
  # literally, not expand against the working directory.
  set -f
  IFS='/'
  _parts=($_p)
  IFS="$_old_ifs"
  set +f
  # Index-based loop and append: expanding an empty array under
  # `set -u` is a fatal "unbound variable" on bash 3.2 (stock
  # macOS /bin/bash) -- "${arr[@]}" on an empty array only became
  # safe in bash 4.4, so this function must never do it.
  _i=0
  _n="${#_parts[@]}"
  while [ "$_i" -lt "$_n" ]; do
    _seg="${_parts[$_i]}"
    case "$_seg" in
      ""|".") ;;
      "..")
        # Pop the last kept segment; past the root there is
        # nothing to pop, so ".." above "/" stays "/".
        if [ "${#_clean[@]}" -gt 0 ]; then
          unset "_clean[$((${#_clean[@]} - 1))]"
        fi
        ;;
      *) _clean[${#_clean[@]}]="$_seg" ;;
    esac
    _i=$((_i + 1))
  done
  if [ "${#_clean[@]}" -eq 0 ]; then
    printf '%s' "/"
  else
    _joined="$(IFS=/; printf '%s' "${_clean[*]}")"
    printf '%s' "/$_joined"
  fi
}

if [ "${INSTALL_DIR#/}" = "$INSTALL_DIR" ]; then
  echo "Error: refusing to install into '$INSTALL_DIR' — --install-dir must be an absolute path (a relative install can never be uninstalled: aixfy uninstall refuses relative paths)."
  exit 1
fi

# C5-M2: resolve_path_symlinks <abs-path>: resolve every symlink
# component of an absolute path, without realpath (macOS ships a
# BSD realpath with no -m, so the shell resolver is the portable
# path there). canonical_install_dir is purely lexical, so it
# cannot do this: $HOME/link (→ a shared temp dir) canonicalises
# to $HOME/link and passes the guard, and $HOME/link/../evil
# canonicalises to $HOME/evil while the filesystem resolves it
# through the link. This walks the path segment by segment,
# following each symlink it meets — including ".." segments,
# which pop against the already-resolved prefix, so they resolve
# through the link too. readlink (BSD and GNU both) reads one
# link; a relative target resolves against the link's parent.
# A symlink loop (or a link readlink cannot read) fails closed
# instead of returning an unverified path.
resolve_path_symlinks() {
  local _todo="$1" _stack="" _seg _rest _target _resolved _guard=0
  if ! command -v readlink >/dev/null 2>&1; then
    echo "Error: cannot resolve symlinks in '$_todo' — readlink is not on PATH, so the install dir cannot be verified." >&2
    return 1
  fi
  # Strip a leading slash: the first segment is empty and skipped.
  _todo="${_todo#/}"
  while [ -n "$_todo" ]; do
    _guard=$((_guard + 1))
    if [ "$_guard" -gt 500 ]; then
      echo "Error: too many symlink hops while resolving '$1' — the path may contain a symlink loop." >&2
      return 1
    fi
    _seg="${_todo%%/*}"
    if [ "$_todo" = "$_seg" ]; then _rest=""; else _rest="${_todo#*/}"; fi
    case "$_seg" in
      ""|".") _todo="$_rest"; continue ;;
      "..")
        # Pop the last resolved segment; past the root there is
        # nothing to pop.
        case "$_stack" in
          */*) _stack="${_stack%/*}" ;;
          *) _stack="" ;;
        esac
        _todo="$_rest"
        continue
        ;;
    esac
    if [ -n "$_stack" ]; then _stack="$_stack/$_seg"; else _stack="$_seg"; fi
    _resolved="/$_stack"
    if [ -L "$_resolved" ]; then
      _target="$(readlink "$_resolved" 2>/dev/null || true)"
      if [ -z "$_target" ]; then
        echo "Error: cannot read the symlink at '$_resolved' while resolving '$1'." >&2
        return 1
      fi
      # Drop the link component, then queue its target (plus
      # whatever is left) for the same segment-by-segment walk —
      # a target carrying ".." or a further link resolves
      # against the resolved prefix, not lexically.
      case "$_stack" in
        */*) _stack="${_stack%/*}" ;;
        *) _stack="" ;;
      esac
      case "$_target" in
        /*)
          _stack=""
          _target="${_target#/}"
          ;;
      esac
      if [ -n "$_rest" ]; then _todo="$_target/$_rest"; else _todo="$_target"; fi
    else
      _todo="$_rest"
    fi
  done
  if [ -n "$_stack" ]; then printf '%s' "/$_stack"; else printf '%s' "/"; fi
}

# resolve_install_path <path>: the fully resolved absolute form
# of a path for the guard below — lexical "." / ".." first, then
# symlinks via realpath -m where it exists, else via
# resolve_path_symlinks (C5-M2). The lexical pass runs only on
# the realpath branch: realpath -m resolves ".." through links
# itself, while the no-realpath branch must feed the RAW path to
# the resolver (a lexical pass first would collapse link/../evil
# to /evil's sibling before the link was ever seen).
# realpath -m is GNU-only, so its presence must be PROBED, not
# assumed from `command -v realpath`: the realpath macOS has
# shipped since Ventura (BSD, /bin/realpath) takes only -q, so
# `realpath -m` fails with "illegal option -- m" — and the old
# `|| printf` fallback then silently returned the LEXICAL path,
# so on macOS every guard compared unresolved spellings and a
# symlinked install dir into $TMPDIR passed the shared-temp
# check (CI run 47472736580). `realpath -m /` succeeds only for
# a GNU realpath; anything else takes the shell resolver.
resolve_install_path() {
  if command -v realpath >/dev/null 2>&1 && realpath -m / >/dev/null 2>&1; then
    local _lex
    _lex="$(canonical_install_dir "$1")"
    realpath -m "$_lex" 2>/dev/null || printf '%s' "$_lex"
  else
    resolve_path_symlinks "$1"
  fi
}

_home_no_slash="$HOME"
while [ "${#_home_no_slash}" -gt 1 ] && [ "${_home_no_slash%/}" != "$_home_no_slash" ]; do _home_no_slash="${_home_no_slash%/}"; done
# The guard compares canonical forms on both sides: the install
# dir (above) and home (here), each resolved through realpath -m
# where available so a symlinked spelling is caught too — and
# through resolve_path_symlinks where realpath -m is unavailable
# (C5-M2: macOS ships a BSD realpath with no -m, and the lexical
# canonicaliser cannot see through a link).
_resolved_install_dir="$(resolve_install_path "$INSTALL_DIR")" || { echo "Error: cannot verify the install dir '$INSTALL_DIR' — refusing to install into a path whose symlinks cannot be resolved."; exit 1; }
_resolved_home="$(resolve_install_path "$_home_no_slash")" || { echo "Error: cannot verify your home directory '$_home_no_slash' — refusing to install into a path whose symlinks cannot be resolved."; exit 1; }
if [ "$_resolved_install_dir" = "/" ] || [ "$_resolved_install_dir" = "$_resolved_home" ]; then
  echo "Error: refusing to install into '$INSTALL_DIR' — aixfy uninstall can never remove \$HOME, the filesystem root, or an ancestor of home; pick a directory under your home (the default is \$HOME/.aixfy)."
  exit 1
fi
# C5-L2: system directories themselves are refused too — the
# installer is per-user, no sudo, yet --install-dir /usr/local
# used to scatter the tool tree into /usr/local, and a later
# `aixfy uninstall` would RemoveAll the whole system tree. Only
# the system dir ITSELF is refused (exact equality, never a
# prefix match): a deliberate system-wide install into a
# subdirectory such as /usr/local/aixfy stays allowed, and
# uninstall refuses the bare system dirs the same way
# (isSafeToRemove in pkg/commands/uninstall.go).
# This runs BEFORE the ancestor-of-home check below: a system
# dir that is also an ancestor of home — /var, /private/var and
# /private on macOS, where the temp home lives under /var — is
# refused with the more specific system-dir reason, which is
# what the C5-L2/C6-L1 tests assert on every OS.
# C6-L1: /private and /private/var too — on macOS /var is a
# symlink to /private/var, so the guard compares the RESOLVED
# dir (/private/var) and the /var entry never matched it, while
# the Go side (isSystemRoot) already refused /private/var: an
# install there succeeded and a later uninstall refused it
# outright. /private itself was in neither list, so both sides
# allowed an install directly into it. /private/etc is the same
# defect for /etc (a symlink to private/etc on macOS): the
# resolved dir never matched the /etc entry.
for _sys in /usr /usr/local /opt /var /etc /bin /sbin /lib /lib64 /System /Library /private /private/var /private/etc; do
  if [ "$_resolved_install_dir" = "$_sys" ]; then
    echo "Error: refusing to install into '$INSTALL_DIR' — it is a system directory, and aixfy uninstall would delete everything in it; pick a directory under your home (the default is \$HOME/.aixfy), or a subdirectory of the system dir (e.g. /usr/local/aixfy)."
    exit 1
  fi
done
# An ancestor of home: home starts with the install dir + "/".
# (Quoted prefix removal, not a case pattern, so a dir name
# carrying glob characters still compares literally.)
_rest="${_resolved_home#"$_resolved_install_dir"/}"
if [ "$_rest" != "$_resolved_home" ]; then
  echo "Error: refusing to install into '$INSTALL_DIR' — it is an ancestor of your home directory ($_home_no_slash), and aixfy uninstall can never remove it; pick a directory under your home (the default is \$HOME/.aixfy)."
  exit 1
fi
# Shared temp dirs pass the uninstall guard (they are not home or
# an ancestor of it), so an uninstall there would delete the whole
# shared directory. Refuse them, in their literal spellings and —
# in resolved form (/tmp is a symlink to /private/tmp on macOS,
# and /var/tmp resolves to /private/var/tmp the same way).
# C4-L3: the list used to be only the three literals — $TMPDIR
# (a per-user temp dir on macOS, an override on Linux) and
# /dev/shm (a shared tmpfs) were accepted, while install.ps1
# refuses $TEMP/$TMP. Refuse both here too.
_shared_tmpdir=""
if [ -n "${TMPDIR:-}" ]; then
  _shared_tmpdir="$(resolve_install_path "$TMPDIR")" || { echo "Error: cannot verify \$TMPDIR '$TMPDIR' — refusing to install into a path whose symlinks cannot be resolved."; exit 1; }
fi
for _shared in /tmp /var/tmp /private/tmp /private/var/tmp /dev/shm; do
  if [ "$_resolved_install_dir" = "$_shared" ]; then
    echo "Error: refusing to install into '$INSTALL_DIR' — it is a shared temp directory, and aixfy uninstall would delete everything in it; pick a directory under your home (the default is \$HOME/.aixfy)."
    exit 1
  fi
done
# C5-L1: $TMPDIR is compared as a single quoted word, not spliced
# into the loop list — a $TMPDIR containing a space used to be
# word-split there ("/tmp/my dir" became "/tmp/my" and "dir"),
# so installing into exactly $TMPDIR proceeded.
if [ -n "$_shared_tmpdir" ] && [ "$_resolved_install_dir" = "$_shared_tmpdir" ]; then
  echo "Error: refusing to install into '$INSTALL_DIR' — it is a shared temp directory, and aixfy uninstall would delete everything in it; pick a directory under your home (the default is \$HOME/.aixfy)."
  exit 1
fi

# C2-L1: token order matches `aixfy upgrade` (and the gh CLI):
# GH_TOKEN wins over GITHUB_TOKEN. Fold them into one variable
# here so the download helpers below need no change.
GITHUB_TOKEN="${GH_TOKEN:-${GITHUB_TOKEN:-}}"

OS="$(uname -s)"
ARCH="$(uname -m)"
case "$OS" in
  Linux) OS_NAME="linux" ;;
  Darwin) OS_NAME="apple-darwin" ;;
  *) echo "Error: unsupported OS '$OS' — this script installs on Linux and macOS; on Windows use install.ps1."; exit 1 ;;
esac
case "$ARCH" in
  x86_64|amd64) ARCH_NAME="x86_64" ;;
  arm64|aarch64) ARCH_NAME="arm64" ;;
  *) echo "Error: unsupported architecture '$ARCH' — no AIXFY release for it."; exit 1 ;;
esac
ARCHIVE="AIXFY-$ARCH_NAME-$OS_NAME.zip"
TOOLS_ARCHIVE=""

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "Error: '$1' is required but not installed or not on PATH."
    exit 1
  fi
}
# C7-L5: unzip is only ever invoked on the download path
# (check_zip_size and the two extractions below), and mktemp is
# not invoked anywhere in this script — so neither may be
# required up front: the --from-dir install (local dist tree,
# the air-gapped path) copies files with cp and never touches a
# zip, yet used to fail here on a minimal machine that lacks
# them. curl already had the conditional treatment; unzip gets
# it too, and the mktemp requirement is dropped outright.
if [ -z "$FROM_DIR" ]; then
  need curl
  need unzip
fi

sha256_file() {
  # Hash via stdin, not via the filename: sha256sum prefixes its
  # line with a backslash when the filename contains one, which
  # would leak into the hash and fail every checksum check for an
  # install dir containing a backslash (same reason
  # scripts/release.sh hashes this way).
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum < "$1" | awk '{print $1}'
  else
    shasum -a 256 < "$1" | awk '{print $1}'
  fi
}

# read_sha256_sum <file>: the first field of a .sha256 file,
# with any trailing CR stripped (C6-L6): `awk '{print $1}'` on
# a bare-hash CRLF file (`<hash>\r\n`) returns the hash WITH the
# `\r` attached, so verify_checksum refused a perfectly good
# download with "SHA-256 mismatch" — while the two-field form
# (`<hash>  <file>\r\n`) was unaffected, because $1 was clean
# there. install.ps1 trims the same way (Test-Checksum compares
# against $Expected.Trim()).
read_sha256_sum() {
  awk '{sub(/\r$/,""); print $1}' "$1"
}

# verify_checksum <file> <expected-sha256-or-empty> <label>: refuse an
# unverified download unless --force was given (same rule as
# `aixfy upgrade`).
verify_checksum() {
  local file="$1" expected="$2" label="$3"
  if [ -z "$expected" ]; then
    if $FORCE; then
      echo "Warning: no checksum for $label — installing UNVERIFIED because --force was given."
      return 0
    fi
    echo "Error: no checksum found for $label — refusing to install an unverified download. Re-run with --force to install it anyway."
    exit 1
  fi
  local actual
  actual=$(sha256_file "$file")
  if [ "$actual" != "$expected" ]; then
    echo "Error: SHA-256 mismatch for $label: expected $expected, got $actual."
    exit 1
  fi
}

# github_api <path>: GET the GitHub API, with a token when one is set
# (the repo is private). C3-L2: a hung connection used to hang the
# install forever (curl has no timeout by default) — bound the
# small API calls at 30s, mirroring upgrade's 30s httpClient.
# C5-L6: capped at 10 MiB like github_small — the release JSON
# was the one small download with no size cap, and an unbounded
# body would stream into the install for the whole 30 s.
# C8R4-02: the HTTP status is recorded in GITHUB_API_STATUS (000
# when the request never reached GitHub) — the callers need it to
# tell "no such release" (404) from an auth failure (401/403),
# which used to be conflated into one "is the repo private?"
# message. The body still goes to stdout and the exit code is
# still curl's, so the `if ! github_api ...` call sites are
# unchanged: curl writes the body to a temp file and -w prints
# the status, which is captured here instead of landing in the
# release JSON.
github_api() {
  GITHUB_API_STATUS=000
  local _tmp _code _rc
  _tmp="$(mktemp)" || return 1
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    _code=$(curl -fsSL --connect-timeout 30 --max-time 30 --max-filesize 10485760 -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/vnd.github+json" -o "$_tmp" -w '%{http_code}' "https://api.github.com$1"); _rc=$?
  else
    _code=$(curl -fsSL --connect-timeout 30 --max-time 30 --max-filesize 10485760 -H "Accept: application/vnd.github+json" -o "$_tmp" -w '%{http_code}' "https://api.github.com$1"); _rc=$?
  fi
  GITHUB_API_STATUS="${_code:-000}"
  if [ -s "$_tmp" ]; then cat "$_tmp"; fi
  rm -f "$_tmp"
  return "$_rc"
}

# github_fetch_error <primary-status> <mirror-status> <notfound-msg> <auth-msg>:
# the error for a release lookup that failed on both repos
# (C8R4-02). A 404 on both means the release/tag does not exist —
# say so plainly: a token cannot help, and the old "is the repo
# private?" hint sent the user chasing auth for a mistyped
# version. A 401/403 on either keeps the token hint; anything
# else names the statuses so a network failure is diagnosable.
github_fetch_error() {
  local _primary="$1" _mirror="$2" _notfound="$3" _auth="$4"
  if [ "$_primary" = "404" ] && [ "$_mirror" = "404" ]; then
    echo "Error: $_notfound"
  elif [ "$_primary" = "401" ] || [ "$_primary" = "403" ] || [ "$_mirror" = "401" ] || [ "$_mirror" = "403" ]; then
    echo "Error: $_auth"
  else
    echo "Error: could not reach the GitHub release API (HTTP $_primary / $_mirror) — check the network and try again."
  fi
}

# github_asset <api-asset-url> <dest>: download a release asset. The
# API URL (not browser_download_url) works for private repos with a
# token; the octet-stream Accept header makes GitHub return the file
# bytes instead of JSON metadata. C3-L2: bound the (up to ~300 MB)
# downloads at 30 minutes, mirroring upgrade's httpDownloadClient
# — 30s would be far too short for the tools archive on a slow
# connection, but a hung connection must still fail instead of
# blocking forever. C4-L5: cap the download at 2 GiB, matching
# upgrade's maxArchiveDownloadBytes — a compromised release or a
# hostile mirror serving an unbounded body used to fill the disk
# before the checksum was ever checked. (curl's --max-filesize
# only bites when the server sends Content-Length — the same
# limitation the upgrade's old check had — so it is a bound, not
# a streaming cap.)
github_asset() {
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    curl -fL --connect-timeout 30 --max-time 1800 --max-filesize 2147483648 -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/octet-stream" -o "$2" "$1"
  else
    curl -fL --connect-timeout 30 --max-time 1800 --max-filesize 2147483648 -H "Accept: application/octet-stream" -o "$2" "$1"
  fi
}

# file_size_bytes <path>: portable byte count on macOS and Linux.
file_size_bytes() {
  if [ -f "$1" ]; then
    wc -c < "$1" | tr -d '[:space:]'
  else
    echo 0
  fi
}

# probe_content_length <url>: best-effort Content-Length (bytes) via HEAD.
probe_content_length() {
  local _url="$1" _len=""
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    _len=$(curl -fsSIL --connect-timeout 15 --max-time 15 -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/octet-stream" -w '%{size_download}' -o /dev/null "$_url" 2>/dev/null || true)
    _len=$(curl -fsSIL --connect-timeout 15 --max-time 15 -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/octet-stream" "$_url" 2>/dev/null | tr -d '\r' | awk 'tolower($1)=="content-length:"{v=$2} END{print v+0}')
  else
    _len=$(curl -fsSIL --connect-timeout 15 --max-time 15 -H "Accept: application/octet-stream" "$_url" 2>/dev/null | tr -d '\r' | awk 'tolower($1)=="content-length:"{v=$2} END{print v+0}')
  fi
  echo "${_len:-0}"
}

# download_parallel_ui <bin_name> <bin_url> <bin_dest> <tools_name> <tools_url> <tools_dest>
# Downloads both release archives simultaneously while displaying a polished
# live progress table (file name, bar + %, downloaded/total MB, speed MB/s).
download_parallel_ui() {
  local b_name="$1" b_url="$2" b_dest="$3"
  local t_name="$4" t_url="$5" t_dest="$6"
  local b_tot t_tot b_pid t_pid b_rc=0 t_rc=0
  b_tot=$(probe_content_length "$b_url")
  t_tot=$(probe_content_length "$t_url")

  if [ -n "${GITHUB_TOKEN:-}" ]; then
    curl -fsSL --connect-timeout 30 --max-time 1800 --max-filesize 2147483648 -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/octet-stream" -o "$b_dest" "$b_url" &
    b_pid=$!
    curl -fsSL --connect-timeout 30 --max-time 1800 --max-filesize 2147483648 -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/octet-stream" -o "$t_dest" "$t_url" &
    t_pid=$!
  else
    curl -fsSL --connect-timeout 30 --max-time 1800 --max-filesize 2147483648 -H "Accept: application/octet-stream" -o "$b_dest" "$b_url" &
    b_pid=$!
    curl -fsSL --connect-timeout 30 --max-time 1800 --max-filesize 2147483648 -H "Accept: application/octet-stream" -o "$t_dest" "$t_url" &
    t_pid=$!
  fi

  local start_ts prev_ts now_ts b_prev=0 t_prev=0 b_cur=0 t_cur=0 b_spd=0 t_spd=0
  start_ts=$(date +%s)
  prev_ts=$start_ts

  if [ -t 1 ]; then
    printf "  %s%-28s %-29s %19s %11s%s\n" "$C_CYAN" "File" "Progress" "Size" "Speed" "$C_RESET"
    printf "  %s------------------------------------------------------------------------------------------%s\n" "$C_GRAY" "$C_RESET"
    printf "\n\n"
  else
    info "Downloading $b_name and $t_name in parallel ..."
  fi

  render_row() {
    local name="$1" cur="$2" tot="$3" spd="$4" alive="$5"
    awk -v n="$name" -v c="$cur" -v t="$tot" -v s="$spd" -v a="$alive" -v cg="$C_GREEN" -v cc="$C_CYAN" -v cr="$C_RESET" 'BEGIN {
      w = 22
      cm = c / 1048576.0
      sm = s / 1048576.0
      if (t > 0) {
        tm = t / 1048576.0
        pct = (c * 100.0) / t
        if (pct > 100.0) pct = 100.0
        if (a == 0) pct = 100.0
        f = int((pct / 100.0) * w)
        sz = sprintf("%6.2f / %6.2f MB", cm, tm)
      } else {
        pct = (a == 0) ? 100.0 : 0.0
        f = (a == 0) ? w : 0
        sz = sprintf("%6.2f /    -- MB", cm)
      }
      bar = ""
      for (i = 0; i < f; i++) bar = bar "#"
      for (i = f; i < w; i++) bar = bar "-"
      col = (a == 0) ? cg : cc
      if (length(n) > 28) n = substr(n, 1, 25) "..."
      printf "  %s%-28s [%s] %5.1f%%  %19s %6.2f MB/s%s\n", col, n, bar, pct, sz, sm, cr
    }'
  }

  while kill -0 "$b_pid" 2>/dev/null || kill -0 "$t_pid" 2>/dev/null; do
    sleep 0.25
    now_ts=$(date +%s)
    dt=$((now_ts - prev_ts))
    b_cur=$(file_size_bytes "$b_dest")
    t_cur=$(file_size_bytes "$t_dest")
    if [ "$dt" -ge 1 ]; then
      b_spd=$(( (b_cur - b_prev) / dt ))
      t_spd=$(( (t_cur - t_prev) / dt ))
      [ "$b_spd" -lt 0 ] && b_spd=0
      [ "$t_spd" -lt 0 ] && t_spd=0
      b_prev=$b_cur
      t_prev=$t_cur
      prev_ts=$now_ts
    fi
    if [ -t 1 ]; then
      printf "\033[2A"
      b_alive=0; kill -0 "$b_pid" 2>/dev/null && b_alive=1
      t_alive=0; kill -0 "$t_pid" 2>/dev/null && t_alive=1
      render_row "$b_name" "$b_cur" "$b_tot" "$b_spd" "$b_alive"
      render_row "$t_name" "$t_cur" "$t_tot" "$t_spd" "$t_alive"
    fi
  done

  wait "$b_pid" || b_rc=$?
  wait "$t_pid" || t_rc=$?
  end_ts=$(date +%s)
  total_dt=$((end_ts - start_ts))
  [ "$total_dt" -lt 1 ] && total_dt=1
  b_cur=$(file_size_bytes "$b_dest")
  t_cur=$(file_size_bytes "$t_dest")
  b_spd=$((b_cur / total_dt))
  t_spd=$((t_cur / total_dt))

  if [ -t 1 ]; then
    printf "\033[2A"
  fi
  render_row "$b_name" "$b_cur" "${b_tot:-$b_cur}" "$b_spd" 0
  render_row "$t_name" "$t_cur" "${t_tot:-$t_cur}" "$t_spd" 0

  if [ "$b_rc" -ne 0 ]; then
    echo "Error: failed to download $b_name (curl exit $b_rc)."
    exit 1
  fi
  if [ "$t_rc" -ne 0 ]; then
    echo "Error: failed to download $t_name (curl exit $t_rc)."
    exit 1
  fi
}

# latest_tag_from_web <repo>: resolve the latest release tag via GitHub's
# web redirect (avoids the 60 req/hr unauthenticated GitHub API rate limit).
latest_tag_from_web() {
  local _repo="$1" _final_url _tag
  _final_url=$(curl -fsSL --connect-timeout 30 --max-time 30 -o /dev/null -w '%{url_effective}' -H "User-Agent: aixfy-installer" "https://github.com/$_repo/releases/latest" 2>/dev/null) || return 1
  case "$_final_url" in
    */releases/tag/*)
      _tag="${_final_url##*/releases/tag/}"
      _tag="${_tag%%[?#]*}"
      if [ -n "$_tag" ]; then
        printf '%s' "$_tag"
        return 0
      fi
      ;;
  esac
  return 1
}

# github_small <api-asset-url> <dest>: the small downloads — the
# .sha256 files, the manifest and its .sig. C4-L4: these used to
# share github_asset's 1800 s archive timeout, so a hung
# connection on a few-KB file stalled the install for up to 30
# minutes; they get the 30 s bound `aixfy upgrade` uses for the
# same small requests (its 30s httpClient). C4-L5: capped at
# 10 MiB, matching upgrade's release-JSON cap — a checksum or a
# manifest is kilobytes, never megabytes.
github_small() {
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    curl -fsSL --connect-timeout 30 --max-time 30 --max-filesize 10485760 -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/octet-stream" -o "$2" "$1"
  else
    curl -fsSL --connect-timeout 30 --max-time 30 --max-filesize 10485760 -H "Accept: application/octet-stream" -o "$2" "$1"
  fi
}

# check_zip_size <zip> <label>: refuse an archive whose total
# uncompressed size exceeds the 1 GiB utils.Unzip cap (C4-L5) —
# plain `unzip -q -o` has no such cap, so a zip bomb would expand
# without bound before anything is checked. The total comes from
# `unzip -l`'s footer line; an unreadable total fails closed.
# MAX_UNZIP_BYTES is a variable (default 1 GiB) so tests can pin
# the refusal with a small cap instead of a gigabyte of fixtures.
MAX_UNZIP_BYTES="${MAX_UNZIP_BYTES:-1073741824}"
check_zip_size() {
  local zip="$1" label="$2" total
  total="$(unzip -l "$zip" 2>/dev/null | tail -n 1 | awk '{print $1}')"
  case "$total" in
    ''|*[!0-9]*)
      echo "Error: could not read the uncompressed size of $label — refusing to extract an unverified archive."
      exit 1
      ;;
  esac
  if [ "$total" -gt "$MAX_UNZIP_BYTES" ]; then
    echo "Error: refusing to extract $label — its uncompressed size ($total bytes) exceeds the $MAX_UNZIP_BYTES-byte limit."
    exit 1
  fi
}

# asset_url <release-json-file> <asset-name>: the API URL of an asset,
# or empty when the release has no such asset.
asset_url() {
  # The file path and asset name travel as argv, never interpolated
  # into the Python source: a quote in the install path (e.g. an
  # --install-dir like ~/My 'Dir'/aixfy) used to break out of the
  # string literal and kill the lookup, reporting the asset missing.
  python3 -c "import json,sys; d=json.load(open(sys.argv[1])); print(next((a['url'] for a in d.get('assets',[]) if a['name']==sys.argv[2]),''))" "$1" "$2" 2>/dev/null \
    || {
      # No python3: grep the JSON. The old fallback only matched when
      # "url" came before "name" on the same line, so it failed on
      # pretty-printed API responses (one field per line) and on any
      # response listing "name" first - and then reported the asset as
      # missing. Flatten the newlines first, then try both field
      # orders within one asset object.
      flat=$(tr -d '\n' < "$1")
      url=$(printf '%s' "$flat" | grep -o "\"url\": *\"[^\"]*\"[^}]*\"name\": *\"$2\"" | head -n 1 | sed -E 's/.*"url": *"([^"]*)".*/\1/')
      if [ -z "$url" ]; then
        url=$(printf '%s' "$flat" | grep -o "\"name\": *\"$2\"[^}]*\"url\": *\"[^\"]*\"" | head -n 1 | sed -E 's/.*"url": *"([^"]*)".*/\1/')
      fi
      printf '%s' "$url"
    }
}

# is_valid_jar_file <path>: a jar is a zip archive — it must be
# non-empty and start with the "PK" zip signature (a local-file
# header PK\x03\x04, or the empty-archive end record PK\x05\x06).
# Cheap and dependency-free: it needs no unzip/jar/JDK at install
# time (a JDK is not guaranteed yet), and it closes the shapes
# the --from-dir gate used to miss — a zero-byte jar from an
# interrupted copy, and a garbage-content jar (C8R8-02). It does
# not prove the zip is undamaged past the header; the manifest
# hash check (download path / manifest-carrying dist) and the
# R-22 doctor gate below are the deeper checks.
is_valid_jar_file() {
  [ -s "$1" ] || return 1
  [ "$(head -c 2 -- "$1" 2>/dev/null)" = "PK" ]
}

# is_deep_valid_jar_file <path>: full zip validity, not just the
# 2-byte "PK" prefix — the whole central directory must parse
# and every entry's CRC must check out (C8R10-01). A PK-header
# garbage body passes is_valid_jar_file above, so the jars that
# need this get it in the --from-dir gate, before any copy
# happens. python3's zipfile is the reader: it also accepts a
# valid empty zip, which `unzip -t` warns on (exit 1) — and a
# valid empty zip is a legal jar shape the gate must not refuse.
# Without python3 there is no deep check here: the 2-byte verdict
# stands, and doctor's deep check at the R-22 gate below is the
# backstop (C8R11-01) — doctor deep-checks the same jars (every own
# jar, every runtime/ jar and every bundled AAR; see checkToolJars),
# so a corrupt one of those is still refused, just later.
is_deep_valid_jar_file() {
  is_valid_jar_file "$1" || return 1
  if command -v python3 >/dev/null 2>&1; then
    python3 -c 'import sys, zipfile
try:
    z = zipfile.ZipFile(sys.argv[1])
    sys.exit(1 if z.testzip() else 0)
except Exception:
    sys.exit(1)' "$1" 2>/dev/null
  else
    return 0
  fi
}

# check_stage_symlinks: fail loudly when the extracted stage holds
# any symlink (C3-L5). Plain `unzip -q -o` restores symlink entries
# from a release archive, and the stage is copied into place with
# `cp -R` — so without this check a symlinked tool file would land
# in the install, where no hash check covers it (only
# manifest-listed jars are hash-checked; doctor validity-checks
# the runtime/ jars and bundled AARs, so a symlinked jar with a
# garbage body is caught, but a symlinked non-jar tool file, or
# a valid jar with wrong content outside the manifest, is never
# examined). The trap removes
# $STAGE on exit, so refusing here leaves nothing behind.
check_stage_symlinks() {
  local links
  links="$(find "$STAGE" -type l -print 2>/dev/null || true)"
  if [ -n "$links" ]; then
    echo "Error: refusing to install — the release archive contains symlinks, which the installer never installs:"
    printf '%s\n' "$links"
    exit 1
  fi
}

# C4-L6: serialise installs into the same dir. Two concurrent
# runs used to share one $STAGE ("$INSTALL_DIR.tmp"): the second
# one's startup `rm -rf` wiped the first one's in-progress
# download/copy, and the first one's exit trap deleted the stage
# out from under the second. The lock is a directory next to the
# install root (mkdir is atomic), holding the owner's pid so a
# lock left by a crashed run can be recognised as stale and
# stolen — a live owner refuses loudly instead. `aixfy upgrade`
# already serialises the same way on upgrade.lock.
# C5-L4 concurrency contract: this lock serialises install-vs-
# install only. Install-vs-upgrade and install-vs-build are
# covered by probes, not by a shared lock — the installer probes
# upgrade.lock and live build markers before taking its lock
# (probe_other_mutators), `aixfy upgrade` probes this lock before
# fetching, and `aixfy uninstall` refuses while any of the three
# is held. What the probes do NOT cover: two mutators started at
# the same instant can both pass their probes before either takes
# its lock, and uninstall takes no lock of its own, so an install
# started after uninstall's check can still race the removal.
# The probes catch sequential overlap, not a simultaneous start.
# _lock_mtime <path>: epoch mtime of a file/dir, or 0 when it
# cannot be read. Linux stat -c %Y first, macOS stat -f %m second.
_lock_mtime() {
  local _m
  _m="$(stat -c %Y "$1" 2>/dev/null || true)"
  if [ -n "$_m" ]; then printf '%s' "$_m"; return 0; fi
  _m="$(stat -f %m "$1" 2>/dev/null || true)"
  if [ -n "$_m" ]; then printf '%s' "$_m"; return 0; fi
  printf '0'
}

# _lock_pid: the owner pid recorded in the install lock (first
# line of the pid file — the file also carries an epoch timestamp
# on the second line, C5-M1), or empty when the file is missing,
# empty, or unparseable.
_lock_pid() {
  local _p
  _p="$(sed -n '1p' "$INSTALL_LOCK_DIR/pid" 2>/dev/null || true)"
  case "$_p" in
    ''|*[!0-9]*) printf '' ;;
    *) printf '%s' "$_p" ;;
  esac
}

# _lock_age: age of the install lock dir in seconds. 0 when the
# time cannot be read — which reads as "fresh", i.e. held: failing
# open would steal a lock whose age is unknown.
_lock_age() {
  local _now _mtime
  _now="$(date +%s 2>/dev/null || printf '0')"
  _mtime="$(_lock_mtime "$INSTALL_LOCK_DIR")"
  if [ "$_now" -gt 0 ] && [ "$_mtime" -gt 0 ] && [ "$_now" -ge "$_mtime" ]; then
    printf '%s' "$((_now - _mtime))"
  else
    printf '0'
  fi
}

# probe_other_mutators: refuse while an upgrade or a build is
# mutating this install (C5-L4). The upgrade lock lives in the
# install root (the AIXFY home dir in portable mode) and the
# build markers too; a stale (dead-pid) lock or marker never
# blocks the install. This is a probe, not a global lock: the
# upgrade probes the install lock the same way, and uninstall
# refuses while either lock is held — but two mutators started
# at the same instant can still both pass their probes, so the
# probes catch sequential overlap, not a simultaneous start.
probe_other_mutators() {
  local _up _upid _umtime _unow _marker _mpid _base
  _up="$INSTALL_DIR/upgrade.lock"
  if [ -f "$_up" ]; then
    _upid="$(sed -n '1p' "$_up" 2>/dev/null || true)"
    case "$_upid" in
      ''|*[!0-9]*)
        # No readable pid: an upgrade that just created its lock
        # may not have written yet — held while the file is
        # fresh (the same 10 s grace as the install lock), stale
        # once it is old.
        _umtime="$(_lock_mtime "$_up")"
        _unow="$(date +%s 2>/dev/null || printf '0')"
        if [ "$_umtime" -gt 0 ] && [ "$_unow" -ge "$_umtime" ] && [ $((_unow - _umtime)) -lt 10 ]; then
          echo "Error: another aixfy upgrade is already running or just starting (lock $_up, no owner pid yet) — refusing to install while it runs."
          exit 1
        fi
        ;;
      *)
        if kill -0 "$_upid" 2>/dev/null; then
          # C7-L4: a live pid on a lock older than 7 days is a
          # recycled pid, not a running upgrade — the same bound
          # the install lock already applies (and the Go locks'
          # liveLockMaxAge in pkg/commands/buildlock.go). mtime
          # via _lock_mtime: the lock carries an epoch timestamp
          # on its second line too, but its mtime is what this
          # probe can read without parsing it, and an unreadable
          # mtime (0) reads as fresh — held.
          _umtime="$(_lock_mtime "$_up")"
          _unow="$(date +%s 2>/dev/null || printf '0')"
          if [ "$_umtime" -gt 0 ] && [ "$_unow" -ge "$_umtime" ] && [ $((_unow - _umtime)) -gt 604800 ]; then
            : # stale despite the live pid — fall through
          else
            echo "Error: another aixfy upgrade is already running (lock $_up, pid $_upid) — refusing to install while it runs."
            exit 1
          fi
        fi
        ;;
    esac
  fi
  for _marker in "$INSTALL_DIR"/aixfy-build-*.lock; do
    [ -e "$_marker" ] || continue
    _base="$(basename "$_marker")"
    _mpid="${_base#aixfy-build-}"
    _mpid="${_mpid%.lock}"
    case "$_mpid" in
      ''|*[!0-9]*) continue ;;
    esac
    if kill -0 "$_mpid" 2>/dev/null; then
      # C7-L4: same 7-day recycled-pid bound as the upgrade lock
      # above — a live pid on a marker older than 7 days is a
      # recycled pid, not a running build.
      _umtime="$(_lock_mtime "$_marker")"
      _unow="$(date +%s 2>/dev/null || printf '0')"
      if [ "$_umtime" -gt 0 ] && [ "$_unow" -ge "$_umtime" ] && [ $((_unow - _umtime)) -gt 604800 ]; then
        continue
      fi
      echo "Error: another aixfy build is already running (marker $_marker, pid $_mpid) — refusing to install while it runs."
      exit 1
    fi
  done
}

INSTALL_LOCK_DIR="$INSTALL_DIR.lock"
INSTALL_LOCK_OWNED=false
acquire_install_lock() {
  local _pid _attempts=0 _seen _seen_pid
  # C5-L11: a parent component that is a regular file used to
  # kill the script here with a bare mkdir error under set -e —
  # no "Error: ..." context, no mention of the install dir.
  mkdir -p "$(dirname "$INSTALL_DIR")" || { echo "Error: cannot create the parent directory of '$INSTALL_DIR' — a component of its path is not a directory (or it cannot be created); check the --install-dir spelling."; exit 1; }
  probe_other_mutators
  while true; do
    if mkdir "$INSTALL_LOCK_DIR" 2>/dev/null; then
      # C5-M1: the pid file carries the pid AND an epoch
      # timestamp (second line), so a live pid on an ancient lock
      # can be recognised as a recycled pid below.
      printf '%s\n%s\n' "$$" "$(date +%s 2>/dev/null || printf '0')" > "$INSTALL_LOCK_DIR/pid"
      INSTALL_LOCK_OWNED=true
      return 0
    fi
    # Contended. C5-M1: the lock is a directory, and the owner's
    # pid is written as a SEPARATE step after the mkdir — so an
    # empty or missing pid file does not mean the lock is stale.
    # It means the holder has not written yet (or stalled in
    # between): a fresh empty lock is HELD, not stale — the old
    # code stole it at once, and both installs then raced on the
    # shared stage. Only an empty lock older than the 10 s grace
    # is a torn write from a crashed run. A live pid holds the
    # lock too — except when the lock dir is older than 7 days,
    # when the pid is a recycled one (the Go locks' liveLockMaxAge
    # in pkg/commands/buildlock.go).
    _pid="$(_lock_pid)"
    if [ -n "$_pid" ] && kill -0 "$_pid" 2>/dev/null; then
      if [ "$(_lock_age)" -gt 604800 ]; then
        : # stale despite the live pid — fall through to steal it
      else
        echo "Error: another install into '$INSTALL_DIR' is already running (lock $INSTALL_LOCK_DIR, pid $_pid) — refusing to run two installs into the same directory."
        exit 1
      fi
    elif [ -z "$_pid" ]; then
      if [ "$(_lock_age)" -lt 10 ]; then
        # Grace: the holder may be about to write its pid. Wait
        # briefly and re-read; only a lock still empty after the
        # grace may be stolen.
        sleep 1
        _pid="$(_lock_pid)"
        if [ -n "$_pid" ] && kill -0 "$_pid" 2>/dev/null; then
          echo "Error: another install into '$INSTALL_DIR' is already running (lock $INSTALL_LOCK_DIR, pid $_pid) — refusing to run two installs into the same directory."
          exit 1
        fi
        if [ -z "$_pid" ] && [ "$(_lock_age)" -lt 10 ]; then
          echo "Error: another install into '$INSTALL_DIR' is already running or just starting (lock $INSTALL_LOCK_DIR, no owner pid yet) — refusing to run two installs into the same directory."
          exit 1
        fi
      fi
      # Still empty and past the grace: a torn write — steal it.
    fi
    # Bounded, so an unremovable lock fails loudly instead of
    # spinning forever.
    _attempts=$((_attempts + 1))
    if [ "$_attempts" -ge 3 ]; then
      echo "Error: could not acquire the install lock $INSTALL_LOCK_DIR — remove it by hand once you have checked no install is running."
      exit 1
    fi
    # Steal: re-read the pid immediately before removing, and
    # only remove the exact content just checked — a lock that
    # changed hands between the read and the rm must not be
    # deleted out from under its new owner (the Go locks do the
    # same re-read in acquirePidLock).
    _seen="$(cat "$INSTALL_LOCK_DIR/pid" 2>/dev/null || true)"
    _seen_pid="$(printf '%s' "$_seen" | sed -n '1p' 2>/dev/null || true)"
    case "$_seen_pid" in
      ''|*[!0-9]*) _seen_pid="" ;;
    esac
    if [ "$_seen_pid" != "$_pid" ]; then
      continue
    fi
    # C5-L11: the steal-path rm used to die the same bare way
    # under set -e when the lock dir could not be removed (e.g.
    # owned by another user) — fail loudly with the remedy.
    rm -rf "$INSTALL_LOCK_DIR" || { echo "Error: could not remove the stale install lock $INSTALL_LOCK_DIR — remove it by hand once you have checked no install is running."; exit 1; }
  done
}
release_install_lock() {
  if $INSTALL_LOCK_OWNED; then
    if [ -f "$INSTALL_LOCK_DIR/pid" ] && [ "$(_lock_pid)" = "$$" ]; then
      rm -rf "$INSTALL_LOCK_DIR"
    fi
    INSTALL_LOCK_OWNED=false
  fi
}

# Stage next to the install root (same filesystem, so moves are cheap)
# and remove any leftover stage from an interrupted run.
acquire_install_lock
STAGE="$INSTALL_DIR.tmp"
rm -rf "$STAGE"
mkdir -p "$STAGE"
# FIMP-20: a failed download/install used to leave $STAGE (~300 MB)
# behind — nothing cleaned it up. Remove it on any exit; the success
# path removes it explicitly first (the trap then no-ops on the
# missing dir). The install lock goes with it (C4-L6).
trap 'rm -rf "$STAGE"; release_install_lock' EXIT

printf "\n%s======================================================================%s\n" "$C_CYAN" "$C_RESET"
printf "  %sAIXFY CLI Installer (Linux / macOS)%s\n" "$C_BOLD" "$C_RESET"
printf "%s======================================================================%s\n" "$C_CYAN" "$C_RESET"
info "Install directory : $INSTALL_DIR"
step 1 "Preparing environment & staging directory"
ok "Detected OS: $OS_NAME ($ARCH_NAME)"

if [ -n "$FROM_DIR" ]; then
  step 2 "Validating local distribution ($FROM_DIR)"
  # Local install: the dist/ tree package.sh builds (binary + tool
  # dirs + icon.png). No download, no version to resolve.
  if [ ! -f "$FROM_DIR/aixfy" ]; then
    echo "Error: $FROM_DIR/aixfy not found — --from-dir needs a dist/ tree (run ./package.sh first, or point at one)."
    exit 1
  fi
  # C8R7-01: existence alone proves nothing — a zero-byte aixfy,
  # or a symlink to an unrelated program, used to install as a
  # complete success (exit 0, "Verified: runs"): bash runs an
  # empty executable as an empty script (ENOEXEC fallback), so
  # the final --help check passed on exit code alone, and cp
  # dereferences symlinks before check_stage_symlinks can see
  # them. Refuse both here, before any copy happens. (A mode-644
  # real binary still installs fine: chmod 755 below.)
  if [ -L "$FROM_DIR/aixfy" ]; then
    echo "Error: $FROM_DIR/aixfy is a symlink — --from-dir needs the real aixfy binary in the dist/ tree, not a link to another program."
    exit 1
  fi
  if [ ! -s "$FROM_DIR/aixfy" ]; then
    echo "Error: $FROM_DIR/aixfy is empty (zero bytes) — --from-dir needs a real aixfy binary in the dist/ tree (run ./package.sh first, or point at a complete dist/)."
    exit 1
  fi
  missing=""
  for sub in platform runtime compilers optimizers tools; do
    if [ ! -d "$FROM_DIR/$sub" ]; then missing="$missing $sub"; fi
  done
  if [ -n "$missing" ]; then
    echo "Error: $FROM_DIR is missing tool dirs:$missing — --from-dir needs a dist/ tree with the full tool tree."
    exit 1
  fi
  # C8R6-01: the gate used to require only the five tool dirs to
  # exist, so a dist/ whose dirs exist but hold no jars installed
  # "successfully" (exit 0, "Installed") and only failed later at
  # the first build — the R-22 gate never refuses on a merely
  # missing jar (it says "missing:", not "jar security:"). Require
  # the same smoke-test jars package.sh step 5 checks, so a
  # partial or hand-assembled dist is refused here, before any
  # copy happens.
  # C8R8-02: existence alone still was not enough — a jar that is
  # present but corrupt (zero bytes, or garbage content) passed
  # the gate and the R-22 gate too (doctor reports it as "is not
  # a valid jar file", which carries neither the "jar security:"
  # nor the "missing:" prefix either filter looks for), and
  # installed as a complete success. Every smoke-test jar must
  # now also be a valid jar file (non-empty, "PK" zip signature),
  # and every jar a glob matches is checked too — runtime/ in
  # full, even though doctor now validity-checks runtime/ jars
  # too (C8R9-01): the gate still refuses before any copy happens.
  missing_jars=""
  invalid_jars=""
  # C8R11-01: every gate jar gets the deep check, not just asm/rt
  # (C8R10-01) — a CRC-corrupt processor, runtime jar or bundled
  # AAR passed the 2-byte check and installed with exit 0.
  for jar in \
    "tools/aixfy-processor.jar" \
    "tools/aixfy-desugar.jar" \
    "tools/aixfy-relocator.jar" \
    "tools/aixfy-gradle-9.9.3.jar" \
    "optimizers/r8/d8.jar" \
    "tools/jetifier.jar" \
    "tools/asm-9.11.1.jar" \
    "optimizers/proguard/proguard-7.10.0.jar" \
    "tools/rt.jar" \
    "platform/android-36/android.jar" ; do
    if [ ! -f "$FROM_DIR/$jar" ]; then
      missing_jars="$missing_jars $jar"
    elif [ ! -s "$FROM_DIR/$jar" ]; then
      invalid_jars="$invalid_jars $jar (empty)"
    elif ! is_valid_jar_file "$FROM_DIR/$jar"; then
      invalid_jars="$invalid_jars $jar (not a valid jar file)"
    elif ! is_deep_valid_jar_file "$FROM_DIR/$jar"; then
      invalid_jars="$invalid_jars $jar (not a valid jar file)"
    fi
  done
  # C8R13-01: the category-check jar and the two desugar JDK-libs
  # jars are presence-checked ONLY here — never validity-checked
  # by this gate. They are the three jars doctor deep-checks but
  # this gate never listed, so a dist missing one installed with
  # exit 0 and doctor failed it afterwards ("missing:", which no
  # R-22 filter matches). Presence is a different check from
  # validity: a present-but-pointer jar, a CRC-corrupt jar, or a
  # garbage jar must still reach the R-22 gate, where doctor's
  # deep check and the R-22 filters catch them — that is pinned
  # by TestInstallShC8R8InvalidCategoryCheckJarRefusedByR22Gate,
  # TestInstallShC8R11CrcCorruptCategoryCheckRefusedByR22Gate and
  # TestInstallShC8R12LfsPointer*, which all require the gate NOT
  # to refuse these jars on content. Only absence is the gate's
  # business here.
  for jar in \
    "tools/aixfy-category-check.jar" \
    "tools/desugar_jdk_libs-2.1.5.jar" \
    "tools/desugar_jdk_libs_configuration-2.1.5.jar" ; do
    if [ ! -f "$FROM_DIR/$jar" ]; then
      missing_jars="$missing_jars $jar"
    fi
  done
  # The kotlin-compiler jar is checked by glob, not by versioned
  # name, and the Xtend driver jar by glob too — same as
  # package.sh step 5. runtime/ is a whole tree: require at least
  # one jar in it, and validity-check every jar it holds.
  kotlin_found=""
  for f in "$FROM_DIR/compilers/kotlin-compiler/"kotlin-compiler-*.jar; do
    [ -f "$f" ] || continue
    kotlin_found=1
    if [ ! -s "$f" ]; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (empty)";
    elif ! is_valid_jar_file "$f"; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (not a valid jar file)";
    elif ! is_deep_valid_jar_file "$f"; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (not a valid jar file)"; fi
  done
  if [ -z "$kotlin_found" ]; then
    missing_jars="$missing_jars compilers/kotlin-compiler/kotlin-compiler-*.jar"
  fi
  xtend_found=""
  for f in "$FROM_DIR/compilers/xtend-compiler/"*.jar; do
    [ -f "$f" ] || continue
    xtend_found=1
    if [ ! -s "$f" ]; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (empty)";
    elif ! is_valid_jar_file "$f"; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (not a valid jar file)";
    elif ! is_deep_valid_jar_file "$f"; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (not a valid jar file)"; fi
  done
  if [ -z "$xtend_found" ]; then
    missing_jars="$missing_jars compilers/xtend-compiler/*.jar"
  fi
  runtime_found=""
  for f in "$FROM_DIR/runtime/"*.jar; do
    [ -f "$f" ] || continue
    runtime_found=1
    if [ ! -s "$f" ]; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (empty)";
    elif ! is_valid_jar_file "$f"; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (not a valid jar file)";
    elif ! is_deep_valid_jar_file "$f"; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (not a valid jar file)"; fi
  done
  if [ -z "$runtime_found" ]; then
    missing_jars="$missing_jars runtime/*.jar"
  fi
  # C8R9-02: the bundled AARs under tools/apk-aars/ are zips too,
  # but neither this gate nor doctor looked at them — a corrupt
  # bundled AAR installed with exit 0 and failed only later,
  # loudly, at `aixfy apk` time. Require at least one AAR, and
  # validity-check every AAR the directory holds, deep-checking
  # each one (C8R11-01) so a body-corrupt AAR is refused at the
  # gate; doctor's deep check and the R-22 invalid-jar filter
  # below stay the backstop for the jars this gate does not list.
  aars_found=""
  for f in "$FROM_DIR/tools/apk-aars/"*.aar; do
    [ -f "$f" ] || continue
    aars_found=1
    if [ ! -s "$f" ]; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (empty)";
    elif ! is_valid_jar_file "$f"; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (not a valid jar file)";
    elif ! is_deep_valid_jar_file "$f"; then invalid_jars="$invalid_jars ${f#$FROM_DIR/} (not a valid jar file)"; fi
  done
  if [ -z "$aars_found" ]; then
    missing_jars="$missing_jars tools/apk-aars/*.aar"
  fi
  if [ -n "$missing_jars" ]; then
    echo "Error: $FROM_DIR is missing tool jars:$missing_jars — --from-dir needs a dist/ tree with the full tool tree (run ./package.sh first, or point at a complete dist/)."
    exit 1
  fi
  if [ -n "$invalid_jars" ]; then
    echo "Error: $FROM_DIR has tool jars that are not valid jar files:$invalid_jars — a jar must be a non-empty zip archive (a zero-byte or garbage-content jar means an interrupted copy or a hand-assembled dist/; run ./package.sh first, or point at a complete dist/)."
    exit 1
  fi
  cp "$FROM_DIR/aixfy" "$STAGE/aixfy"
  for tool_dir in platform runtime compilers optimizers tools; do
    if [ -d "$FROM_DIR/$tool_dir" ]; then cp -R "$FROM_DIR/$tool_dir" "$STAGE/"; fi
  done
  if [ -f "$FROM_DIR/icon.png" ]; then cp "$FROM_DIR/icon.png" "$STAGE/icon.png"; fi
  # FP1-3: the signed tools manifest (+sig), when the local dist
  # tree carries it (same names as the installed files).
  if [ -f "$FROM_DIR/.aixfy-tools-manifest.json" ]; then cp "$FROM_DIR/.aixfy-tools-manifest.json" "$STAGE/.aixfy-tools-manifest.json"; fi
  if [ -f "$FROM_DIR/.aixfy-tools-manifest.json.sig" ]; then cp "$FROM_DIR/.aixfy-tools-manifest.json.sig" "$STAGE/.aixfy-tools-manifest.json.sig"; fi
  # C4-L1: the download path checks the stage for symlinks after
  # extraction (C3-L5); the local tree needs the same check — cp
  # -R preserves symlinks, so a symlinked tool file in a
  # --from-dir tree would otherwise land in the install verbatim.
  check_stage_symlinks
  VERSION="local"
else
  ACTIVE_REPO="$REPO"
  USE_API=false
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    USE_API=true
  fi
  RELEASE_JSON="$STAGE/release.json"
  step 2 "Resolving release from GitHub"
  if [ -z "$VERSION" ]; then
    info "Finding the latest available release ..."
    if ! $USE_API; then
      if VERSION=$(latest_tag_from_web "$REPO"); then
        ACTIVE_REPO="$REPO"
      elif VERSION=$(latest_tag_from_web "$MIRROR_REPO"); then
        ACTIVE_REPO="$MIRROR_REPO"
      fi
    fi
    if [ -z "$VERSION" ]; then
      USE_API=true
      ACTIVE_REPO="$REPO"
      if ! github_api "/repos/$REPO/releases/latest" > "$RELEASE_JSON"; then
        _api_primary="$GITHUB_API_STATUS"
        echo "Warning: could not fetch the latest release from $REPO — trying the aixfy-cli mirror ..."
        ACTIVE_REPO="$MIRROR_REPO"
        if ! github_api "/repos/$MIRROR_REPO/releases/latest" > "$RELEASE_JSON"; then
          github_fetch_error "$_api_primary" "$GITHUB_API_STATUS" "neither $REPO nor $MIRROR_REPO has any release yet — there is no latest release to install." "could not reach the GitHub release API (is the repo private? set GH_TOKEN or GITHUB_TOKEN)."
          exit 1
        fi
      fi
      # Same argv rule as asset_url: the path is data, not code.
      VERSION=$(python3 -c "import json,sys; print(json.load(open(sys.argv[1]))['tag_name'])" "$RELEASE_JSON" 2>/dev/null \
        || grep -o '"tag_name": *"[^"]*"' "$RELEASE_JSON" | head -n 1 | sed -E 's/.*"([^"]*)"$/\1/')
      if [ -z "$VERSION" ]; then
        echo "Error: could not determine the latest release (is the repo private? set GH_TOKEN or GITHUB_TOKEN)."
        exit 1
      fi
    fi
  else
    echo "Installing $VERSION ..."
    if $USE_API; then
      if ! github_api "/repos/$REPO/releases/tags/$VERSION" > "$RELEASE_JSON"; then
        _api_primary="$GITHUB_API_STATUS"
        echo "Warning: could not fetch release $VERSION from $REPO — trying the aixfy-cli mirror ..."
        ACTIVE_REPO="$MIRROR_REPO"
        if ! github_api "/repos/$MIRROR_REPO/releases/tags/$VERSION" > "$RELEASE_JSON"; then
          github_fetch_error "$_api_primary" "$GITHUB_API_STATUS" "could not fetch release $VERSION from GitHub — no release $VERSION exists on either repo ($REPO or $MIRROR_REPO). Check the version number; a token cannot help, the tag does not exist." "could not fetch release $VERSION from GitHub (is the repo private? set GH_TOKEN or GITHUB_TOKEN)."
          exit 1
        fi
      fi
    else
      if curl -fsSL --connect-timeout 15 --max-time 15 -o /dev/null -I "https://github.com/$REPO/releases/tag/$VERSION" 2>/dev/null; then
        ACTIVE_REPO="$REPO"
      else
        ACTIVE_REPO="$MIRROR_REPO"
      fi
    fi
  fi
  TOOLS_ARCHIVE="AIXFY-tools-$VERSION.zip"
  step 3 "Downloading release archives & manifests in parallel ($VERSION)"
  if $USE_API; then
    BIN_URL=$(asset_url "$RELEASE_JSON" "$ARCHIVE")
    BIN_SUM_URL=$(asset_url "$RELEASE_JSON" "$ARCHIVE.sha256")
    TOOLS_URL=$(asset_url "$RELEASE_JSON" "$TOOLS_ARCHIVE")
    TOOLS_SUM_URL=$(asset_url "$RELEASE_JSON" "$TOOLS_ARCHIVE.sha256")
    if [ -z "$BIN_URL" ]; then
      echo "Error: release $VERSION has no $ARCHIVE asset."
      exit 1
    fi
    if [ -z "$TOOLS_URL" ]; then
      echo "Error: release $VERSION has no $TOOLS_ARCHIVE asset — a fresh install needs the full tool tree, not just the binary."
      exit 1
    fi
  else
    BASE_URL="https://github.com/$ACTIVE_REPO/releases/download/$VERSION"
    BIN_URL="$BASE_URL/$ARCHIVE"
    BIN_SUM_URL="$BASE_URL/$ARCHIVE.sha256"
    TOOLS_URL="$BASE_URL/$TOOLS_ARCHIVE"
    TOOLS_SUM_URL="$BASE_URL/$TOOLS_ARCHIVE.sha256"
  fi

  MANIFEST_NAME="AIXFY-tools-$VERSION.manifest.json"
  if $USE_API; then
    MANIFEST_URL=$(asset_url "$RELEASE_JSON" "$MANIFEST_NAME")
    MANIFEST_SIG_URL=$(asset_url "$RELEASE_JSON" "$MANIFEST_NAME.sig")
  else
    MANIFEST_URL="https://github.com/$ACTIVE_REPO/releases/download/$VERSION/$MANIFEST_NAME"
    MANIFEST_SIG_URL="https://github.com/$ACTIVE_REPO/releases/download/$VERSION/$MANIFEST_NAME.sig"
  fi

  # Launch small metadata downloads in background while archives stream in parallel.
  _p_binsum=""; _p_toolssum=""; _p_man=""; _p_sig=""
  if [ -n "$BIN_SUM_URL" ]; then
    github_small "$BIN_SUM_URL" "$STAGE/$ARCHIVE.sha256" 2>/dev/null & _p_binsum=$!
  fi
  if [ -n "$TOOLS_SUM_URL" ]; then
    github_small "$TOOLS_SUM_URL" "$STAGE/$TOOLS_ARCHIVE.sha256" 2>/dev/null & _p_toolssum=$!
  fi
  if [ -n "$MANIFEST_URL" ]; then
    github_small "$MANIFEST_URL" "$STAGE/.aixfy-tools-manifest.json" 2>/dev/null & _p_man=$!
  fi
  if [ -n "$MANIFEST_SIG_URL" ]; then
    github_small "$MANIFEST_SIG_URL" "$STAGE/.aixfy-tools-manifest.json.sig" 2>/dev/null & _p_sig=$!
  fi

  download_parallel_ui "$ARCHIVE" "$BIN_URL" "$STAGE/$ARCHIVE" "$TOOLS_ARCHIVE" "$TOOLS_URL" "$STAGE/$TOOLS_ARCHIVE"

  BIN_SUM=""
  if [ -n "$_p_binsum" ]; then
    if wait "$_p_binsum"; then
      BIN_SUM=$(read_sha256_sum "$STAGE/$ARCHIVE.sha256")
    elif $USE_API; then
      echo "Error: failed to download $ARCHIVE.sha256."
      exit 1
    fi
  fi
  verify_checksum "$STAGE/$ARCHIVE" "$BIN_SUM" "$ARCHIVE"
  ok "Verified SHA-256 checksum for $ARCHIVE"

  TOOLS_SUM=""
  if [ -n "$_p_toolssum" ]; then
    if wait "$_p_toolssum"; then
      TOOLS_SUM=$(read_sha256_sum "$STAGE/$TOOLS_ARCHIVE.sha256")
    elif $USE_API; then
      echo "Error: failed to download $TOOLS_ARCHIVE.sha256."
      exit 1
    fi
  fi
  verify_checksum "$STAGE/$TOOLS_ARCHIVE" "$TOOLS_SUM" "$TOOLS_ARCHIVE"
  ok "Verified SHA-256 checksum for $TOOLS_ARCHIVE"

  GOT_MANIFEST=false
  if [ -n "$_p_man" ]; then
    if wait "$_p_man"; then
      GOT_MANIFEST=true
    else
      rm -f "$STAGE/.aixfy-tools-manifest.json"
      if $USE_API; then
        echo "Error: failed to download $MANIFEST_NAME."
        exit 1
      fi
    fi
  fi
  if $GOT_MANIFEST; then
    GOT_SIG=false
    if [ -n "$_p_sig" ]; then
      if wait "$_p_sig"; then
        GOT_SIG=true
      else
        rm -f "$STAGE/.aixfy-tools-manifest.json.sig"
        if $USE_API; then
          echo "Error: failed to download $MANIFEST_NAME.sig."
          exit 1
        fi
      fi
    fi
    if $GOT_SIG; then
      ok "Downloaded signed tools manifest & signature"
    else
      warn "Release $VERSION ships no $MANIFEST_NAME.sig -- the manifest is UNVERIFIED (jars are still hash-checked against it)."
    fi
  else
    [ -n "$_p_sig" ] && wait "$_p_sig" 2>/dev/null || true
    rm -f "$STAGE/.aixfy-tools-manifest.json.sig"
    warn "Release $VERSION ships no $MANIFEST_NAME -- jar-security manifest will not be installed (aixfy upgrade --force installs it when a signed release is available)."
  fi
  step 4 "Extracting & verifying archives"
  check_zip_size "$STAGE/$ARCHIVE" "$ARCHIVE"
  unzip -q -o "$STAGE/$ARCHIVE" -d "$STAGE/bin-extract"
  # The tools archive holds the tool dirs at its top level
  # (platform/, runtime/, compilers/, optimizers/, tools/).
  check_zip_size "$STAGE/$TOOLS_ARCHIVE" "$TOOLS_ARCHIVE"
  unzip -q -o "$STAGE/$TOOLS_ARCHIVE" -d "$STAGE"
  # C3-L5: plain `unzip -q -o` restores symlink entries into the
  # stage, and the stage is copied into place with `cp -R` next —
  # a symlinked tool file would land in the install. Refuse loudly
  # before anything is copied, mirroring the FIMP-18 check in
  # scripts/release.sh (which fails the release on symlinked tool
  # files) and pkg/utils Unzip (which refuses symlink entries).
  check_stage_symlinks
  mv "$STAGE/bin-extract/aixfy" "$STAGE/aixfy"
  rm -rf "$STAGE/bin-extract" "$STAGE/$ARCHIVE" "$STAGE/$TOOLS_ARCHIVE"
fi
chmod 755 "$STAGE/aixfy"

# Install into place. Only the distribution's own files are replaced
# (binary, icon.png, and the managed tool dirs); anything else under
# the install root is left alone — including a legacy portable
# dependency store (dependencies/ or repository/) and cache/, which
# are user data.
mkdir -p "$INSTALL_DIR"
# M-3 rollback state. Whether this run backed the old
# manifest/.sig up (.bak) or installed a new one: the rollback
# below restores only what this run touched — a .bak left by an
# earlier crashed run must never overwrite the untouched installed
# manifest.
MANIFEST_BAK=false
MANIFEST_SIG_BAK=false
MANIFEST_INSTALLED=false
MANIFEST_SIG_INSTALLED=false
# C8R10-02 rollback state. The previous binary and the previous
# tool dirs are tracked SEPARATELY now — one boolean for both was
# the M8R9-07 shape, and it lied on a mixed-state install dir:
# tool-dirs-without-a-binary left the foreign binary (and the new
# icon) installed while claiming "the previous install has been
# restored", and a binary-without-tool-dirs left the corrupt new
# tool tree under the restored binary with the same message.
# PREVIOUS_BINARY is set when this run moved the old binary aside;
# PREVIOUS_TOOL_DIRS when it moved any tool dir aside.
# SWAPPED_TOOL_DIRS lists the tool dirs this run actually swapped
# in, and BACKED_UP_TOOL_DIRS the ones among them that had a
# previous copy moved aside — a dir that was never reached (a
# swap-loop failure partway) still holds the old tree and must be
# left alone, not removed, and a dir already restored by an
# earlier rollback call must not be mistaken for a fresh one: the
# flags, not the .old files, decide what the rollback does.
# C8R11-02: the rollback restores a dir in BACKED_UP even when it
# never reached SWAPPED (its swap rename failed) — its old tree is
# in .old, not in place. Only a dir in neither list was never
# reached and is left alone.
# BINARY_SWAPPED is set once the new binary is in place.
# ICON_INSTALLED tracks whether this run installed the shipped
# icon (only when none existed yet), so the rollback knows to take
# it back too.
PREVIOUS_BINARY=false
PREVIOUS_TOOL_DIRS=false
SWAPPED_TOOL_DIRS=""
BACKED_UP_TOOL_DIRS=""
BINARY_SWAPPED=false
ICON_INSTALLED=false

# restore_manifest_backup: put the manifest (+sig) back the way
# this run found it — the .bak copy when one was backed up, or
# remove a manifest this run installed over a fresh install.
restore_manifest_backup() {
  if $MANIFEST_BAK; then
    if [ -f "$INSTALL_DIR/.aixfy-tools-manifest.json.bak" ]; then mv "$INSTALL_DIR/.aixfy-tools-manifest.json.bak" "$INSTALL_DIR/.aixfy-tools-manifest.json"; fi
  elif $MANIFEST_INSTALLED; then
    rm -f "$INSTALL_DIR/.aixfy-tools-manifest.json"
  fi
  if $MANIFEST_SIG_BAK; then
    if [ -f "$INSTALL_DIR/.aixfy-tools-manifest.json.sig.bak" ]; then mv "$INSTALL_DIR/.aixfy-tools-manifest.json.sig.bak" "$INSTALL_DIR/.aixfy-tools-manifest.json.sig"; fi
  elif $MANIFEST_SIG_INSTALLED; then
    rm -f "$INSTALL_DIR/.aixfy-tools-manifest.json.sig"
  fi
}

# rollback_binary: put the previous binary back from its .old
# backup (used on its own when the install refuses before any tool
# dir was swapped, and as part of rollback_install below).
rollback_binary() {
  if [ -f "$INSTALL_DIR/aixfy.old" ]; then
    rm -f "$INSTALL_DIR/aixfy"
    if ! mv "$INSTALL_DIR/aixfy.old" "$INSTALL_DIR/aixfy"; then
      echo "Error: ROLLBACK FAILED — could not restore the previous aixfy binary from aixfy.old."
    fi
  fi
}

# rollback_install: restore the previous install after a failure
# past the point of no return (a swap-loop failure, or the R-22
# doctor gate refusing the install). The gate runs AFTER the
# tool-dir swaps, so a refused install used to leave the new
# (mismatched) tool tree under the old manifest and every later
# build failed; the .old backups are kept until the final --help
# verification passes (see below), so the old tree can come back here. Any .old
# present was made by this run — the pre-swap check below refuses
# when one is left over from an earlier run — so every .old
# present belongs to this run; which ones are restored is decided
# by the flags below (C8R10-02), not by scanning for .old files.
# Best effort throughout: one unrestorable
# entry must not stop the rest, and the failure is reported, not
# hidden.
# C8R10-02: each component is restored or removed on its own
# record — a tool dir (or the binary) this run installed fresh,
# with no previous copy to restore, is taken back instead of left
# in place; a dir this run never swapped is left alone. So a
# refused install over a mixed-state dir leaves exactly what was
# there before: the previous binary and/or tool dirs restored,
# nothing of this run's left behind. The fresh-install case is
# the same logic with nothing to restore (M8R9-07 holds).
rollback_install() {
  for sub in platform runtime compilers optimizers tools; do
    # C8R11-02: a dir counts as this run's when it is in either
    # list — SWAPPED is appended only after the swap rename
    # succeeds, but a dir whose swap rename failed is already in
    # BACKED_UP with its old tree in .old, not in place, so
    # skipping it strands the backup (the old tree is gone and
    # the next run refuses on the leftover .old).
    case " $SWAPPED_TOOL_DIRS $BACKED_UP_TOOL_DIRS " in
      *" $sub "*) ;;
      *) continue ;;
    esac
    case " $BACKED_UP_TOOL_DIRS " in
      *" $sub "*)
        # This dir had a previous copy, moved aside to .old: put
        # it back. A missing .old means an earlier rollback call
        # already restored it — leave the restored dir alone.
        if [ -d "$INSTALL_DIR/$sub.old" ]; then
          rm -rf "$INSTALL_DIR/$sub"
          if ! mv "$INSTALL_DIR/$sub.old" "$INSTALL_DIR/$sub"; then
            echo "Error: ROLLBACK FAILED — could not restore the previous $sub/ from $sub.old. The install under $INSTALL_DIR is incomplete; restore $sub.old by hand or reinstall."
          fi
        fi
        ;;
      *)
        # No previous copy of this dir existed — this run
        # installed it fresh, so take it back (C8R10-02).
        rm -rf "$INSTALL_DIR/$sub"
        ;;
    esac
  done
  restore_manifest_backup
  if $PREVIOUS_BINARY; then
    rollback_binary
  elif $BINARY_SWAPPED; then
    # No previous binary existed — the binary in place is this
    # run's, so take it back (C8R10-02).
    rm -f "$INSTALL_DIR/aixfy"
  fi
  if $ICON_INSTALLED; then rm -f "$INSTALL_DIR/icon.png"; fi
}

# refusal_tail <next-steps>: the closing sentence of a refusal
# message after the swap. When this run displaced a complete
# previous install it was restored; on a fresh install there was
# nothing to restore, so the incomplete install was removed
# instead — claiming a restore there misled a first-time
# installer into believing a working tool was back (M8R9-07).
# C8R10-02: on a mixed-state dir the message names what actually
# happened per component — the previous binary restored and the
# just-installed tool dirs removed, or the other way round — and
# never claims a restore for a component that did not exist
# before this run.
refusal_tail() {
  if $PREVIOUS_BINARY && $PREVIOUS_TOOL_DIRS; then
    printf 'The previous install has been restored; %s' "$1"
  elif ! $PREVIOUS_BINARY && ! $PREVIOUS_TOOL_DIRS; then
    printf 'There was no previous install to restore; the incomplete install has been removed. %s' "$1"
  elif $PREVIOUS_BINARY; then
    printf 'The previous binary was restored and the just-installed tool dirs were removed; %s' "$1"
  else
    printf 'The previous tool dirs were restored and the just-installed binary was removed; %s' "$1"
  fi
}

# _rollback_action: what rollback_install is about to do, for
# messages printed before it runs ("restoring the previous
# install" / "removing the incomplete install"). Mixed state
# (C8R10-02) names the per-component outcome the same way
# refusal_tail does.
_rollback_action() {
  if $PREVIOUS_BINARY && $PREVIOUS_TOOL_DIRS; then printf 'restoring the previous install';
  elif ! $PREVIOUS_BINARY && ! $PREVIOUS_TOOL_DIRS; then printf 'removing the incomplete install';
  elif $PREVIOUS_BINARY; then printf 'restoring the previous binary and removing the just-installed tool dirs';
  else printf 'restoring the previous tool dirs and removing the just-installed binary'; fi
}
# Copy to a temp name and rename over the old binary: cp truncates
# the destination in place, so replacing a binary that is currently
# running fails with "Text file busy" (or worse, corrupts it
# mid-write); rename swaps the name atomically and the running
# process keeps its old inode.
# M-3: a leftover aixfy.old is the only copy of the previous
# binary — same rule as the tool dirs below — so refuse loudly
# instead of deleting it.
if [ -e "$INSTALL_DIR/aixfy.old" ]; then
  echo "Error: a previous install left $INSTALL_DIR/aixfy.old behind (its rollback backup) — refusing to delete the only copy of the previous binary. Restore it by hand (mv aixfy.old aixfy) or remove it once you have checked it, then reinstall."
  exit 1
fi
cp "$STAGE/aixfy" "$INSTALL_DIR/aixfy.new"
chmod 755 "$INSTALL_DIR/aixfy.new"
# Back the old binary up before replacing it, so a refused install
# below can restore it along with the tool tree (M-3). The backup
# is deleted only once the final --help verification passes
# (C8R8-01), not after the R-22 gate — so a final-check refusal can
# still restore the previous binary.
if [ -f "$INSTALL_DIR/aixfy" ]; then mv "$INSTALL_DIR/aixfy" "$INSTALL_DIR/aixfy.old"; PREVIOUS_BINARY=true; fi
mv "$INSTALL_DIR/aixfy.new" "$INSTALL_DIR/aixfy"
BINARY_SWAPPED=true
# The shipped icon is installed only when there is none yet: in a
# portable install the user's own default icon lives at this same
# path (<install root>/icon.png), and reinstalling must not clobber it.
if [ -f "$STAGE/icon.png" ] && [ ! -f "$INSTALL_DIR/icon.png" ]; then cp "$STAGE/icon.png" "$INSTALL_DIR/icon.png"; ICON_INSTALLED=true; fi
for sub in platform runtime compilers optimizers tools; do
  if [ -e "$INSTALL_DIR/$sub.old" ]; then
    # FIMP-20: a leftover .old is the ONLY copy of the previous
    # tree — a previous run failed after moving $sub aside (its
    # rollback failed). Deleting it here would destroy the previous
    # install with no way back, so refuse loudly instead: the user
    # restores it by hand (mv $sub.old $sub) or removes it once
    # they have checked it, then reinstalls.
    echo "Error: a previous install left $INSTALL_DIR/$sub.old behind (its rollback backup) — refusing to delete the only copy of the previous $sub/. Restore it by hand (mv $sub.old $sub) or remove it once you have checked it, then reinstall."
    # The binary above was already swapped: put the old one back
    # (the tool dirs themselves are left alone for the user to
    # restore by hand, per the message above).
    rollback_binary
    exit 1
  fi
done
for sub in platform runtime compilers optimizers tools; do
  if [ -d "$STAGE/$sub" ]; then
    # Copy to a temp name first and only then swap it in: the old
    # code deleted the installed dir BEFORE copying, so a failed
    # copy (disk full, I/O error) left the install broken with no
    # way back. A failed copy now aborts with the old dir untouched.
    rm -rf "$INSTALL_DIR/$sub.new"
    if ! cp -R "$STAGE/$sub" "$INSTALL_DIR/$sub.new"; then
      echo "Error: failed to install $sub/."
      rm -rf "$INSTALL_DIR/$sub.new"
      rollback_install
      exit 1
    fi
    if [ -d "$INSTALL_DIR/$sub" ]; then
      # Moving the old dir aside must succeed first: if this mv
      # fails and the swap below runs anyway, the new dir is nested
      # INSIDE the old one ($sub/$sub.new) instead of replacing it,
      # and the install looks complete while the layout is broken.
      if ! mv "$INSTALL_DIR/$sub" "$INSTALL_DIR/$sub.old"; then
        echo "Error: failed to install $sub/ (could not move the old $sub/ aside)."
        rm -rf "$INSTALL_DIR/$sub.new"
        rollback_install
        exit 1
      fi
      PREVIOUS_TOOL_DIRS=true
      BACKED_UP_TOOL_DIRS="$BACKED_UP_TOOL_DIRS $sub"
    fi
    if ! mv "$INSTALL_DIR/$sub.new" "$INSTALL_DIR/$sub"; then
      echo "Error: failed to install $sub/ — $(_rollback_action)."
      rm -rf "$INSTALL_DIR/$sub.new"
      rollback_install
      exit 1
    fi
    # C8R10-02: record that this run swapped this dir in — the
    # rollback above only touches dirs on this list or the
    # backed-up list, so a dir never reached by a partway swap
    # failure keeps the old tree.
    SWAPPED_TOOL_DIRS="$SWAPPED_TOOL_DIRS $sub"
    # M-3: the .old backup is NOT deleted here any more. It is kept
    # until the final --help verification passes (C8R8-01), so any
    # refused install — at the R-22 gate or at the final check —
    # can restore the previous tool tree; the backups are deleted
    # only after that final check passes.
  fi
done
# R2-J4: the signed tools manifest (+sig), when the stage carries
# it (downloaded from the release, or copied from --from-dir), is
# installed LAST, after every tool-dir swap has succeeded. FP1-3
# installed it before the swap: any swap failure then left the NEW
# manifest over the OLD (or mixed) tool files, so every later
# VerifyJar failed until `aixfy upgrade --force`. The old manifest
# is backed up first, so even a copy failure here restores the
# previous manifest instead of leaving new tools under the old
# manifest (or vice versa). A fresh install without a manifest
# still never activates layer-1 jar enforcement.
if [ -f "$STAGE/.aixfy-tools-manifest.json" ]; then
  # The old manifest is backed up first, so even a copy failure
  # here restores the previous manifest instead of leaving new
  # tools under the old manifest (or vice versa). The .bak files
  # are kept until the final --help verification passes (M-3,
  # C8R8-01), not deleted here.
  if [ -f "$INSTALL_DIR/.aixfy-tools-manifest.json" ]; then cp "$INSTALL_DIR/.aixfy-tools-manifest.json" "$INSTALL_DIR/.aixfy-tools-manifest.json.bak"; MANIFEST_BAK=true; fi
  if [ -f "$INSTALL_DIR/.aixfy-tools-manifest.json.sig" ]; then cp "$INSTALL_DIR/.aixfy-tools-manifest.json.sig" "$INSTALL_DIR/.aixfy-tools-manifest.json.sig.bak"; MANIFEST_SIG_BAK=true; fi
  if ! cp "$STAGE/.aixfy-tools-manifest.json" "$INSTALL_DIR/.aixfy-tools-manifest.json"; then
    echo "Error: failed to install the tools manifest — $(_rollback_action)."
    rollback_install
    exit 1
  fi
  MANIFEST_INSTALLED=true
  if [ -f "$STAGE/.aixfy-tools-manifest.json.sig" ]; then
    if ! cp "$STAGE/.aixfy-tools-manifest.json.sig" "$INSTALL_DIR/.aixfy-tools-manifest.json.sig"; then
      echo "Error: failed to install the tools manifest signature — $(_rollback_action)."
      rollback_install
      exit 1
    fi
    MANIFEST_SIG_INSTALLED=true
  else
    # D-04: the staged manifest ships no .sig — remove a stale
    # installed one. It belongs to the old manifest and would fail
    # verification against the new one (the same hazard the
    # upgrade flow's applyToolUpdateWithSig handles). The old .sig
    # is backed up above, so a refused install below restores it.
    rm -f "$INSTALL_DIR/.aixfy-tools-manifest.json.sig"
  fi
fi
rm -rf "$STAGE"

# Verify the install actually landed: a partial copy must fail loudly
# here, not surface later as a mysterious build failure.
# C8R7-01: -s, not -f — a zero-byte binary is not a landed binary.
missing=""
[ -s "$INSTALL_DIR/aixfy" ] || missing="$missing aixfy"
for sub in platform runtime compilers optimizers tools; do
  if [ ! -d "$INSTALL_DIR/$sub" ]; then missing="$missing $sub"; fi
done
if [ -n "$missing" ]; then
  echo "Error: install incomplete — missing under $INSTALL_DIR:$missing."
  rollback_install
  exit 1
fi

# R-22: verify the signed tools manifest against the installed
# tree with the tool's own verifier — `aixfy doctor` checks the
# manifest signature and the processor jar hash via
# jarsecurity.VerifyJar, and its jar checks fail the same way when
# any own jar's hash disagrees with the manifest. A stale or
# wrong-version manifest used to install "successfully" and only
# fail later at the first build, so a manifest failure refuses the
# install here. A missing/unsigned manifest only warns (old
# releases ship neither — same policy as doctor itself), and any
# other doctor failure (no JDK yet, no network, a merely missing
# jar the --from-dir gate does not list) never refuses the install
# — except a doctor failure naming a jar that is not a valid jar
# file, a jar-security failure (hash mismatch), and a jar that is
# a Git LFS pointer, not the real jar, which the filters below
# refuse on. A missing gate-listed jar refuses earlier, at the
# --from-dir gate, which lists the smoke-test jars plus the
# category-check and desugar-libs jars for presence; a
# present-but-pointer one of those still refuses here. Doctor's
# exit code is ignored on purpose — it is 1 whenever any check
# fails.
# C8R6-02: run doctor from the install dir, not the caller's
# working directory — doctor resolves each jar through
# ResolveLibPath, which substitutes jars from the CWD tree for
# missing installed ones, so run from a checkout holding a tool
# tree (the documented ./package.sh && ./install.sh --from-dir
# dist/ flow) the gate verified the wrong tree. The subshell cd
# makes the exe dir and the CWD both point at the installed tree,
# so no CWD substitution can happen.
doctor_out="$(cd "$INSTALL_DIR" && "$INSTALL_DIR/aixfy" doctor 2>&1 || true)"
# Any own jar failing against the signed manifest means the
# manifest does not match the extracted tree — refuse. This check
# runs first and does not depend on the manifest line: when the
# processor jar itself mismatches, or the manifest signature is
# bad, doctor reports no "Signed tools manifest" line at all (its
# manifest check bails out when the processor jar cannot be
# resolved), so the jar line is the only signal — and a bad
# signature surfaces there as "failed verification: jar security:
# ..." (D-05), never as "missing: ...". Every VerifyJar failure
# carries a "jar security:" prefix, while a jar that is merely
# absent says "missing:" — so this cannot trip on a missing jar.
# A jar that is present but corrupt says neither: doctor reports
# it as "is not a valid jar file", which the check below (C8R8-02)
# refuses on.
if printf '%s\n' "$doctor_out" | grep '✗' | grep -q 'jar security:'; then
  echo "Error: the installed tools manifest does not match the installed tool tree:"
  printf '%s\n' "$doctor_out" | grep '✗' | grep 'jar security:'
  echo "Refusing to install. $(refusal_tail "fix the release files and re-run the installer.")"
  rollback_install
  exit 1
fi
# C8R8-02: a jar that is present but corrupt says neither "jar
# security:" nor "missing:" — doctor reports it as "✗ … is not a
# valid jar file", which the filter above never matches, so a
# corrupt jar installed as a complete success on the manifest-less
# --from-dir path. The --from-dir gate above now validity-checks
# the smoke-test jars, but doctor also checks jars the gate does
# not validity-check (e.g. the category-check jar), so this filter is the
# backstop for those. Scoped to that phrase only: a blanket
# refuse-on-any-✗ would break the by-design no-JDK-yet install
# (doctor reports "✗ JDK (javac) — not found on PATH" and the
# install correctly proceeds).
if printf '%s\n' "$doctor_out" | grep '✗' | grep -q 'is not a valid jar'; then
  echo "Error: the installed tool tree contains a jar that is not a valid jar file:"
  printf '%s\n' "$doctor_out" | grep '✗' | grep 'is not a valid jar'
  echo "Refusing to install. $(refusal_tail "fix the release files and re-run the installer.")"
  rollback_install
  exit 1
fi
# C8R12-01: a jar that is a Git LFS pointer says none of the above
# either — doctor reports it as "✗ … is a Git LFS pointer, not the
# real jar" (checkJarFile checks the pointer first, before the zip
# check), which neither the "jar security:" filter nor the
# "is not a valid jar" filter matches, so a pointer category-check
# / desugar-libs jar — the jars the --from-dir gate lists for
# presence only, not validity — installed with exit 0. Refuse on that phrase too, the same way.
if printf '%s\n' "$doctor_out" | grep '✗' | grep -q 'is a Git LFS pointer'; then
  echo "Error: the installed tool tree contains a jar that is a Git LFS pointer, not the real jar:"
  printf '%s\n' "$doctor_out" | grep '✗' | grep 'is a Git LFS pointer'
  echo "Refusing to install. $(refusal_tail "fix the release files and re-run the installer.")"
  rollback_install
  exit 1
fi
# C1-M1: the Gradle launcher jar's manifest-hash failure is only a
# warning in doctor (Maven covers sync without Gradle), so it
# surfaces as a ⚠ line, never ✗ — but a launcher that disagrees
# with the signed manifest is exactly what this gate exists to
# catch, so a ⚠ jar-security line refuses the install too. The
# "Signed tools manifest" line itself is excluded: a missing or
# unsigned manifest only warns (old releases ship neither — same
# policy as doctor), and that line is handled by the manifest
# check below. The per-jar "no signed tools manifest" warnings
# are excluded for the same reason: they only ever mean there is
# no manifest at all (a dist/ install built without signing keys ships none, like old
# releases), so each own jar warns and the install proceeds —
# without this, every manifest-less install refuses. A real
# hash mismatch against a present manifest never says "no signed
# tools manifest", so the exclusion cannot hide one.
# C2-M1: a manifest present WITHOUT a .sig warns a second way —
# verifyOwnJar logs "jar security: ... tools manifest has no
# signature file ..." once per doctor run, and that line contains
# neither of the two phrases above, so the gate used to refuse an
# install the installer itself had just staged with an
# "UNVERIFIED" warning. Exclude it too: it only ever means the
# manifest is unsigned, which doctor itself only warns about.
warn_manifest="$(printf '%s\n' "$doctor_out" | grep '⚠' | grep 'jar security:' | grep -v 'Signed tools manifest' | grep -v 'no signed tools manifest' | grep -v 'has no signature file' || true)"
if [ -n "$warn_manifest" ]; then
  echo "Error: the installed tools manifest does not match the installed tool tree:"
  printf '%s\n' "$warn_manifest"
  echo "Refusing to install. $(refusal_tail "fix the release files and re-run the installer.")"
  rollback_install
  exit 1
fi
manifest_line="$(printf '%s\n' "$doctor_out" | grep 'Signed tools manifest' | head -n 1 || true)"
if [ -n "$manifest_line" ]; then
  case "$manifest_line" in
    *"✗"*)
      echo "Error: the installed tools manifest FAILED verification:${manifest_line#*Signed tools manifest}"
      echo "Refusing to install a tool tree whose manifest does not match it. $(refusal_tail "restore the release files and re-run the installer (or run \`aixfy upgrade --force\` once a signed release is available).")"
      rollback_install
      exit 1
      ;;
    *"⚠"*)
      echo "Warning:${manifest_line#*Signed tools manifest}"
      ;;
    *)
      echo "Verified: signed tools manifest matches the installed tool tree."
      ;;
  esac
else
  # C8-06 / C8R2-01: this run installed a manifest, so a missing
  # manifest line means the gate has no verdict to read — but that
  # is NOT only the blind-gate case (doctor crashed / output
  # truncated). Doctor's manifest check also bails out when the
  # processor jar itself cannot be resolved, and then doctor DOES
  # report the cause — as a fail line with a "missing:" detail
  # ("✗ Annotation processor jar — missing: ..."), which carries
  # no "jar security:" prefix, so neither filter above fires and
  # the run lands here. Refuse + roll back like the other gate
  # refusals above, but print doctor's fail lines (or the whole
  # captured output when there are none) with the refusal, so the
  # real cause reaches the operator instead of a misleading "fix
  # the release files". The warning below stays for the genuinely
  # manifest-less case.
  if [ "$MANIFEST_INSTALLED" = true ]; then
    echo "Error: the installer staged a signed tools manifest but doctor reported no manifest check — the gate cannot verify the installed tool tree."
    fail_lines="$(printf '%s\n' "$doctor_out" | grep '✗' || true)"
    if [ -n "$fail_lines" ]; then
      echo "Doctor reported these failures (this also happens when the processor jar itself is missing from the staged tree — doctor's manifest check bails out then):"
      printf '%s\n' "$fail_lines"
    else
      echo "Doctor output:"
      printf '%s\n' "$doctor_out"
    fi
    echo "Refusing to install. $(refusal_tail "fix the release files and re-run the installer.")"
    rollback_install
    exit 1
  fi
  echo "Warning: could not probe the signed tools manifest (doctor reported no manifest check) — own jars run without the manifest hash check."
fi

# The R-22 gate passed: the new tree matches its manifest, so the
# install proceeds to the final --help verification. The rollback
# backups are deleted only after that check passes (C8R8-01), not
# here, so a final-check refusal can still restore the previous tree.

ok "Installed AIXFY $VERSION to $INSTALL_DIR"

step 5 "Configuring environment (PATH & JDK)"
# --- PATH ---
# Detect the shell the user actually uses, then the rc file that
# shell reads. fish gets fish syntax; everything else gets sh.
USER_SHELL="$(basename "${SHELL:-bash}")"
RC_FILE=""
PATH_LINE=""
case "$USER_SHELL" in
  fish)
    # C5-L10: fish follows the XDG base directory — with
    # $XDG_CONFIG_HOME set elsewhere, $HOME/.config/fish is a
    # file fish never reads, so the PATH line landed nowhere.
    RC_FILE="${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish"
    PATH_LINE="set -gx PATH \"$INSTALL_DIR\" \$PATH"
    ;;
  zsh)
    RC_FILE="${ZDOTDIR:-$HOME}/.zshrc"
    PATH_LINE="export PATH=\"$INSTALL_DIR:\$PATH\""
    ;;
  *)
    if [ -f "$HOME/.bash_profile" ] || [ "$OS_NAME" = "apple-darwin" ]; then
      RC_FILE="$HOME/.bash_profile"
    else
      RC_FILE="$HOME/.bashrc"
    fi
    PATH_LINE="export PATH=\"$INSTALL_DIR:\$PATH\""
    ;;
esac

# A literal $HOME prefix keeps the line valid if the home dir moves.
case "$INSTALL_DIR" in
  "$HOME"/*) PATH_LINE="${PATH_LINE//$INSTALL_DIR/\$HOME${INSTALL_DIR#$HOME}}" ;;
esac

already_on_path() {
  # C3-L3: compare PATH segments with trailing slashes stripped —
  # the pre-C2-L2 installer wrote the dir with a trailing slash
  # (export PATH="$HOME/.aixfy/:$PATH"), so a live $PATH entry
  # carrying the slash never matched the slash-free install dir
  # and the installer appended a duplicate block on reinstall.
  # noglob: a PATH entry carrying glob characters must compare
  # literally, not expand against the working directory.
  local _seg _old_ifs="$IFS" _found=1
  set -f
  IFS=':'
  for _seg in ${PATH:-}; do
    while [ "${#_seg}" -gt 1 ] && [ "${_seg%/}" != "$_seg" ]; do _seg="${_seg%/}"; done
    if [ "$_seg" = "$INSTALL_DIR" ]; then _found=0; break; fi
  done
  IFS="$_old_ifs"
  set +f
  return "$_found"
}

# path_line_present <rc-file>: true when the rc file already holds
# this install dir's PATH line, in either spelling — the exact line,
# or the legacy slashed form the pre-C2-L2 installer wrote
# (export PATH="$HOME/.aixfy/:$PATH", set -gx PATH ".../" $PATH for
# fish). The old exact grep missed the slashed line and appended a
# duplicate block on reinstall (C3-L3).
path_line_present() {
  grep -qF "$PATH_LINE" "$1" && return 0
  local _slashed
  _slashed="$(printf '%s' "$PATH_LINE" | sed -e 's|:\$PATH|/:$PATH|' -e 's|" \$PATH|/" $PATH|')"
  [ -n "$_slashed" ] && [ "$_slashed" != "$PATH_LINE" ] && grep -qF "$_slashed" "$1"
}

do_setup="no"
if already_on_path; then
  echo "aixfy is already on PATH."
else
  if [ "$SETUP_PATH" = "yes" ]; then
    do_setup="yes"
  elif [ "$SETUP_PATH" = "no" ]; then
    do_setup="no"
  elif [ -t 0 ]; then
    printf "Add %s to PATH in %s? [Y/n] " "$INSTALL_DIR" "$RC_FILE"
    read -r answer || answer=""
    case "$answer" in
      n|N|no|NO) do_setup="no" ;;
      *) do_setup="yes" ;;
    esac
  else
    # Non-interactive (piped / CI): do not edit rc files unprompted.
    do_setup="no"
  fi
  if [ "$do_setup" = "yes" ]; then
    mkdir -p "$(dirname "$RC_FILE")"
    touch "$RC_FILE"
    # The old check only looked for the marker comment, so reinstalling
    # to a different location found the marker from the first install
    # and never added the new dir to PATH. Check for this install
    # dir's own line instead (either spelling — see path_line_present).
    if path_line_present "$RC_FILE"; then
      echo "PATH already includes $INSTALL_DIR in $RC_FILE — not duplicated."
    else
      {
        echo ""
        echo "# Added by aixfy installer"
        echo "$PATH_LINE"
      } >> "$RC_FILE"
      echo "Added $INSTALL_DIR to PATH in $RC_FILE"
    fi
  else
    echo "Skipped PATH setup. To add aixfy to PATH yourself, add this line to $RC_FILE:"
    echo "  $PATH_LINE"
  fi
fi

# --- JDK ---
if command -v javac >/dev/null 2>&1; then
  echo "JDK found: $(javac -version 2>&1)"
else
  echo ""
  echo "WARNING: no JDK found (javac is not on PATH). aixfy needs a JDK to build extensions."
  echo "  Install one, e.g. Adoptium Temurin 17+: https://adoptium.net/temurin/releases"
  echo "  Then run: aixfy doctor"
fi

# --- Verify: the installed binary, from a fresh shell, in an
# unrelated directory — so a broken PATH or install shows up now,
# not at the first build. ---
step 6 "Verifying installation"
echo ""
if [ -x "$INSTALL_DIR/aixfy" ]; then
  # C8R7-01: --help's exit code alone proves nothing — bash runs an
  # unrecognised executable as a shell script (ENOEXEC fallback),
  # so a zero-byte file or any exit-0 program "runs" fine. Require
  # real output naming the CLI — and anchor it to the START of a
  # line: a foreign program echoes its own argv[0] in its usage
  # line, and argv[0] here is $INSTALL_DIR/aixfy, so a bare
  # `grep aixfy` matches e.g. /bin/true's "Usage:
  # /…/.aixfy/aixfy [ignored …]" (proven live). The real CLI
  # prints its name at a line start ("Aixfy CLI — …" banner,
  # "  aixfy [flags]" usage), and so does the test stand-in
  # ("aixfy test binary"); a dead or foreign binary never does.
  if help_out=$("$INSTALL_DIR/aixfy" --help 2>&1); then
    if printf '%s' "$help_out" | grep -qiE '^[[:space:]]*aixfy([[:space:]]|$)'; then
      echo "Verified: $INSTALL_DIR/aixfy runs."
    else
      echo "Error: $INSTALL_DIR/aixfy --help produced no output starting with 'aixfy' — the installed binary does not look like the aixfy CLI."
      echo "Refusing to install. $(refusal_tail "fix the dist files and re-run the installer.")"
      rollback_install
      exit 1
    fi
  else
    code=$?
    echo "Error: $INSTALL_DIR/aixfy --help failed (exit $code) — the installed binary does not run."
    echo "Refusing to install. $(refusal_tail "fix the dist files and re-run the installer.")"
    rollback_install
    exit 1
  fi
else
  echo "Error: $INSTALL_DIR/aixfy is not executable after install."
  echo "Refusing to install. $(refusal_tail "fix the dist files and re-run the installer.")"
  rollback_install
  exit 1
fi
# C8R8-01: the rollback backups are deleted only now — after the
# final verification passed, not after the R-22 gate. The gate
# passing used to delete them, and the final --help refusal above
# never rolled back, so a refused install over a good install
# destroyed the working install with no backup left. They are
# still deleted here, not in the swap loop above (M-3), so any
# refused install can still restore the previous tree.
for sub in platform runtime compilers optimizers tools; do
  rm -rf "$INSTALL_DIR/$sub.old"
done
rm -f "$INSTALL_DIR/aixfy.old" "$INSTALL_DIR/.aixfy-tools-manifest.json.bak" "$INSTALL_DIR/.aixfy-tools-manifest.json.sig.bak"
if already_on_path || [ "$do_setup" = "yes" ]; then
  # Fresh interactive shell, so the edited rc file is actually read.
  if [ "$USER_SHELL" = "fish" ]; then
    # C7-L2: the rc file above is
    # ${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish, but
    # this check used to run under env -i, which drops
    # XDG_CONFIG_HOME — so fish read $HOME/.config/fish/
    # config.fish instead of the file just edited and a correct
    # install printed a false "not on PATH yet" note. Pass
    # XDG_CONFIG_HOME through when it is set — the C5-L10 fix
    # for ZDOTDIR in the zsh branch below, one shell later.
    if [ -n "${XDG_CONFIG_HOME:-}" ]; then
      if env -i HOME="$HOME" XDG_CONFIG_HOME="$XDG_CONFIG_HOME" fish -ic 'aixfy --help' >/dev/null 2>&1; then
        echo "Verified: 'aixfy' works from a fresh shell."
      else
        echo "Note: 'aixfy' is not on PATH in a fresh shell yet — restart your terminal or run: source $RC_FILE"
      fi
    elif env -i HOME="$HOME" fish -ic 'aixfy --help' >/dev/null 2>&1; then
      echo "Verified: 'aixfy' works from a fresh shell."
    else
      echo "Note: 'aixfy' is not on PATH in a fresh shell yet — restart your terminal or run: source $RC_FILE"
    fi
  elif [ "$USER_SHELL" = "zsh" ]; then
    # C5-L10: the rc file above is ${ZDOTDIR:-$HOME}/.zshrc, but
    # this check used to run under env -i, which drops ZDOTDIR —
    # so zsh read $HOME/.zshrc instead of the file just edited
    # and a correct install printed a false "not on PATH yet"
    # note. Pass ZDOTDIR through when it is set.
    if [ -n "${ZDOTDIR:-}" ]; then
      if env -i HOME="$HOME" ZDOTDIR="$ZDOTDIR" zsh -i -c 'aixfy --help' >/dev/null 2>&1; then
        echo "Verified: 'aixfy' works from a fresh shell."
      else
        echo "Note: 'aixfy' is not on PATH in a fresh shell yet — restart your terminal or run: source $RC_FILE"
      fi
    elif env -i HOME="$HOME" zsh -i -c 'aixfy --help' >/dev/null 2>&1; then
      echo "Verified: 'aixfy' works from a fresh shell."
    else
      echo "Note: 'aixfy' is not on PATH in a fresh shell yet — restart your terminal or run: source $RC_FILE"
    fi
  else
    # Fresh interactive shell, so the edited rc file is actually read.
    # .bash_profile is read by LOGIN shells, .bashrc by interactive
    # ones — verify with the kind that reads the file we edited.
    if [ "$RC_FILE" = "$HOME/.bash_profile" ]; then
      if env -i HOME="$HOME" bash -l -c 'aixfy --help' >/dev/null 2>&1; then
        echo "Verified: 'aixfy' works from a fresh shell."
      else
        echo "Note: 'aixfy' is not on PATH in a fresh shell yet — restart your terminal or run: source $RC_FILE"
      fi
    elif env -i HOME="$HOME" bash -i -c 'aixfy --help' >/dev/null 2>&1; then
      echo "Verified: 'aixfy' works from a fresh shell."
    else
      echo "Note: 'aixfy' is not on PATH in a fresh shell yet — restart your terminal or run: source $RC_FILE"
    fi
  fi
fi

echo ""
echo "Done. Restart your terminal (or: source $RC_FILE), then run:"
echo "  aixfy doctor"
echo "  aixfy --help"
