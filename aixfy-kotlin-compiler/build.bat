@echo off
setlocal enabledelayedexpansion

echo ============================================================
echo   AixfyC Kotlin Compiler Driver - Standalone Builder
echo ============================================================
echo.

set "PROJECT_DIR=%~dp0"
pushd "%PROJECT_DIR%"

echo ==^> Building fat compiler JAR using Gradle...
call gradlew.bat shadowJar

if %errorlevel% neq 0 (
    echo.
    echo [ERROR] Gradle build failed.
    popd
    pause
    exit /b %errorlevel%
)

popd

echo.
echo ============================================================
echo [SUCCESS] Standalone fat compiler JAR built successfully!
echo Path:
for %%f in ("build\libs\kotlin-compiler-*.jar") do echo   %%f
echo ============================================================
echo.
pause
