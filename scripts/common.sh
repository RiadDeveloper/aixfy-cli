# common.sh — shared bootstrap for the rebuild scripts in this directory.
# Source it, do not run it:
#   source "$(dirname "${BASH_SOURCE[0]}")/common.sh"
# It sets REPO_ROOT (the repo root, derived from this file's location —
# this file lives in scripts/, so scripts/.. is the root), HOME_DIR
# (defaults to $HOME, overridable with AIXFY_HOME_DIR), and JAVA_HOME
# (a caller-set JAVA_HOME is respected; otherwise the sandbox JDK is
# used when it exists). It also puts the JDK first on PATH and unsets
# JDK_JAVA_OPTIONS, which would otherwise leak into the child JVMs.
# The six rebuild-*.sh scripts used to carry this block verbatim; a
# fix to the fallback in one of them silently diverged the others,
# so it lives here once.
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOME_DIR="${AIXFY_HOME_DIR:-$HOME}"
# Respect a JAVA_HOME the caller already set; otherwise fall back to the
# sandbox JDK when it exists (the hardcoded path is sandbox-only and
# does not exist on a normal dev machine).
if [ -z "${JAVA_HOME:-}" ] || [ ! -x "$JAVA_HOME/bin/java" ]; then
  if [ -x "$HOME_DIR/workspace/tools/jdk-17/bin/java" ]; then
    export JAVA_HOME="$HOME_DIR/workspace/tools/jdk-17"
  else
    echo "Error: no usable JDK found (set JAVA_HOME to a JDK 17+)." >&2
    exit 1
  fi
fi
export PATH="$JAVA_HOME/bin:$PATH"
unset JDK_JAVA_OPTIONS
