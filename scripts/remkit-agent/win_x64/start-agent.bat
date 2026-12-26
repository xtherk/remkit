@echo off
chcp 65001 >nul
setlocal
cd /d "%~dp0"

set "CONFIG=%~dp0agent.json"

title remkit-agent Server

echo ==================================================
echo   remkit-agent Server (Foreground)
echo   Config : %CONFIG%
echo ==================================================
echo.

if not exist "%~dp0remkit-agent.exe" (
    echo [ERROR] remkit-agent.exe not found in %~dp0
    pause
    exit /b 1
)

if not exist "%CONFIG%" (
    echo [INFO] agent.json not found, generating starter config...
    "%~dp0remkit-agent.exe" --init --config "%CONFIG%"
    if errorlevel 1 (
        echo [ERROR] Failed to initialize agent.json.
        pause
        exit /b 1
    )
    echo.
)

echo Starting remkit-agent...
echo Press Ctrl+C to stop.
echo.
"%~dp0remkit-agent.exe" --config "%CONFIG%"

echo.
echo remkit-agent exited with code %errorlevel%.
pause
