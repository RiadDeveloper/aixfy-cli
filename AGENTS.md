# aixfy-cli-go — working notes

## Processor jar rebuild (no Gradle)
Gradle 7.4.2 cannot run in this sandbox: the runtime blocks Java
localhost TCP, so the Gradle daemon handshake fails ("Unexpected type
tag 109"). Rebuild `lib/tools/aixfy-processor.jar` by hand instead:
`scripts/rebuild-processor-jar.sh` — kotlinc 1.9.24 (embeddable, from
the Gradle cache) with the serialization plugin, then a manual shadow
jar, then ProGuard 7.4.2 + proguard-core 9.1.1 (that is the version
proguard-base 7.4.2 actually depends on) with its log4j/gson deps.
Verify the rebuilt jar by building a real project and checking
`component_build_infos.json`.

## Manifest components must survive shrinking
Two bugs (fixed 2026-11-18) silently dropped every AAR-declared
manifest component from built apps:
1. The merger writes `<android:application>` (namespaced); the
   processor compared the parent name against unprefixed
   `"application"`, so every application element stringified to `""`
   in `component_build_infos.json` "activities". Fixed in
   `MetadataGenerator.kt` (compare local names).
2. Manifest classes were only kept with `-m/--keep-manifest`
   (default off), so ProGuard/R8 renamed or removed them. Now
   `gatherProguardRules` always keeps the merged manifest's
   components (build.go). The `-m` flag stays for compatibility.
Without both fixes, push receivers, AdActivity, WorkManager
services, etc. never reached the built app's manifest.

## Helper blocks (dropdowns and assets)
Fixed 2026-11-18 against MIT's official helper-block PDFs. The
rules a future change must not break:
- @Options/@Asset are TYPE_USE annotations. On a return type
  (`public @Options(X.class) String foo()`) they live on the return
  type, not the method — read them via annotation mirrors
  (AixfyHelperType.tryFrom), never plain getAnnotation(). The
  getter helper comes from the method element (Property.kt), not
  from returnType.asElement().
- Option `deprecated` in components.json MUST be the string
  "true"/"false" — the Designer filters on `option.deprecated ==
  "true"` and a JSON boolean is never equal to that string in JS.
- Java puts TYPE_USE annotations in the type string, so strip them
  with cleanTypeName() (Utils.kt) before YAIL conversion, or a
  getter and its setter convert to different types.
- The analyzer is regex-based: stripAnnotations() must run before
  the method regex sees a declaration line, or @Options/@Asset
  break param parsing (parens, commas, braces).
- Option descriptions in docs come from the Javadoc comment on each
  enum constant (AixfyHelper.kt reads it via
  AixfyHelperSingleton.elementUtils.getDocComment; MIT's processor
  leaves description "" because reflection cannot see Javadoc).
  The docs generator renders "`NAME` (description)" when the
  description is non-empty, plain "`NAME`" otherwise. Constants
  without Javadoc are unaffected.
- The processor's helper classloader gets the extension's
  dependency jars through the AIXFY_DEPENDENCY_CLASSPATH env var
  (set by build.go); without it, an OptionList enum from a
  dependency jar fails to load. Test projects:
  ~/workspace/helper-test/HelperTest2 (upgrade + native paths,
  @Asset, @Deprecated, OptionList<Integer>) and HelperTest3
  (multiple @Default, dep-jar enum).
