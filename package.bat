@echo off
setlocal enabledelayedexpansion

echo ============================================================
echo   Aixfy Go CLI - Packaging Tool
echo ============================================================
echo.

:: 1. Build executable
echo ==^> Compiling Go executable...
set "CGO_ENABLED=0"
set "AIXFY_HOME=%~dp0"

:: Build from the repo root, not the caller's working directory
:: (C8R5-03): invoked from anywhere else the go build below failed
:: at once with "go.mod file not found", even though every other
:: path in this script is already absolute. %~dp0 always ends
:: with a backslash, so %AIXFY_HOME%dist below is absolute too.
cd /d "%AIXFY_HOME%"
if %errorlevel% neq 0 (
    echo [ERROR] Failed to change to the repo root %AIXFY_HOME%.
    exit /b %errorlevel%
)
go build -trimpath -ldflags "-s -w" -o aixfy.exe main.go
if %errorlevel% neq 0 (
    echo [ERROR] Go compilation failed.
    exit /b %errorlevel%
)

:: 2. Structure dist folder
echo ==^> Structuring dist/ directory...
set "DIST_DIR=%AIXFY_HOME%dist"
if exist "%DIST_DIR%" rd /s /q "%DIST_DIR%"
mkdir "%DIST_DIR%"

:: Copy executable and default files
:: Only delete the build output once the copy succeeded: an unchecked
:: copy followed by an unconditional del used to delete aixfy.exe even
:: when the copy had failed, losing the only built binary.
copy aixfy.exe "%DIST_DIR%\" > nul
if %errorlevel% neq 0 (
    echo [ERROR] Failed to copy aixfy.exe to dist/.
    exit /b %errorlevel%
)
del aixfy.exe
if exist "%AIXFY_HOME%\icon.png" (
    copy "%AIXFY_HOME%\icon.png" "%DIST_DIR%\" > nul
) else (
    echo [WARNING] Default icon.png not found at %AIXFY_HOME%\icon.png
)

:: 3. Rebuild the bundled Kotlin tools so dist/ ships fresh jars.
:: (Same steps as package.sh: annotation processor, desugarer,
:: relocator and Gradle launcher, whose jars live in tools/.)
:: Uses the Gradle wrapper of each module; needs network on first run.
:: A failed Gradle rebuild FAILS the run, like package.sh: keeping the
:: existing jar and printing [SUCCESS] shipped a stale jar as if
:: freshly built, and the regenerated manifest afterwards verified
:: the stale jars against their own fresh hashes, so nothing
:: downstream caught it. Failures — a failed rebuild, or a missing
:: wrapper, which means no rebuild at all — are accumulated in
:: GRADLE_FAILED / GRADLE_FAILED_LIST and the run aborts at the
:: gate after step 4, before the tool tree is copied into dist/.
:: The manual scripts/rebuild-*.sh scripts exist for environments
:: where Gradle cannot run — rebuild the failed jar with the
:: matching one, then re-run package.bat.
:: NOTE: %errorlevel% must be captured into a variable immediately
:: after each `call gradlew.bat`, BEFORE popd: popd resets %errorlevel%
:: to 0 on success, so a check after popd could never fire. Inside the
:: parenthesised blocks below the capture uses !errorlevel! (delayed
:: expansion): %errorlevel% there would expand when the block is parsed,
:: i.e. before gradlew.bat has even run. The failure checks below use
:: !GRADLE_ERR! for the same reason: %GRADLE_ERR% inside the block
:: would expand to the value from BEFORE the block ran — the
:: previous rebuild's result, or empty — so the check could never
:: fire on this rebuild's failure.
set "GRADLE_FAILED=0"
set "GRADLE_FAILED_LIST="
if exist "%AIXFY_HOME%\aixfy-annotation-processor\gradlew.bat" (
    echo ==^> Rebuilding annotation processor jar...
    pushd "%AIXFY_HOME%\aixfy-annotation-processor"
    call gradlew.bat copyProcessorJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if !GRADLE_ERR! neq 0 (
        echo [ERROR] Annotation processor Gradle build failed.
        set "GRADLE_FAILED=1"
        set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! tools\aixfy-processor.jar"
    )
) else (
    echo [ERROR] gradlew.bat not found in aixfy-annotation-processor; cannot rebuild tools\aixfy-processor.jar
    set "GRADLE_FAILED=1"
    set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! tools\aixfy-processor.jar"
)

