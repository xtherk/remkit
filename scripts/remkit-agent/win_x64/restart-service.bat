@echo off
chcp 65001 >nul
setlocal

powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0service.ps1" -Action restart
if errorlevel 1 (
    echo.
    pause
    exit /b 1
)
ping -n 3 127.0.0.1 >nul
