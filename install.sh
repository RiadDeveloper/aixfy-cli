#!/bin/bash
# install.sh -- install AIXFY (Linux / macOS), per-user, no sudo.
#
# What it installs, and where:
#   $HOME/.aixfy            (or $AIXFY_INSTALL / --install-dir)
#     aixfy                 the binary (aixfy.exe on Windows -- see install.ps1)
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
#   <install root>/icon.png           the user's own default icon -- the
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
#   curl -fsSL https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli/main/install.sh | bash
#   ./install.sh [--install-dir DIR] [--version vX.Y.Z] [--from-dir dist/]
#                [-y|--yes|--setup-path] [--no-modify-path] [--force]
#
#   --from-dir DIR   install from a local dist/ tree (binary + tool dirs) --
#                    no download. Used for local testing and air-gapped
#                    installs: ./package.sh && ./install.sh --from-dir dist/
#   --version vX.Y.Z install that release (default: latest available release).
#   -y / --yes       add the install dir to PATH without asking.
#   --no-modify-path do not touch shell rc files; print the manual line.
#   --force          install even if a checksum file is missing.
#   AIXFY_INSTALL    install location (overrides the default).
#   GITHUB_TOKEN     token for the private repo (release downloads).
#
# PATH handling (follows Deno/Bun/Flyctl): on a TTY it asks before
# editing your rc file (default yes); with -y, --no-modify-path or a
# non-TTY it does what the flag says. The edit is an idempotent,
# clearly-marked block -- running the installer twice never duplicates
# it. bash -> ~/.bashrc (or ~/.bash_profile when that exists / macOS),
# zsh -> ~/.zshrc, fish -> ~/.config/fish/config.fish.
#
# The installer NEVER installs a JDK. If javac is missing it says so
# and tells you where to get one (Adoptium Temurin 17+); aixfy needs
# your own JDK to build. Run `aixfy doctor` after installing a JDK.
set -euo pipefail

REPO="RiadDeveloper/aixfy-cli"
MIRROR_REPO="RiadDeveloper/aixfy-cli-go"
DEFAULT_INSTALL_DIR="${AIXFY_INSTALL:-$HOME/.aixfy}"
INSTALL_DIR="$DEFAULT_INSTALL_DIR"
VERSION=""
FROM_DIR=""
SETUP_PATH=""   # yes | no | "" (ask on TTY)
FORCE=false

while [ $# -gt 0 ]; do
  case "$1" in
    --install-dir) INSTALL_DIR="$2"; shift 2 ;;
    --install-dir=*) INSTALL_DIR="${1#*=}"; shift ;;
    --version) VERSION="$2"; shift 2 ;;
    --version=*) VERSION="${1#*=}"; shift ;;
    --from-dir) FROM_DIR="$2"; shift 2 ;;
    --from-dir=*) FROM_DIR="${1#*=}"; shift ;;
    -y|--yes|--setup-path) SETUP_PATH="yes"; shift ;;
    --no-modify-path) SETUP_PATH="no"; shift ;;
    --force) FORCE=true; shift ;;
    -h|--help) sed -n '2,40p' "$0"; exit 0 ;;
    *) echo "Error: unknown option '$1' (see --help)."; exit 1 ;;
  esac
done

# A leading ~ in --install-dir is the user's home, not a directory
# literally named ~.
case "$INSTALL_DIR" in
  "~"|"~/"*) INSTALL_DIR="$HOME${INSTALL_DIR#\~}" ;;
esac

TOTAL_STEPS=6

step() {
  printf "\n[%d/%d] %s\n" "$1" "$TOTAL_STEPS" "$2"
}

info() {
  printf "  %s\n" "$1"
}

ok() {
  printf "  [OK] %s\n" "$1"
}

