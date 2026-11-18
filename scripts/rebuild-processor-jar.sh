#!/bin/bash
# Manual rebuild of aixfy-processor.jar without Gradle (Gradle daemon TCP is
# blocked by the sandbox runtime). Mirrors aixfy-annotation-processor/build.gradle:
#   kotlinc (jvmTarget 1.8, serialization plugin) -> shadow uber jar -> ProGuard 7.4.2
set -euo pipefail
export JAVA_HOME=/home/hatch/workspace/tools/jdk-17
export PATH="$JAVA_HOME/bin:$PATH"
unset JDK_JAVA_OPTIONS

PROJ=/home/hatch/workspace/aixfy-cli-go/aixfy-annotation-processor
M2=/home/hatch/.gradle/caches/modules-2/files-2.1
J9=/home/hatch/.gradle/caches/jars-9
WORK=/tmp/processor-rebuild
rm -rf "$WORK"; mkdir -p "$WORK/classes" "$WORK/uber"

find_jar() { find "$M2" -name "$1" 2>/dev/null | grep -v sources | head -1; }
KOTLINC=$(find_jar "kotlin-compiler-embeddable-1.9.24.jar")
SER_PLUGIN=$(find_jar "kotlin-serialization-compiler-plugin-embeddable-1.9.24.jar")
STDLIB=$(find_jar "kotlin-stdlib-1.9.24.jar")
STDLIB7=$(find_jar "kotlin-stdlib-jdk7-1.9.24.jar")
STDLIB8=$(find_jar "kotlin-stdlib-jdk8-1.9.24.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
COMMONMARK=$(find_jar "commonmark-0.19.0.jar")
AUTOLINK_EXT=$(find_jar "commonmark-ext-autolink-0.19.0.jar")
TASKLIST_EXT=$(find_jar "commonmark-ext-task-list-items-0.19.0.jar")
AUTOLINK=$(find_jar "autolink-0.10.0.jar")
KAML=$(find_jar "kaml-jvm-0.47.0.jar")
SER_CORE=$(find_jar "kotlinx-serialization-core-jvm-1.4.0.jar")
SNAKE=$(find_jar "snakeyaml-engine-2.3.jar")
AUTOSVC_ANN=$(find_jar "auto-service-annotations-1.0.1.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-1.9.24.jar")
SHADED_JSON="$PROJ/libs/shaded-json.jar"
ANDROID_RT="/home/hatch/workspace/aixfy-cli-go/lib/appinventor/AndroidRuntime.jar"
PROGUARD=$(find_jar "proguard-base-7.4.2.jar")
PROGUARD_CORE=$(find_jar "proguard-core-9.1.1.jar")
PG_STDLIB8=$(find_jar "kotlin-stdlib-jdk8-1.7.20.jar")
PG_GSON=$(find_jar "gson-2.9.0.jar")
PG_LOG4J_API=$(find_jar "log4j-api-2.19.0.jar")
PG_LOG4J_CORE=$(find_jar "log4j-core-2.19.0.jar")
PG_JSON=$(find_jar "json-20220924.jar")

for j in "$KOTLINC" "$SER_PLUGIN" "$STDLIB" "$STDLIB7" "$STDLIB8" "$ANNOT" "$COMMONMARK" "$AUTOLINK_EXT" "$TASKLIST_EXT" "$AUTOLINK" "$KAML" "$SER_CORE" "$SNAKE" "$AUTOSVC_ANN" "$SHADED_JSON" "$ANDROID_RT" "$PROGUARD" "$PROGUARD_CORE" "$PG_STDLIB8" "$PG_GSON" "$PG_LOG4J_API" "$PG_LOG4J_CORE" "$PG_JSON" "$TROVE" "$SCRIPT_RT"; do
  [ -f "$j" ] || { echo "MISSING: $j"; exit 1; }
done
echo "all jars found"

CP="$STDLIB:$STDLIB7:$STDLIB8:$ANNOT:$COMMONMARK:$AUTOLINK_EXT:$TASKLIST_EXT:$AUTOLINK:$KAML:$SER_CORE:$SNAKE:$AUTOSVC_ANN:$SHADED_JSON:$ANDROID_RT"

echo "=== compiling ==="
# shellcheck disable=SC2046
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -cp "$CP" -d "$WORK/classes" -jvm-target 1.8 \
  -Xplugin="$SER_PLUGIN" \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

echo "=== shadow uber jar ==="
cd "$WORK/uber"
for j in "$STDLIB" "$STDLIB7" "$STDLIB8" "$ANNOT" "$COMMONMARK" "$AUTOLINK_EXT" "$TASKLIST_EXT" "$AUTOLINK" "$KAML" "$SER_CORE" "$SNAKE" "$SHADED_JSON"; do
  unzip -o -q "$j"
done
cp -r "$WORK/classes/"* .
cp -r "$PROJ/src/main/resources/"* . 2>/dev/null || true
# merge META-INF/services (append, dedupe) - only the processor service exists, keep as is
rm -f META-INF/*.SF META-INF/*.DSA META-INF/*.RSA
find . -name "LICENSE*" -o -name "NOTICE*" -o -name "about.html" -o -name "readme.txt" | xargs -r rm -f
rm -rf META-INF/maven META-INF/licenses
"$JAVA_HOME/bin/jar" cf "$WORK/uber.jar" .
echo "uber jar: $(du -h "$WORK/uber.jar" | cut -f1)"

echo "=== proguard ==="
cat > "$WORK/proguard.conf" <<EOF
-injars $WORK/uber.jar
-outjars $WORK/obfuscated.jar
-libraryjars $JAVA_HOME/jmods(!**.jar;!module-info.class)
-include $PROJ/proguard-rules.pro
EOF
java -cp "$PROGUARD:$PROGUARD_CORE:$PG_STDLIB8:$PG_GSON:$PG_LOG4J_API:$PG_LOG4J_CORE:$PG_JSON" proguard.ProGuard @"$WORK/proguard.conf"
echo "obfuscated jar: $(du -h "$WORK/obfuscated.jar" | cut -f1) bytes: $(stat -c %s "$WORK/obfuscated.jar")"
cp "$WORK/obfuscated.jar" /home/hatch/workspace/aixfy-cli-go/lib/tools/aixfy-processor.jar
ls -la /home/hatch/workspace/aixfy-cli-go/lib/tools/aixfy-processor.jar
