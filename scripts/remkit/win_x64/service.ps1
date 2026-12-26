param(
    [ValidateSet("start", "stop", "restart", "status")]
    [string]$Action = "status",
    [string]$Target = "remote",
    [string]$Listen = "127.0.0.1:9877"
)

$ErrorActionPreference = "Stop"

$BaseDir    = $PSScriptRoot
$ExePath    = Join-Path $BaseDir "remkit.exe"
$ConfigPath = Join-Path $BaseDir "config.json"
$PidFile    = Join-Path $BaseDir "remkit-mcp.pid"
$LogDir     = Join-Path $BaseDir "logs"
$OutLog     = Join-Path $LogDir "mcp.out.log"
$ErrLog     = Join-Path $LogDir "mcp.err.log"
$McpUrl     = "http://$Listen/mcp"

function Get-ServiceProcesses {
    $found = @{}

    if (Test-Path $PidFile) {
        $rawPid = (Get-Content -Path $PidFile -ErrorAction SilentlyContinue | Select-Object -First 1)
        if ($rawPid -and ($rawPid.Trim() -match '^\d+$')) {
            $pidNum = [int]$rawPid.Trim()
            $proc = Get-Process -Id $pidNum -ErrorAction SilentlyContinue
            if ($proc -and $proc.ProcessName -eq "remkit") {
                $found[$pidNum] = $proc
            }
        }
    }

    try {
        $cimProcs = Get-CimInstance Win32_Process -Filter "Name='remkit.exe'" -ErrorAction SilentlyContinue
        foreach ($cp in $cimProcs) {
            if ($cp.CommandLine -and ($cp.CommandLine -like "*mcp*") -and ($cp.CommandLine -like "*$Listen*")) {
                $p = Get-Process -Id $cp.ProcessId -ErrorAction SilentlyContinue
                if ($p) {
                    $found[[int]$cp.ProcessId] = $p
                }
            }
        }
    } catch {
        # Ignore CIM query errors and fall back to PID file
    }

    return @($found.Values)
}

function Test-McpEndpoint {
    try {
        $body = '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}'
        $resp = Invoke-RestMethod -Uri $McpUrl -Method Post -ContentType "application/json" -Body $body -TimeoutSec 2 -ErrorAction Stop
        return ($null -ne $resp.result)
    } catch {
        return $false
    }
}

function Start-RemkitService {
    if (-not (Test-Path $ExePath)) {
        Write-Host "[ERROR] remkit.exe not found: $ExePath" -ForegroundColor Red
        exit 1
    }
    if (-not (Test-Path $ConfigPath)) {
        Write-Host "[ERROR] config.json not found: $ConfigPath" -ForegroundColor Red
        exit 1
    }

    $existing = Get-ServiceProcesses
    if ($existing.Count -gt 0) {
        $pids = ($existing | ForEach-Object { $_.Id }) -join ", "
        Write-Host "[OK] remkit MCP service is already running (PID: $pids)" -ForegroundColor Green
        Write-Host "     MCP URL: $McpUrl"
        exit 0
    }

    if (-not (Test-Path $LogDir)) {
        New-Item -ItemType Directory -Path $LogDir -Force | Out-Null
    }

    $argList = @(
        "mcp",
        "--config", "`"$ConfigPath`"",
        "--target", "`"$Target`"",
        "--transport", "http",
        "--listen", "`"$Listen`""
    )

    $proc = Start-Process -FilePath $ExePath `
        -ArgumentList $argList `
        -WorkingDirectory $BaseDir `
        -WindowStyle Hidden `
        -RedirectStandardOutput $OutLog `
        -RedirectStandardError $ErrLog `
        -PassThru

    $ready = $false
    for ($i = 0; $i -lt 25; $i++) {
        Start-Sleep -Milliseconds 200
        if ($proc.HasExited) {
            break
        }
        if (Test-McpEndpoint) {
            $ready = $true
            break
        }
    }

    if (-not $ready) {
        if (-not $proc.HasExited) {
            Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
        }
        Write-Host "[ERROR] Failed to start remkit MCP service." -ForegroundColor Red
        if (Test-Path $ErrLog) {
            Write-Host "--- Error log ($ErrLog) ---" -ForegroundColor Yellow
            Get-Content -Path $ErrLog -Tail 20
        }
        exit 1
    }

    Set-Content -Path $PidFile -Value $proc.Id -Encoding ASCII
    Write-Host "[OK] remkit MCP service started in background (no console window)." -ForegroundColor Green
    Write-Host "     PID    : $($proc.Id)"
    Write-Host "     Target : $Target"
    Write-Host "     MCP URL: $McpUrl"
    Write-Host "     Log    : $ErrLog"
    exit 0
}

function Stop-RemkitService {
    $procs = Get-ServiceProcesses
    if ($procs.Count -eq 0) {
        if (Test-Path $PidFile) {
            Remove-Item -Path $PidFile -Force -ErrorAction SilentlyContinue
        }
        Write-Host "[INFO] remkit MCP service is not running." -ForegroundColor Yellow
        exit 0
    }

    foreach ($p in $procs) {
        try {
            Stop-Process -Id $p.Id -Force -ErrorAction Stop
            $p.WaitForExit(3000) | Out-Null
            Write-Host "[OK] Stopped remkit MCP service (PID: $($p.Id))." -ForegroundColor Green
        } catch {
            Write-Host "[ERROR] Failed to stop PID $($p.Id): $($_.Exception.Message)" -ForegroundColor Red
            exit 1
        }
    }

    if (Test-Path $PidFile) {
        Remove-Item -Path $PidFile -Force -ErrorAction SilentlyContinue
    }
    exit 0
}

function Show-RemkitStatus {
    $procs = Get-ServiceProcesses
    if ($procs.Count -eq 0) {
        Write-Host "[STOPPED] remkit MCP service is not running." -ForegroundColor Yellow
        exit 1
    }

    $pids = ($procs | ForEach-Object { $_.Id }) -join ", "
    $healthy = Test-McpEndpoint
    if ($healthy) {
        Write-Host "[RUNNING] remkit MCP service is active and healthy." -ForegroundColor Green
    } else {
        Write-Host "[WARNING] Process is running (PID: $pids), but $McpUrl did not respond." -ForegroundColor Yellow
    }
    Write-Host "          PID    : $pids"
    Write-Host "          Target : $Target"
    Write-Host "          MCP URL: $McpUrl"
    Write-Host "          Log    : $ErrLog"
    if (Test-Path $ErrLog) {
        Write-Host ""
        Write-Host "--- Recent log ---"
        Get-Content -Path $ErrLog -Tail 10
    }
    exit 0
}

switch ($Action) {
    "start"   { Start-RemkitService }
    "stop"    { Stop-RemkitService }
    "restart" {
        $procs = Get-ServiceProcesses
        foreach ($p in $procs) {
            Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
            $p.WaitForExit(3000) | Out-Null
        }
        if (Test-Path $PidFile) { Remove-Item -Path $PidFile -Force -ErrorAction SilentlyContinue }
        Start-RemkitService
    }
    "status"  { Show-RemkitStatus }
}