warn() {
  printf "  [!] %s\n" "$1"
}

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "Error: '$1' is required but not installed or not on PATH."
    exit 1
  fi
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# verify_checksum <file> <expected-sha256-or-empty> <label>: refuse an
# unverified download unless --force was given.
verify_checksum() {
  local file="$1" expected="$2" label="$3"
  if [ -z "$expected" ]; then
    if $FORCE; then
      warn "No checksum for $label -- installing UNVERIFIED because --force was given."
      return 0
    fi
    echo "Error: no checksum found for $label -- refusing to install an unverified download. Re-run with --force to install it anyway."
    exit 1
  fi
  local actual
  actual=$(sha256_file "$file")
  if [ "$actual" != "$expected" ]; then
    echo "Error: SHA-256 mismatch for $label: expected $expected, got $actual."
    exit 1
  fi
  ok "Verified SHA-256 checksum for $label"
}

# github_api <path>: GET the GitHub API, with a token when one is set.
github_api() {
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    curl -fsSL -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/vnd.github+json" -H "User-Agent: aixfy-installer" "https://api.github.com$1"
  else
    curl -fsSL -H "Accept: application/vnd.github+json" -H "User-Agent: aixfy-installer" "https://api.github.com$1"
  fi
}

# github_asset <api-asset-url> <dest> <show-progress>: download a release asset.
# When show-progress is "yes", curl's live progress meter displays total size,
# downloaded size, and current download speed.
github_asset() {
  local url="$1" dest="$2" show_progress="${3:-no}"
  local curl_flags="-fsSL"
  if [ "$show_progress" = "yes" ]; then
    curl_flags="-fL"
  fi
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    curl $curl_flags -H "Authorization: token $GITHUB_TOKEN" -H "Accept: application/octet-stream" -H "User-Agent: aixfy-installer" -o "$dest" "$url"
  else
    curl $curl_flags -H "Accept: application/octet-stream" -H "User-Agent: aixfy-installer" -o "$dest" "$url"
  fi
}

# latest_tag_from_web <repo>: resolve the latest release tag via GitHub's
# web redirect (avoids the 60 req/hr unauthenticated GitHub API rate limit).
latest_tag_from_web() {
  local repo="$1" final_url tag
  final_url=$(curl -fsSL -o /dev/null -w '%{url_effective}' -H "User-Agent: aixfy-installer" "https://github.com/$repo/releases/latest" 2>/dev/null) || return 1
  case "$final_url" in
    */releases/tag/*)
      tag="${final_url##*/releases/tag/}"
      tag="${tag%%[?#]*}"
      if [ -n "$tag" ]; then
        printf '%s' "$tag"
        return 0
      fi
      ;;
  esac
  return 1
}

# fetch_latest_release <repo> <out-json>: try /releases/latest first; if
# unavailable (e.g. only prereleases exist), fall back to /releases?per_page=1.
fetch_latest_release() {
  local repo="$1" out="$2"
  if github_api "/repos/$repo/releases/latest" > "$out" 2>/dev/null; then
    return 0
  fi
  if github_api "/repos/$repo/releases?per_page=1" > "$out.list" 2>/dev/null; then
    # Extract the first release object from the JSON array if non-empty.
    if python3 -c "import json,sys; d=json.load(open('$out.list')); assert isinstance(d,list) and len(d)>0; json.dump(d[0], open('$out','w'))" 2>/dev/null; then
      rm -f "$out.list"
      return 0
    fi
    rm -f "$out.list"
  fi
  return 1
}

# asset_url <release-json-file> <asset-name>: the API URL of an asset,
# or empty when the release has no such asset.
asset_url() {
  python3 -c "import json,sys; d=json.load(open('$1')); print(next((a['url'] for a in d.get('assets',[]) if a['name']=='$2'),''))" 2>/dev/null \
    || {
      flat=$(tr -d '\n' < "$1")
      url=$(printf '%s' "$flat" | grep -o "\"url\": *\"[^\"]*\"[^}]*\"name\": *\"$2\"" | head -n 1 | sed -E 's/.*"url": *"([^"]*)".*/\1/')
      if [ -z "$url" ]; then
        url=$(printf '%s' "$flat" | grep -o "\"name\": *\"$2\"[^}]*\"url\": *\"[^\"]*\"" | head -n 1 | sed -E 's/.*"url": *"([^"]*)".*/\1/')
      fi
      printf '%s' "$url"
    }
}

