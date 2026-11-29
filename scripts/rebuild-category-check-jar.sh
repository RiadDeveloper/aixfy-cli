#!/bin/bash
# rebuild-category-check-jar.sh — build tools/aixfy-category-check.jar
# from aixfy-category-check/ (pure Java, zero dependencies).
#
# The jar is the typing-time half of the extension-category rule: it
# reports a wrong @DesignerComponent category as an error while the
# author types, in VS Code / Eclipse (via .factorypath) and IntelliJ
# (via .idea/compiler.xml). The editors run it themselves, so — unlike
# the full processor — it is deliberately UNGATED (no token): see the
# header comment in CategoryCheckProcessor.java. It is diagnostic-only
# (no file writes, no env reads, no class loading), so the gate buys
# nothing here.
#
# Packing follows scripts/rebuild-processor-jar.sh: Python zipfile,
# NOT `jar cf` (the `jar` tool synthesizes a module-info.class for
# the whole jar and mangles non-ASCII entry names), deterministic
# 1980-01-01 timestamps, sorted entries. Rebuild the jar after editing
# the processor source, and commit the rebuilt jar — it ships in the
# tool tree (and in the Android bundle) like any other tool file.
# Regenerate the local tools manifest afterwards with
# ./scripts/regenerate-tools-manifest.sh (it is gitignored install
# state, regenerated whenever a jar changes).
#
# Needs: a JDK (JAVA_HOME or java on PATH) and python3.
set -euo pipefail

# Shared JDK bootstrap (repo root, sandbox JDK fallback): scripts/common.sh.
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

SRC="$REPO_ROOT/aixfy-category-check"
OUT_JAR="$REPO_ROOT/tools/aixfy-category-check.jar"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/category-check"
rm -rf "$WORK"; mkdir -p "$WORK/classes"

[ -f "$SRC/src/main/java/com/riaddeveloper/aixfy/categorycheck/CategoryCheckProcessor.java" ] \
  || { echo "Error: processor source not found under $SRC" >&2; exit 1; }
SVC_FILE="$SRC/src/main/resources/META-INF/services/javax.annotation.processing.Processor"
[ -f "$SVC_FILE" ] || { echo "MISSING: $SVC_FILE (processor service registration)" >&2; exit 1; }

echo "=== compiling ==="
# -source/-target 8: the class must run on any JDK the tool
# supports (11+), and the processor uses nothing newer. -g:none
# keeps the class deterministic. -encoding UTF-8: the source
# carries em dashes (the error string must match Engine.kt's
# wording exactly), and javac's default encoding follows the
# platform locale — US-ASCII in this sandbox, which cannot read
# them at all.
"$JAVA_HOME/bin/javac" -encoding UTF-8 -source 8 -target 8 -g:none -Xlint:-options \
  -d "$WORK/classes" \
  "$SRC/src/main/java/com/riaddeveloper/aixfy/categorycheck/CategoryCheckProcessor.java"
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

echo "=== packing ==="
mkdir -p "$WORK/classes/META-INF/services"
cp "$SVC_FILE" "$WORK/classes/META-INF/services/javax.annotation.processing.Processor"
# The jar's own manifest, fixed content: the `jar` tool would
# generate one with a current timestamp instead.
printf 'Manifest-Version: 1.0\n' > "$WORK/classes/META-INF/MANIFEST.MF"
# Pack with Python zipfile, NOT `jar cf`: the `jar` tool synthesizes
# a module-info.class for the whole jar (see rebuild-processor-jar.sh).
python3 - "$WORK/classes" "$WORK/category-check.jar" <<'PYEOF'
import os, sys, zipfile
src, dst = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(dst, "w", zipfile.ZIP_DEFLATED) as z:
    for root, dirs, files in os.walk(src):
        dirs.sort()
        for f in sorted(files):
            path = os.path.join(root, f)
            arc = os.path.relpath(path, src).replace(os.sep, "/")
            zi = zipfile.ZipInfo(arc, date_time=(1980, 1, 1, 0, 0, 0))
            zi.compress_type = zipfile.ZIP_DEFLATED
            zi.external_attr = 0o644 << 16
            z.writestr(zi, open(path, "rb").read())
PYEOF
cp "$WORK/category-check.jar" "$OUT_JAR"
echo "packed $OUT_JAR ($(wc -c < "$OUT_JAR" | tr -d ' ') bytes)"

echo "=== signing ==="
# Shade first, sign last (docs/jar-security.md: jarsigner is
# provenance, not enforcement — the Go-side manifest check is).
source "$REPO_ROOT/scripts/jar-security-keys.sh"
jarsec_sign_jar "$OUT_JAR"

