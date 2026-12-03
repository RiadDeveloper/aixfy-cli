@echo off
:: install.bat -- double-clickable wrapper for install.ps1.
:: PowerShell's execution policy blocks running .ps1 files by
:: double-click; this runs the installer with -ExecutionPolicy Bypass
:: for this one invocation only (nothing is changed permanently).
:: All arguments are passed through to install.ps1.
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1" %*
if %errorlevel% neq 0 (
    echo.
    echo Install failed -- see the error above.
    pause
    exit /b %errorlevel%
)
echo.
pause