# ==============================================================================
# Header
# ==============================================================================
printf "\n============================================================\n"
printf "  AIXFY CLI Installer (Linux / macOS)\n"
printf "============================================================\n"
info "Install directory : $INSTALL_DIR"

# ==============================================================================
# Step 1: Check environment & prepare staging
# ==============================================================================
step 1 "Checking environment & preparing staging"

OS="$(uname -s)"
ARCH="$(uname -m)"
case "$OS" in
  Linux) OS_NAME="linux" ;;
  Darwin) OS_NAME="apple-darwin" ;;
  *) echo "Error: unsupported OS '$OS' -- this script installs on Linux and macOS; on Windows use install.ps1."; exit 1 ;;
esac
case "$ARCH" in
  x86_64|amd64) ARCH_NAME="x86_64" ;;
  arm64|aarch64) ARCH_NAME="arm64" ;;
  *) echo "Error: unsupported architecture '$ARCH' -- no AIXFY release for it."; exit 1 ;;
esac
ARCHIVE="AIXFY-$ARCH_NAME-$OS_NAME.zip"
TOOLS_ARCHIVE=""
ok "Detected OS: $OS_NAME ($ARCH_NAME)"

need unzip
need mktemp
if [ -z "$FROM_DIR" ]; then
  need curl
fi
ok "Required tools available"

# Stage next to the install root (same filesystem, so moves are cheap)
# and remove any leftover stage from an interrupted run.
STAGE="$INSTALL_DIR.tmp"
rm -rf "$STAGE"
mkdir -p "$STAGE"
ok "Staging directory ready: $STAGE"

# ==============================================================================
# Step 2 & 3: Resolve release & download (or copy from --from-dir)
# ==============================================================================
if [ -n "$FROM_DIR" ]; then
  step 2 "Preparing local installation from $FROM_DIR"
  if [ ! -f "$FROM_DIR/aixfy" ]; then
    echo "Error: $FROM_DIR/aixfy not found -- --from-dir needs a dist/ tree (run ./package.sh first, or point at one)."
    exit 1
  fi
  missing=""
  for sub in platform runtime compilers optimizers tools; do
    if [ ! -d "$FROM_DIR/$sub" ]; then missing="$missing $sub"; fi
  done
  if [ -n "$missing" ]; then
    echo "Error: $FROM_DIR is missing tool dirs:$missing -- --from-dir needs a dist/ tree with the full tool tree."
    exit 1
  fi

  step 3 "Copying local distribution into staging"
  cp "$FROM_DIR/aixfy" "$STAGE/aixfy"
  for tool_dir in platform runtime compilers optimizers tools; do
    if [ -d "$FROM_DIR/$tool_dir" ]; then cp -R "$FROM_DIR/$tool_dir" "$STAGE/"; fi
  done
  if [ -f "$FROM_DIR/icon.png" ]; then cp "$FROM_DIR/icon.png" "$STAGE/icon.png"; fi
  VERSION="local"
  ok "Staged local build from $FROM_DIR"
