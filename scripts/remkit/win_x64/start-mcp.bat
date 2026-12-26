@echo off
chcp 65001 >nul
setlocal
cd /d "%~dp0"

set "CONFIG=%~dp0config.json"
set "TARGET=remote"
set "LISTEN=127.0.0.1:9877"

title remkit MCP HTTP Server (%LISTEN%)

echo ==================================================
echo   remkit MCP HTTP Server
echo   Config : %CONFIG%
echo   Target : %TARGET%
echo   MCP URL: http://%LISTEN%/mcp
echo ==================================================
echo.

echo [1/2] Checking remote agent connectivity...
"%~dp0remkit.exe" --config "%CONFIG%" --target "%TARGET%" ping
if errorlevel 1 (
    echo [WARN] Ping failed. Continuing to start MCP server anyway...
)
echo.

echo [2/2] Starting remkit MCP HTTP server...
echo Press Ctrl+C to stop.
echo.
"%~dp0remkit.exe" mcp --config "%CONFIG%" --target "%TARGET%" --transport http --listen "%LISTEN%"

echo.
echo remkit MCP server exited with code %errorlevel%.
pause