if exist "%AIXFY_HOME%\aixfy-desugar-core\gradlew.bat" (
    echo ==^> Rebuilding desugar jar...
    pushd "%AIXFY_HOME%\aixfy-desugar-core"
    call gradlew.bat copyDesugarJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if !GRADLE_ERR! neq 0 (
        echo [ERROR] Desugar Gradle build failed.
        set "GRADLE_FAILED=1"
        set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! tools\aixfy-desugar.jar"
    )
) else (
    echo [ERROR] gradlew.bat not found in aixfy-desugar-core; cannot rebuild tools\aixfy-desugar.jar
    set "GRADLE_FAILED=1"
    set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! tools\aixfy-desugar.jar"
)

if exist "%AIXFY_HOME%\aixfy-relocator\gradlew.bat" (
    echo ==^> Rebuilding relocator jar...
    pushd "%AIXFY_HOME%\aixfy-relocator"
    call gradlew.bat copyRelocatorJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if !GRADLE_ERR! neq 0 (
        echo [ERROR] Relocator Gradle build failed.
        set "GRADLE_FAILED=1"
        set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! tools\aixfy-relocator.jar"
    )
) else (
    echo [ERROR] gradlew.bat not found in aixfy-relocator; cannot rebuild tools\aixfy-relocator.jar
    set "GRADLE_FAILED=1"
    set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! tools\aixfy-relocator.jar"
)

if exist "%AIXFY_HOME%\aixfy-gradle-package\gradlew.bat" (
    echo ==^> Rebuilding Gradle launcher jar...
    pushd "%AIXFY_HOME%\aixfy-gradle-package"
    call gradlew.bat shadowJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if !GRADLE_ERR! neq 0 (
        echo [ERROR] Gradle launcher build failed.
        set "GRADLE_FAILED=1"
        set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! tools\aixfy-gradle-9.9.3.jar"
    )
) else (
    echo [ERROR] gradlew.bat not found in aixfy-gradle-package; cannot rebuild tools\aixfy-gradle-9.9.3.jar
    set "GRADLE_FAILED=1"
    set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! tools\aixfy-gradle-9.9.3.jar"
)

:: 4. Build AixfyC compiler driver
:: Same fail-closed guard as step 3 (and as package.sh): a failed
:: rebuild, or a missing wrapper, records GRADLE_FAILED and the run
:: aborts at the gate below instead of installing a stale jar.
:: The stale build output is still deleted first, so if gradlew
:: fails the missing-jar check below fires as well.
if exist "%AIXFY_HOME%\aixfy-kotlin-compiler\gradlew.bat" (
    echo ==^> Compiling and packaging custom AixfyC compiler driver...
    pushd "%AIXFY_HOME%\aixfy-kotlin-compiler"
    :: Drop any stale build output first: if gradlew fails, the
    :: missing-jar check below must fire instead of installing a
    :: stale jar from a previous successful build.
    del /Q "%AIXFY_HOME%\aixfy-kotlin-compiler\build\libs\kotlin-compiler-*.jar" 2>nul
    call gradlew.bat clean shadowJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if !GRADLE_ERR! neq 0 (
        echo [ERROR] AixfyC Gradle build failed; no fresh jar was built.
        set "GRADLE_FAILED=1"
        set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! compilers\kotlin-compiler\kotlin-compiler-*.jar"
    )

    if not exist "%AIXFY_HOME%\compilers\kotlin-compiler" mkdir "%AIXFY_HOME%\compilers\kotlin-compiler"
    :: Verify the freshly built jar exists BEFORE deleting the old one:
    :: if the Gradle build produced nothing (rename/failure), deleting
    :: first would leave compilers\ with no kotlin-compiler jar at all.
    if not exist "%AIXFY_HOME%\aixfy-kotlin-compiler\build\libs\kotlin-compiler-*.jar" (
        echo [ERROR] No kotlin-compiler-*.jar found in build output.
        exit /b 1
    )
    :: Delete any stale versioned jars so only the freshly built one remains
    del /Q "%AIXFY_HOME%\compilers\kotlin-compiler\kotlin-compiler-*.jar" 2>nul
    :: Copy the newly built fat jar (Gradle names it based on archiveVersion in build.gradle.kts)
    for %%f in ("%AIXFY_HOME%\aixfy-kotlin-compiler\build\libs\kotlin-compiler-*.jar") do (
        copy /Y "%%f" "%AIXFY_HOME%\compilers\kotlin-compiler\" > nul
        set "COPY_ERR=!errorlevel!"
        if !COPY_ERR! neq 0 (
            echo [ERROR] Failed to copy %%~nxf to compilers\kotlin-compiler\.
            exit /b !COPY_ERR!
        )
        echo ==^> Installed: %%~nxf
    )
    if not exist "%AIXFY_HOME%\compilers\kotlin-compiler\kotlin-compiler-*.jar" (
        echo [ERROR] Failed to install kotlin-compiler jar into compilers\kotlin-compiler\.
        exit /b 1
    )
) else (
    echo [ERROR] gradlew.bat not found in aixfy-kotlin-compiler; cannot rebuild compilers\kotlin-compiler\kotlin-compiler-*.jar
    set "GRADLE_FAILED=1"
    set "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! compilers\kotlin-compiler\kotlin-compiler-*.jar"
)