else
  step 2 "Resolving release from GitHub"
  RELEASE_JSON="$STAGE/release.json"
  ACTIVE_REPO="$REPO"
  USE_API=false
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    USE_API=true
  fi

  if [ -z "$VERSION" ]; then
    info "Fetching latest available release from $REPO ..."
    if $USE_API; then
      if ! fetch_latest_release "$REPO" "$RELEASE_JSON"; then
        warn "Primary repo unavailable; trying mirror $MIRROR_REPO ..."
        ACTIVE_REPO="$MIRROR_REPO"
        if ! fetch_latest_release "$MIRROR_REPO" "$RELEASE_JSON"; then
          echo "Error: could not reach the GitHub release API (if the repo is private, set GITHUB_TOKEN)."
          exit 1
        fi
      fi
      VERSION=$(python3 -c "import json; print(json.load(open('$RELEASE_JSON'))['tag_name'])" 2>/dev/null \
        || grep -o '"tag_name": *"[^"]*"' "$RELEASE_JSON" | head -n 1 | sed -E 's/.*"([^"]*)"$/\1/')
    else
      if VERSION=$(latest_tag_from_web "$REPO"); then
        ACTIVE_REPO="$REPO"
      else
        warn "Primary repo unavailable; trying mirror $MIRROR_REPO ..."
        if VERSION=$(latest_tag_from_web "$MIRROR_REPO"); then
          ACTIVE_REPO="$MIRROR_REPO"
        else
          USE_API=true
          ACTIVE_REPO="$REPO"
          if ! fetch_latest_release "$REPO" "$RELEASE_JSON"; then
            ACTIVE_REPO="$MIRROR_REPO"
            if ! fetch_latest_release "$MIRROR_REPO" "$RELEASE_JSON"; then
              echo "Error: could not determine the latest release (if the repo is private, set GITHUB_TOKEN)."
              exit 1
            fi
          fi
          VERSION=$(python3 -c "import json; print(json.load(open('$RELEASE_JSON'))['tag_name'])" 2>/dev/null \
            || grep -o '"tag_name": *"[^"]*"' "$RELEASE_JSON" | head -n 1 | sed -E 's/.*"([^"]*)"$/\1/')
        fi
      fi
    fi
    if [ -z "$VERSION" ]; then
      echo "Error: could not determine the latest release (if the repo is private, set GITHUB_TOKEN)."
      exit 1
    fi
    ok "Latest release resolved: $VERSION (from $ACTIVE_REPO)"
  else
    info "Using specified release $VERSION ..."
    if $USE_API; then
      if ! github_api "/repos/$REPO/releases/tags/$VERSION" > "$RELEASE_JSON"; then
        warn "Primary repo unavailable; trying mirror $MIRROR_REPO ..."
        ACTIVE_REPO="$MIRROR_REPO"
        if ! github_api "/repos/$MIRROR_REPO/releases/tags/$VERSION" > "$RELEASE_JSON"; then
          echo "Error: could not fetch release $VERSION from GitHub (if the repo is private, set GITHUB_TOKEN)."
          exit 1
        fi
      fi
    fi
    ok "Release resolved: $VERSION"
  fi

  TOOLS_ARCHIVE="AIXFY-tools-$VERSION.zip"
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
      echo "Error: release $VERSION has no $TOOLS_ARCHIVE asset -- a fresh install needs the full tool tree, not just the binary."
      exit 1
    fi
  else
    BASE_URL="https://github.com/$ACTIVE_REPO/releases/download/$VERSION"
    BIN_URL="$BASE_URL/$ARCHIVE"
    BIN_SUM_URL="$BASE_URL/$ARCHIVE.sha256"
    TOOLS_URL="$BASE_URL/$TOOLS_ARCHIVE"
    TOOLS_SUM_URL="$BASE_URL/$TOOLS_ARCHIVE.sha256"
  fi

  step 3 "Downloading & verifying release archives ($VERSION)"
  info "Downloading $ARCHIVE ..."
  github_asset "$BIN_URL" "$STAGE/$ARCHIVE" "yes"
  BIN_SUM=""
  if [ -n "$BIN_SUM_URL" ]; then
    if github_asset "$BIN_SUM_URL" "$STAGE/$ARCHIVE.sha256" "no" 2>/dev/null; then
      BIN_SUM=$(awk '{print $1}' "$STAGE/$ARCHIVE.sha256")
    fi
  fi
  verify_checksum "$STAGE/$ARCHIVE" "$BIN_SUM" "$ARCHIVE"

  info "Downloading $TOOLS_ARCHIVE (full tool tree) ..."
  github_asset "$TOOLS_URL" "$STAGE/$TOOLS_ARCHIVE" "yes"
  TOOLS_SUM=""
  if [ -n "$TOOLS_SUM_URL" ]; then
    if github_asset "$TOOLS_SUM_URL" "$STAGE/$TOOLS_ARCHIVE.sha256" "no" 2>/dev/null; then
      TOOLS_SUM=$(awk '{print $1}' "$STAGE/$TOOLS_ARCHIVE.sha256")
    fi
  fi
  verify_checksum "$STAGE/$TOOLS_ARCHIVE" "$TOOLS_SUM" "$TOOLS_ARCHIVE"

  info "Extracting $ARCHIVE ..."
  unzip -q -o "$STAGE/$ARCHIVE" -d "$STAGE/bin-extract"
  info "Extracting $TOOLS_ARCHIVE ..."
  # The tools archive holds the tool dirs at its top level
  # (platform/, runtime/, compilers/, optimizers/, tools/).
  unzip -q -o "$STAGE/$TOOLS_ARCHIVE" -d "$STAGE"
  mv "$STAGE/bin-extract/aixfy" "$STAGE/aixfy"
  rm -rf "$STAGE/bin-extract" "$STAGE/$ARCHIVE" "$STAGE/$TOOLS_ARCHIVE"
  ok "Archives extracted"
