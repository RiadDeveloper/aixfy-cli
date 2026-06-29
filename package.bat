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

:: 3. Build AixfyC compiler driver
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

:: 4. Copy compiler & dependencies from project root
echo ==^> Bundling local compilers and libraries...
xcopy /E /I /Y "%AIXFY_HOME%\lib" "%DIST_DIR%\lib" > nul

echo.
echo ============================================================
echo [SUCCESS] Portable Go CLI package created under go-language-cli/dist/
echo Folder contains:
echo   - dist/aixfy.exe
echo   - dist/lib/
echo ============================================================
