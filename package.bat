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

:: 3. Copy compiler & dependencies from project root
echo ==^> Bundling local compilers and libraries...
xcopy /E /I /Y "%AIXFY_HOME%\lib" "%DIST_DIR%\lib" > nul

echo.
echo ============================================================
echo [SUCCESS] Portable Go CLI package created under go-language-cli/dist/
echo Folder contains:
echo   - dist/aixfy.exe
echo   - dist/lib/
echo ============================================================