fi
chmod 755 "$STAGE/aixfy"

# ==============================================================================
# Step 4: Install files into target directory
# ==============================================================================
step 4 "Installing files to $INSTALL_DIR"

# Only the distribution's own files are replaced (binary, icon.png, and the
# managed tool dirs); anything else under the install root is left alone --
# including dependencies/, repository/, and cache/ (user data).
mkdir -p "$INSTALL_DIR"

# Copy to a temp name and rename over the old binary: cp truncates
# the destination in place, so replacing a running binary fails with
# "Text file busy" or corrupts it mid-write.
cp "$STAGE/aixfy" "$INSTALL_DIR/aixfy.new"
chmod 755 "$INSTALL_DIR/aixfy.new"
mv "$INSTALL_DIR/aixfy.new" "$INSTALL_DIR/aixfy"

# Preserve user's own default icon.png if it already exists.
if [ -f "$STAGE/icon.png" ] && [ ! -f "$INSTALL_DIR/icon.png" ]; then
  cp "$STAGE/icon.png" "$INSTALL_DIR/icon.png"
fi

for sub in platform runtime compilers optimizers tools; do
  if [ -d "$STAGE/$sub" ]; then
    rm -rf "$INSTALL_DIR/$sub.new" "$INSTALL_DIR/$sub.old"
    if ! cp -R "$STAGE/$sub" "$INSTALL_DIR/$sub.new"; then
      echo "Error: failed to install $sub/."
      rm -rf "$INSTALL_DIR/$sub.new"
      exit 1
    fi
    if [ -d "$INSTALL_DIR/$sub" ]; then
      mv "$INSTALL_DIR/$sub" "$INSTALL_DIR/$sub.old"
    fi
    if ! mv "$INSTALL_DIR/$sub.new" "$INSTALL_DIR/$sub"; then
      echo "Error: failed to install $sub/."
      mv "$INSTALL_DIR/$sub.old" "$INSTALL_DIR/$sub" 2>/dev/null
      exit 1
    fi
    rm -rf "$INSTALL_DIR/$sub.old"
  fi
done
rm -rf "$STAGE"

# Verify the install actually landed: a partial copy must fail loudly here.
missing=""
[ -f "$INSTALL_DIR/aixfy" ] || missing="$missing aixfy"
for sub in platform runtime compilers optimizers tools; do
  if [ ! -d "$INSTALL_DIR/$sub" ]; then missing="$missing $sub"; fi
done
if [ -n "$missing" ]; then
  echo "Error: install incomplete -- missing under $INSTALL_DIR:$missing."
  exit 1
fi
ok "Installed AIXFY $VERSION to $INSTALL_DIR"

# ==============================================================================
# Step 5: Configure environment (PATH & JDK check)
# ==============================================================================
step 5 "Configuring environment (PATH & JDK)"

