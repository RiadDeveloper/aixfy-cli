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
mkdir "%DIST_DIR%\lib"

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
:: relocator and Gradle launcher, whose jars live in lib/tools/.)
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
        echo [ERROR] Annotation processor Gradle build failed.
        exit /b %GRADLE_ERR%
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-annotation-processor; using the existing lib\tools\aixfy-processor.jar
)

if exist "%AIXFY_HOME%\aixfy-desugar-core\gradlew.bat" (
    echo ==^> Rebuilding desugar jar...
    pushd "%AIXFY_HOME%\aixfy-desugar-core"
    call gradlew.bat copyDesugarJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if %GRADLE_ERR% neq 0 (
        echo [ERROR] Desugar Gradle build failed.
        exit /b %GRADLE_ERR%
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-desugar-core; using the existing lib\tools\aixfy-desugar.jar
)

if exist "%AIXFY_HOME%\aixfy-relocator\gradlew.bat" (
    echo ==^> Rebuilding relocator jar...
    pushd "%AIXFY_HOME%\aixfy-relocator"
    call gradlew.bat copyRelocatorJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if %GRADLE_ERR% neq 0 (
        echo [ERROR] Relocator Gradle build failed.
        exit /b %GRADLE_ERR%
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-relocator; using the existing lib\tools\aixfy-relocator.jar
)

if exist "%AIXFY_HOME%\aixfy-gradle-package\gradlew.bat" (
    echo ==^> Rebuilding Gradle launcher jar...
    pushd "%AIXFY_HOME%\aixfy-gradle-package"
    call gradlew.bat shadowJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if %GRADLE_ERR% neq 0 (
        echo [ERROR] Gradle launcher build failed.
        exit /b %GRADLE_ERR%
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-gradle-package; using the existing lib\tools\aixfy-gradle-9.9.2.jar
)

:: 4. Build AixfyC compiler driver
:: Same guard as step 3 (and as package.sh): a missing wrapper used
:: to abort the whole package run, while the other rebuilds warn and
:: keep the existing jar.
if exist "%AIXFY_HOME%\aixfy-kotlin-compiler\gradlew.bat" (
    echo ==^> Compiling and packaging custom AixfyC compiler driver...
    pushd "%AIXFY_HOME%\aixfy-kotlin-compiler"
    call gradlew.bat clean shadowJar --no-daemon -q
    set "GRADLE_ERR=!errorlevel!"
    popd
    if %GRADLE_ERR% neq 0 (
        echo [ERROR] AixfyC Gradle build failed.
        exit /b %GRADLE_ERR%
    )

    if not exist "%AIXFY_HOME%\lib\kotlin-compiler" mkdir "%AIXFY_HOME%\lib\kotlin-compiler"
    :: Verify the freshly built jar exists BEFORE deleting the old one:
    :: if the Gradle build produced nothing (rename/failure), deleting
    :: first would leave lib\ with no kotlin-compiler jar at all.
    if not exist "%AIXFY_HOME%\aixfy-kotlin-compiler\build\libs\kotlin-compiler-*.jar" (
        echo [ERROR] No kotlin-compiler-*.jar found in build output.
        exit /b 1
    )
    :: Delete any stale versioned jars so only the freshly built one remains
    del /Q "%AIXFY_HOME%\lib\kotlin-compiler\kotlin-compiler-*.jar" 2>nul
    :: Copy the newly built fat jar (Gradle names it based on archiveVersion in build.gradle.kts)
    for %%f in ("%AIXFY_HOME%\aixfy-kotlin-compiler\build\libs\kotlin-compiler-*.jar") do (
        copy /Y "%%f" "%AIXFY_HOME%\lib\kotlin-compiler\" > nul
        set "COPY_ERR=!errorlevel!"
        if !COPY_ERR! neq 0 (
            echo [ERROR] Failed to copy %%~nxf to lib\kotlin-compiler\.
            exit /b !COPY_ERR!
        )
        echo ==^> Installed: %%~nxf
    )
    if not exist "%AIXFY_HOME%\lib\kotlin-compiler\kotlin-compiler-*.jar" (
        echo [ERROR] Failed to install kotlin-compiler jar into lib\kotlin-compiler\.
        exit /b 1
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-kotlin-compiler; using the existing lib\kotlin-compiler\kotlin-compiler-*.jar
)

:: The Gradle launcher jar is a Git LFS file: a fresh clone without
:: `git lfs pull` only has a 134-byte pointer for it — fail fast instead
:: of shipping the pointer in dist/ (same guard as scripts/release.sh).
if not exist "%AIXFY_HOME%\lib\tools\aixfy-gradle-9.9.2.jar" (
    echo [ERROR] lib\tools\aixfy-gradle-9.9.2.jar not found — cannot package. Run 'git lfs pull' first.
    exit /b 1
)
for %%F in ("%AIXFY_HOME%\lib\tools\aixfy-gradle-9.9.2.jar") do set "GRADLE_JAR_SIZE=%%~zF"
if !GRADLE_JAR_SIZE! LEQ 1000 (
    echo [ERROR] lib\tools\aixfy-gradle-9.9.2.jar is only !GRADLE_JAR_SIZE! bytes — it is an LFS pointer, not the real jar. Run 'git lfs pull' first.
    exit /b 1
)

:: 5. Copy compiler & dependencies from project root.
:: lib\dependencies\ is the machine-local dependency store (rebuilt by
:: `aixfy sync`) — it must not ship in dist/.
echo ==^> Bundling local compilers and libraries...
xcopy /E /I /Y "%AIXFY_HOME%\lib" "%DIST_DIR%\lib" > nul
set "XCOPY_ERR=!errorlevel!"
if !XCOPY_ERR! neq 0 (
    echo [ERROR] Failed to copy lib\ directory to dist\ ^(xcopy error !XCOPY_ERR!^).
    exit /b !XCOPY_ERR!
)
if exist "%DIST_DIR%\lib\dependencies" rd /s /q "%DIST_DIR%\lib\dependencies"
:: Defensive: a working tree synced by an older aixfy still has
:: the store under its old name.
if exist "%DIST_DIR%\lib\repository" rd /s /q "%DIST_DIR%\lib\repository"
:: Machine-local user data must never ship in dist/.
if exist "%DIST_DIR%\lib\cache" rd /s /q "%DIST_DIR%\lib\cache"

:: 6. Smoke test: the built executable and every jar the Go code
:: resolves must exist in dist/ (the executable used to be missing
:: from this list: a failed copy in step 1 went unnoticed here too).
echo ==^> Verifying packaged tools...
set "MISSING=0"
for %%j in (
    "aixfy.exe"
    "lib\tools\aixfy-processor.jar"
    "lib\tools\aixfy-desugar.jar"
    "lib\tools\aixfy-relocator.jar"
    "lib\tools\aixfy-gradle-9.9.2.jar"
    "lib\tools\d8.jar"
    "lib\tools\jetifier.jar"
    "lib\tools\asm-9.6.jar"
    "lib\proguard\proguard-7.9.1.jar"
    "lib\tools\rt.jar"
    "lib\android\android-35\android.jar"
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
if not exist "%DIST_DIR%\lib\kotlin-compiler\kotlin-compiler-*.jar" (
    echo [ERROR] Missing in dist: lib\kotlin-compiler\kotlin-compiler-*.jar
    set "MISSING=1"
)
:: lib\appinventor\ is a whole tree, not one file: require at least
:: one jar in it (AndroidRuntime.jar at minimum).
if not exist "%DIST_DIR%\lib\appinventor\*.jar" (
    echo [ERROR] Missing in dist: lib\appinventor\ (no jars)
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
echo   - dist/lib/
echo ============================================================
