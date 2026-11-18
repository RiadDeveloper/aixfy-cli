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