USER_SHELL="$(basename "${SHELL:-bash}")"
RC_FILE=""
PATH_LINE=""
case "$USER_SHELL" in
  fish)
    RC_FILE="$HOME/.config/fish/config.fish"
    PATH_LINE="set -gx PATH $INSTALL_DIR \$PATH"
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
  case ":$PATH:" in
    *":$INSTALL_DIR:"*) return 0 ;;
  esac
  return 1
}

do_setup="no"
if already_on_path; then
  ok "PATH already includes $INSTALL_DIR"
else
  if [ "$SETUP_PATH" = "yes" ]; then
    do_setup="yes"
  elif [ "$SETUP_PATH" = "no" ]; then
    do_setup="no"
  elif [ -t 0 ]; then
    printf "  Add %s to PATH in %s? [Y/n] " "$INSTALL_DIR" "$RC_FILE"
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
    if grep -qF "$PATH_LINE" "$RC_FILE"; then
      ok "PATH already includes $INSTALL_DIR in $RC_FILE"
    else
      {
        echo ""
        echo "# Added by aixfy installer"
        echo "$PATH_LINE"
      } >> "$RC_FILE"
      ok "Added $INSTALL_DIR to PATH in $RC_FILE"
    fi
  else
    warn "Skipped PATH setup. To add aixfy to PATH yourself, add this line to $RC_FILE:"
    info "$PATH_LINE"
  fi
fi

if command -v javac >/dev/null 2>&1; then
  ok "JDK found: $(javac -version 2>&1)"
else
  warn "No JDK found (javac is not on PATH). aixfy needs a JDK to build extensions."
  info "Install Adoptium Temurin 17+: https://adoptium.net/temurin/releases"
  info "Then run: aixfy doctor"
fi

# ==============================================================================
# Step 6: Verify installation
# ==============================================================================
step 6 "Verifying installation"

if [ -x "$INSTALL_DIR/aixfy" ]; then
  if "$INSTALL_DIR/aixfy" --help >/dev/null; then
    ok "Verified: $INSTALL_DIR/aixfy runs"
  else
    code=$?
    echo "Error: $INSTALL_DIR/aixfy --help failed (exit $code) -- the installed binary does not run. Remove $INSTALL_DIR and re-run the installer."
    exit 1
  fi
else
  echo "Error: $INSTALL_DIR/aixfy is not executable after install."
  exit 1
fi
if already_on_path || [ "$do_setup" = "yes" ]; then
  if [ "$USER_SHELL" = "fish" ]; then
    if env -i HOME="$HOME" fish -ic 'aixfy --help' >/dev/null 2>&1; then
      ok "Verified: 'aixfy' works from a fresh shell"
    else
      info "Note: 'aixfy' is not on PATH in a fresh shell yet -- restart your terminal or run: source $RC_FILE"
    fi
  elif [ "$USER_SHELL" = "zsh" ]; then
    if env -i HOME="$HOME" zsh -i -c 'aixfy --help' >/dev/null 2>&1; then
      ok "Verified: 'aixfy' works from a fresh shell"
    else
      info "Note: 'aixfy' is not on PATH in a fresh shell yet -- restart your terminal or run: source $RC_FILE"
    fi
  else
    if [ "$RC_FILE" = "$HOME/.bash_profile" ]; then
      if env -i HOME="$HOME" bash -l -c 'aixfy --help' >/dev/null 2>&1; then
        ok "Verified: 'aixfy' works from a fresh shell"
      else
        info "Note: 'aixfy' is not on PATH in a fresh shell yet -- restart your terminal or run: source $RC_FILE"
      fi
    elif env -i HOME="$HOME" bash -i -c 'aixfy --help' >/dev/null 2>&1; then
      ok "Verified: 'aixfy' works from a fresh shell"
    else
      info "Note: 'aixfy' is not on PATH in a fresh shell yet -- restart your terminal or run: source $RC_FILE"
    fi
  fi
fi

printf "\n============================================================\n"
printf "  AIXFY %s installed successfully!\n" "$VERSION"
printf "============================================================\n"
info "Restart your terminal (or: source $RC_FILE), then run:"
info "  aixfy doctor"
info "  aixfy --help"
printf "\n"