:: No stale jars ship as SUCCESS: if any rebuild failed, stop here —
:: before the tool tree is copied into dist/ — with the full list.
:: Rebuild the failed jars with the matching scripts/rebuild-*.sh
:: scripts (or fix Gradle) and re-run package.bat. (Same rule as
:: package.sh.)
if "%GRADLE_FAILED%"=="1" (
    echo [ERROR] Packaging aborted: Gradle rebuild failed for:%GRADLE_FAILED_LIST%
    echo [ERROR] dist\ was NOT packaged with fresh jars.
    exit /b 1
)

:: The Gradle launcher jar is a Git LFS file: a fresh clone without
:: `git lfs pull` only has a 134-byte pointer for it — fail fast instead
:: of shipping the pointer in dist/ (same guard as scripts/release.sh).
if not exist "%AIXFY_HOME%\tools\aixfy-gradle-9.9.3.jar" (
    echo [ERROR] tools\aixfy-gradle-9.9.3.jar not found — cannot package. Run 'git lfs pull' first.
    exit /b 1
)
for %%F in ("%AIXFY_HOME%\tools\aixfy-gradle-9.9.3.jar") do set "GRADLE_JAR_SIZE=%%~zF"
if !GRADLE_JAR_SIZE! LEQ 1000 (
    echo [ERROR] tools\aixfy-gradle-9.9.3.jar is only !GRADLE_JAR_SIZE! bytes — it is an LFS pointer, not the real jar. Run 'git lfs pull' first.
    exit /b 1
)

:: 5. Copy the tool tree from the project root: exactly the five
:: managed dirs (platform\, runtime\, compilers\, optimizers\,
:: tools\). dependencies\ and cache\ are machine-local user data
:: (the dependency store, rebuilt by `aixfy sync`, and the CacheBox
:: indexes) -- they live at the root next to the tool dirs but must
:: never ship in dist/.
echo ==^> Bundling local compilers and libraries...
for %%d in (platform runtime compilers optimizers tools) do (
    xcopy /E /I /Y "%AIXFY_HOME%\%%d" "%DIST_DIR%\%%d" > nul
    set "XCOPY_ERR=!errorlevel!"
    if !XCOPY_ERR! neq 0 (
        echo [ERROR] Failed to copy %%d\ directory to dist\ ^(xcopy error !XCOPY_ERR!^).
        exit /b !XCOPY_ERR!
    )
)

:: 6. Smoke test: the built executable and every jar the Go code
:: resolves must exist in dist/ (the executable used to be missing
:: from this list: a failed copy in step 1 went unnoticed here too).
echo ==^> Verifying packaged tools...
set "MISSING=0"
for %%j in (
    "aixfy.exe"
    "tools\aixfy-processor.jar"
    "tools\aixfy-desugar.jar"
    "tools\aixfy-category-check.jar"
    "tools\desugar_jdk_libs-2.1.5.jar"
    "tools\desugar_jdk_libs_configuration-2.1.5.jar"
    "tools\aixfy-relocator.jar"
    "tools\aixfy-gradle-9.9.3.jar"
    "optimizers\r8\d8.jar"
    "tools\jetifier.jar"
    "tools\asm-9.11.1.jar"
    "optimizers\proguard\proguard-7.10.0.jar"
    "tools\rt.jar"
    "platform\android-36\android.jar"
) do (
    if not exist "%DIST_DIR%\%%~j" (
        echo [ERROR] Missing in dist: %%~j
        set "MISSING=1"
    )
)
:: The kotlin-compiler jar is checked by glob, not by versioned
:: name: the version lives in one place (the build output) and a
:: hardcoded name here drifted after the Phase 4 bump to 2.4.21
:: (package.sh was updated, this file was not) and failed every
:: Windows package run at the last step.
if not exist "%DIST_DIR%\compilers\kotlin-compiler\kotlin-compiler-*.jar" (
    echo [ERROR] Missing in dist: compilers\kotlin-compiler\kotlin-compiler-*.jar
    set "MISSING=1"
)
:: The Xtend driver jar is rebuilt by scripts/rebuild-aixfyxtend-jar.sh
:: (manual, needs the signing keys) — package.bat never rebuilds it, so
:: at minimum fail loudly when it is missing instead of shipping a
:: dist\ whose Xtend builds fail at runtime.
if not exist "%DIST_DIR%\compilers\xtend-compiler\*.jar" (
    echo [ERROR] Missing in dist: compilers\xtend-compiler\*.jar (rebuild with scripts/rebuild-aixfyxtend-jar.sh)
    set "MISSING=1"
)
:: runtime\ is a whole tree, not one file: require at least
:: one jar in it (AndroidRuntime.jar at minimum).
if not exist "%DIST_DIR%\runtime\*.jar" (
    echo [ERROR] Missing in dist: runtime\ (no jars)
    set "MISSING=1"
)
if "%MISSING%"=="1" (
    echo [ERROR] Packaging incomplete — see missing files above.
    exit /b 1
)
echo ==^> All bundled tools present.

