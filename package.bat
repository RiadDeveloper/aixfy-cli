@echo off
setlocal enabledelayedexpansion

echo ============================================================
echo   Aixfy Go CLI - Packaging Tool
echo ============================================================
echo.

:: 1. Build executable
echo ==^> Compiling Go executable...
go build -o aixfy.exe main.go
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
copy aixfy.exe "%DIST_DIR%\" > nul
del aixfy.exe
if exist "%AIXFY_HOME%\icon.png" (
    copy "%AIXFY_HOME%\icon.png" "%DIST_DIR%\" > nul
) else (
    echo [WARNING] Default icon.png not found at %AIXFY_HOME%\icon.png
)

:: 3. Rebuild the bundled Kotlin tools so dist/ ships fresh jars.
:: (Same steps as package.sh: annotation processor, desugarer and
:: relocator, whose jars live in lib/tools/.)
:: Uses the Gradle wrapper of each module; needs network on first run.
if exist "%AIXFY_HOME%\aixfy-annotation-processor\gradlew.bat" (
    echo ==^> Rebuilding annotation processor jar...
    pushd "%AIXFY_HOME%\aixfy-annotation-processor"
    call gradlew.bat copyProcessorJar --no-daemon -q
    popd
    if %errorlevel% neq 0 (
        echo [ERROR] Annotation processor Gradle build failed.
        exit /b %errorlevel%
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-annotation-processor; using the existing lib\tools\aixfy-processor.jar
)

if exist "%AIXFY_HOME%\aixfy-desugar-core\gradlew.bat" (
    echo ==^> Rebuilding desugar jar...
    pushd "%AIXFY_HOME%\aixfy-desugar-core"
    call gradlew.bat copyDesugarJar --no-daemon -q
    popd
    if %errorlevel% neq 0 (
        echo [ERROR] Desugar Gradle build failed.
        exit /b %errorlevel%
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-desugar-core; using the existing lib\tools\aixfy-desugar.jar
)

if exist "%AIXFY_HOME%\aixfy-relocator\gradlew.bat" (
    echo ==^> Rebuilding relocator jar...
    pushd "%AIXFY_HOME%\aixfy-relocator"
    call gradlew.bat copyRelocatorJar --no-daemon -q
    popd
    if %errorlevel% neq 0 (
        echo [ERROR] Relocator Gradle build failed.
        exit /b %errorlevel%
    )
) else (
    echo [WARNING] gradlew.bat not found in aixfy-relocator; using the existing lib\tools\aixfy-relocator.jar
)

:: 4. Build AixfyC compiler driver
echo ==^> Compiling and packaging custom AixfyC compiler driver...
pushd "%AIXFY_HOME%\aixfy-kotlin-compiler"
call gradlew.bat clean shadowJar
popd
if %errorlevel% neq 0 (
    echo [ERROR] AixfyC Gradle build failed.
    exit /b %errorlevel%
)

if not exist "%AIXFY_HOME%\lib\kotlin-compiler" mkdir "%AIXFY_HOME%\lib\kotlin-compiler"
:: Delete any stale versioned jars so only the freshly built one remains
del /Q "%AIXFY_HOME%\lib\kotlin-compiler\kotlin-compiler-*.jar" 2>nul
:: Copy the newly built fat jar (Gradle names it based on archiveVersion in build.gradle.kts)
for %%f in ("%AIXFY_HOME%\aixfy-kotlin-compiler\build\libs\kotlin-compiler-*.jar") do (
    copy /Y "%%f" "%AIXFY_HOME%\lib\kotlin-compiler\" > nul
    echo ==^> Installed: %%~nxf
)
if not exist "%AIXFY_HOME%\lib\kotlin-compiler\kotlin-compiler-*.jar" (
    echo [ERROR] No kotlin-compiler-*.jar found in build output.
    exit /b 1
)

:: 5. Copy compiler & dependencies from project root.
:: lib\repository\ is the machine-local Maven cache (rebuilt by
:: `aixfy sync`) — it must not ship in dist/.
echo ==^> Bundling local compilers and libraries...
xcopy /E /I /Y "%AIXFY_HOME%\lib" "%DIST_DIR%\lib" > nul
if exist "%DIST_DIR%\lib\repository" rd /s /q "%DIST_DIR%\lib\repository"

:: 6. Smoke test: every jar the Go code resolves must exist in dist/lib/
echo ==^> Verifying packaged tools...
set "MISSING=0"
for %%j in (
    "lib\tools\aixfy-processor.jar"
    "lib\tools\aixfy-desugar.jar"
    "lib\tools\aixfy-relocator.jar"
    "lib\tools\aixfy-gradle-9.9.1.jar"
    "lib\tools\d8.jar"
    "lib\tools\jetifier.jar"
    "lib\tools\asm-9.6.jar"
    "lib\kotlin-compiler\kotlin-compiler-1.9.24.jar"
    "lib\proguard\proguard-7.9.1.jar"
) do (
    if not exist "%DIST_DIR%\%%~j" (
        echo [ERROR] Missing in dist: %%~j
        set "MISSING=1"
    )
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
