@echo off
setlocal enabledelayedexpansion

echo ============================================================
echo   Aixfy Go CLI - Packaging Tool
echo ============================================================
echo.

:: 1. Build executable
echo ==^> Compiling Go executable...
set "CGO_ENABLED=0"
go build -trimpath -ldflags "-s -w" -o aixfy.exe main.go
if %errorlevel% neq 0 (
    echo [ERROR] Go compilation failed.
    exit /b %errorlevel%
)

set "AIXFY_HOME=%~dp0"

:: 2. Structure dist folder
echo ==^> Structuring dist/ directory...
set "DIST_DIR=dist"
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
:: NOTE: %errorlevel% must be captured into a variable immediately
:: after each `call gradlew.bat`, BEFORE popd: popd resets %errorlevel%
:: to 0 on success, so a check after popd could never fire. Inside the
:: parenthesised blocks below the capture uses !errorlevel! (delayed
:: expansion): %errorlevel% there would expand when the block is parsed,
:: i.e. before gradlew.bat has even run.
if exist "%AIXFY_HOME%\aixfy-annotation-processor\gradlew.bat" (
    echo ==^> Rebuilding annotation processor jar...
    pushd "%AIXFY_HOME%\aixfy-annotation-processor"
    call gradlew.bat copyProcessorJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if %GRADLE_ERR% neq 0 (
        echo [WARNING] Annotation processor Gradle build failed; keeping the existing tools\aixfy-processor.jar
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-annotation-processor; using the existing tools\aixfy-processor.jar
)

if exist "%AIXFY_HOME%\aixfy-desugar-core\gradlew.bat" (
    echo ==^> Rebuilding desugar jar...
    pushd "%AIXFY_HOME%\aixfy-desugar-core"
    call gradlew.bat copyDesugarJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if %GRADLE_ERR% neq 0 (
        echo [WARNING] Desugar Gradle build failed; keeping the existing tools\aixfy-desugar.jar
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-desugar-core; using the existing tools\aixfy-desugar.jar
)

if exist "%AIXFY_HOME%\aixfy-relocator\gradlew.bat" (
    echo ==^> Rebuilding relocator jar...
    pushd "%AIXFY_HOME%\aixfy-relocator"
    call gradlew.bat copyRelocatorJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if %GRADLE_ERR% neq 0 (
        echo [WARNING] Relocator Gradle build failed; keeping the existing tools\aixfy-relocator.jar
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-relocator; using the existing tools\aixfy-relocator.jar
)

if exist "%AIXFY_HOME%\aixfy-gradle-package\gradlew.bat" (
    echo ==^> Rebuilding Gradle launcher jar...
    pushd "%AIXFY_HOME%\aixfy-gradle-package"
    call gradlew.bat shadowJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if %GRADLE_ERR% neq 0 (
        echo [WARNING] Gradle launcher build failed; keeping the existing tools\aixfy-gradle-9.9.2.jar
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-gradle-package; using the existing tools\aixfy-gradle-9.9.2.jar
)

:: 4. Build AixfyC compiler driver
:: Same guard as step 3 (and as package.sh): a missing wrapper used
:: to abort the whole package run, while the other rebuilds warn and
:: keep the existing jar.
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
    if %GRADLE_ERR% neq 0 (
        echo [WARNING] AixfyC Gradle build failed; keeping the existing compilers\kotlin-compiler\kotlin-compiler-*.jar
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
    echo [WARNING] gradlew.bat not found in aixfy-kotlin-compiler; using the existing compilers\kotlin-compiler\kotlin-compiler-*.jar
)

:: The Gradle launcher jar is a Git LFS file: a fresh clone without
:: `git lfs pull` only has a 134-byte pointer for it — fail fast instead
:: of shipping the pointer in dist/ (same guard as scripts/release.sh).
if not exist "%AIXFY_HOME%\tools\aixfy-gradle-9.9.2.jar" (
    echo [ERROR] tools\aixfy-gradle-9.9.2.jar not found — cannot package. Run 'git lfs pull' first.
    exit /b 1
)
for %%F in ("%AIXFY_HOME%\tools\aixfy-gradle-9.9.2.jar") do set "GRADLE_JAR_SIZE=%%~zF"
if !GRADLE_JAR_SIZE! LEQ 1000 (
    echo [ERROR] tools\aixfy-gradle-9.9.2.jar is only !GRADLE_JAR_SIZE! bytes — it is an LFS pointer, not the real jar. Run 'git lfs pull' first.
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
    "tools\aixfy-relocator.jar"
    "tools\aixfy-gradle-9.9.2.jar"
    "optimizers\r8\d8.jar"
    "tools\jetifier.jar"
    "tools\asm-9.11.1.jar"
    "optimizers\proguard\proguard-7.9.1.jar"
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

echo.
echo ============================================================
echo [SUCCESS] Portable Go CLI package created under dist/
echo Folder contains:
echo   - dist/aixfy.exe
echo   - dist/platform/ dist/runtime/ dist/compilers/ dist/optimizers/ dist/tools/
echo ============================================================