:: 7. Regenerate the signed tools manifest into dist\ (C8-05): the
:: installers' -FromDir manifest copy had no producer — the only
:: producer, scripts\regenerate-tools-manifest.sh, writes to the
:: repo root, not dist\, so a local install always ran without
:: manifest enforcement. The manifest is generated AFTER the jars
:: are copied above: a stale repo-root manifest would mismatch the
:: fresh dist\ jars and the R-22 gate would refuse the install
:: outright, so the repo-root pair is never copied in. When the
:: signing keys are absent (a machine without them) warn and skip
:: — packaging must not fail for lack of keys; a manifest-less
:: dist\ installs with a warning, like an old release. The
:: regenerate script itself is bash, so without bash on PATH this
:: step is skipped the same way. C8R2-02: the manifest path needs
:: only the Ed25519 keypair, so only those two files are checked
:: here (a machine with them but no keystore / HMAC files must
:: still get a signed manifest). The checked dir is also handed to
:: the bash step as AIXFY_KEY_DIR (forward slashes, so Git Bash
:: reads it as-is): the script resolves keys under Git Bash $HOME
:: by default, which need not be %USERPROFILE% — a HOME override
:: used to make this check pass and the regenerate step fail, both
:: landing in the same warn-and-skip. With AIXFY_KEY_DIR set, the
:: script uses exactly the location checked above.
echo ==^> Regenerating signed tools manifest into dist\...
set "KEY_DIR=%USERPROFILE%\.config\aixfy\jar-security"
if defined AIXFY_KEY_DIR set "KEY_DIR=%AIXFY_KEY_DIR%"
set "KEYS_OK=1"
for %%k in (ed25519-private.pem ed25519-public.pem) do (
    if not exist "%KEY_DIR%\%%k" set "KEYS_OK=0"
)
where bash >nul 2>&1
if %errorlevel% neq 0 (
    echo [WARNING] bash not found — skipping tools manifest generation for dist\ (install.ps1 -FromDir dist\ will install without manifest enforcement).
) else if "%KEYS_OK%"=="0" (
    echo [WARNING] Signing keys not available — skipping tools manifest generation for dist\ (install.ps1 -FromDir dist\ will install without manifest enforcement).
) else (
    set "DIST_ABS=%AIXFY_HOME%dist"
    set "DIST_FWD=!DIST_ABS:\=/!"
    set "SCRIPT_FWD=%AIXFY_HOME%scripts\regenerate-tools-manifest.sh"
    set "SCRIPT_FWD=!SCRIPT_FWD:\=/!"
    set "AIXFY_KEY_DIR=!KEY_DIR:\=/!"
    bash "!SCRIPT_FWD!" "!DIST_FWD!"
    if !errorlevel! neq 0 (
        echo [WARNING] Failed to regenerate the tools manifest into dist\ — install.ps1 -FromDir dist\ will install without manifest enforcement.
    ) else (
        echo ==^> Signed tools manifest written to dist\.aixfy-tools-manifest.json
    )
)

echo.
echo ============================================================
echo [SUCCESS] Portable Go CLI package created under dist/
echo Folder contains:
echo   - dist/aixfy.exe
echo   - dist/platform/ dist/runtime/ dist/compilers/ dist/optimizers/ dist/tools/
echo ============================================================