echo "=== smoke check ==="
# javac discovers the processor through this services file; a rebuild
# that lost it would silently produce no diagnostics.
unzip -p "$OUT_JAR" META-INF/services/javax.annotation.processing.Processor | grep -q CategoryCheckProcessor \
  || { echo "SMOKE FAIL: META-INF/services/javax.annotation.processing.Processor missing or does not name CategoryCheckProcessor" >&2; exit 1; }
echo "services file OK: $(unzip -p "$OUT_JAR" META-INF/services/javax.annotation.processing.Processor)"
# The shipped jar carries no root module-info.class; assert the layout
# explicitly, as the relocator script does.
python3 - "$OUT_JAR" <<'PYEOF'
import sys, zipfile
names = zipfile.ZipFile(sys.argv[1]).namelist()
assert "module-info.class" not in names, "SMOKE FAIL: spurious root module-info.class"
print("module-info layout OK")
PYEOF
# jarsigner provenance: the shipped jar must carry a valid signature.
jarsec_verify_jar "$OUT_JAR"

# The processor must refuse a wrong category and stay silent on a
# right one and on an unset one. The fixtures are minimal sources
# against the bundled AndroidRuntime.jar (which carries
# @DesignerComponent and ComponentCategory).
SMOKE_PROC="$WORK/proc-check"
mkdir -p "$SMOKE_PROC"
ANDROID_RT="$REPO_ROOT/runtime/AndroidRuntime.jar"
cat > "$SMOKE_PROC/Bad.java" <<'EOF'
package smoke;
import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.common.ComponentCategory;
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;
import com.google.appinventor.components.runtime.ComponentContainer;
@DesignerComponent(version = 1, description = "x", category = ComponentCategory.LAYOUT)
public class Bad extends AndroidNonvisibleComponent {
    public Bad(ComponentContainer c) { super(c.$form()); }
}
EOF
cat > "$SMOKE_PROC/Good.java" <<'EOF'
package smoke;
import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.common.ComponentCategory;
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;
import com.google.appinventor.components.runtime.ComponentContainer;
@DesignerComponent(version = 1, description = "x", category = ComponentCategory.EXTENSION)
public class Good extends AndroidNonvisibleComponent {
    public Good(ComponentContainer c) { super(c.$form()); }
}
EOF
cat > "$SMOKE_PROC/Unset.java" <<'EOF'
package smoke;
import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;
import com.google.appinventor.components.runtime.ComponentContainer;
@DesignerComponent(version = 1, description = "x")
public class Unset extends AndroidNonvisibleComponent {
    public Unset(ComponentContainer c) { super(c.$form()); }
}
EOF
PROC="com.riaddeveloper.aixfy.categorycheck.CategoryCheckProcessor"
if "$JAVA_HOME/bin/javac" -cp "$ANDROID_RT" -processorpath "$OUT_JAR" \
    -processor "$PROC" -proc:only -d "$SMOKE_PROC" "$SMOKE_PROC/Bad.java" > "$WORK/bad.log" 2>&1; then
  echo "SMOKE FAIL: LAYOUT category compiled clean (expected an error)"; cat "$WORK/bad.log"; exit 1
fi
grep -q "has category LAYOUT" "$WORK/bad.log" \
  && grep -q "must be ComponentCategory.EXTENSION" "$WORK/bad.log" \
  || { echo "SMOKE FAIL: LAYOUT error did not carry the category message:"; cat "$WORK/bad.log"; exit 1; }
echo "LAYOUT refused OK: $(grep 'has category LAYOUT' "$WORK/bad.log" | head -1)"
"$JAVA_HOME/bin/javac" -cp "$ANDROID_RT" -processorpath "$OUT_JAR" \
  -processor "$PROC" -proc:only -d "$SMOKE_PROC" "$SMOKE_PROC/Good.java" > "$WORK/good.log" 2>&1 \
  || { echo "SMOKE FAIL: EXTENSION category errored:"; cat "$WORK/good.log"; exit 1; }
echo "EXTENSION clean OK"
"$JAVA_HOME/bin/javac" -cp "$ANDROID_RT" -processorpath "$OUT_JAR" \
  -processor "$PROC" -proc:only -d "$SMOKE_PROC" "$SMOKE_PROC/Unset.java" > "$WORK/unset.log" 2>&1 \
  || { echo "SMOKE FAIL: unset category errored:"; cat "$WORK/unset.log"; exit 1; }
echo "unset clean OK"
echo "smoke check passed"
