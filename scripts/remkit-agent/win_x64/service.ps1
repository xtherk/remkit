param(
    [ValidateSet("start", "stop", "restart", "status")]
    [string]$Action = "status",
    [string]$Config = "",
    [string]$Listen = ""
)

$ErrorActionPreference = "Stop"

$BaseDir    = $PSScriptRoot
$ExePath    = Join-Path $BaseDir "remkit-agent.exe"
$ConfigPath = if ([string]::IsNullOrWhiteSpace($Config)) { Join-Path $BaseDir "agent.json" } else { $Config }
$PidFile    = Join-Path $BaseDir "remkit-agent.pid"
$LogDir     = Join-Path $BaseDir "logs"
$OutLog     = Join-Path $LogDir "agent.out.log"
$ErrLog     = Join-Path $LogDir "agent.err.log"

function Read-AgentConfig {
    if (-not (Test-Path $ConfigPath)) {
        return $null
    }
    try {
        return (Get-Content -Path $ConfigPath -Raw -Encoding UTF8 | ConvertFrom-Json)
    } catch {
        Write-Host "[WARN] Failed to parse ${ConfigPath}: $($_.Exception.Message)" -ForegroundColor Yellow
        return $null
    }
}

function Get-ProbeAddress {
    param([string]$Addr)
    if ([string]::IsNullOrWhiteSpace($Addr)) {
        return "127.0.0.1:9876"
    }
    $trimmed = $Addr.Trim()
    if ($trimmed -match '^:(\d+)$') {
        return "127.0.0.1:$($Matches[1])"
    }
    if ($trimmed -match '^(0\.0\.0\.0|\*):(\d+)$') {
        return "127.0.0.1:$($Matches[2])"
    }
    if ($trimmed -match '^\[::\]:(\d+)$') {
        return "localhost:$($Matches[1])"
    }
    return $trimmed
}

function Get-EndpointInfo {
    $cfg = Read-AgentConfig

    $effectiveListen = $Listen
    if ([string]::IsNullOrWhiteSpace($effectiveListen)) {
        if ($null -ne $cfg -and -not [string]::IsNullOrWhiteSpace($cfg.listen)) {
            $effectiveListen = [string]$cfg.listen
        } else {
            $effectiveListen = "127.0.0.1:9876"
        }
    }

    $useTls = $false
    if ($null -ne $cfg) {
        if (($cfg.tls_self_signed -eq $true) -or (-not [string]::IsNullOrWhiteSpace($cfg.tls_cert))) {
            $useTls = $true
        }
    }

    $webUiEnabled = $true
    if ($null -ne $cfg -and $null -ne $cfg.web_ui) {
        $webUiEnabled = [bool]$cfg.web_ui
    }

    $scheme = if ($useTls) { "https" } else { "http" }
    $probeAddr = Get-ProbeAddress $effectiveListen

    return [PSCustomObject]@{
        Listen       = $effectiveListen
        Scheme       = $scheme
        ProbeAddr    = $probeAddr
        HealthUrl    = "${scheme}://${probeAddr}/healthz"
        WebUrl       = "${scheme}://${probeAddr}/"
        McpUrl       = "${scheme}://${probeAddr}/mcp"
        WebUiEnabled = $webUiEnabled
    }
}

function Get-ServiceProcesses {
    $found = @{}

    if (Test-Path $PidFile) {
        $rawPid = (Get-Content -Path $PidFile -ErrorAction SilentlyContinue | Select-Object -First 1)
        if ($rawPid -and ($rawPid.Trim() -match '^\d+$')) {
            $pidNum = [int]$rawPid.Trim()
            $proc = Get-Process -Id $pidNum -ErrorAction SilentlyContinue
            if ($proc -and $proc.ProcessName -eq "remkit-agent") {
                $found[$pidNum] = $proc
            }
        }
    }

    try {
        $resolvedExe = if (Test-Path $ExePath) { (Resolve-Path $ExePath).Path } else { $ExePath }
        $resolvedCfg = if (Test-Path $ConfigPath) { (Resolve-Path $ConfigPath).Path } else { $ConfigPath }
        $cimProcs = Get-CimInstance Win32_Process -Filter "Name='remkit-agent.exe'" -ErrorAction SilentlyContinue
        foreach ($cp in $cimProcs) {
            $matched = $false
            if ($cp.ExecutablePath -and ($cp.ExecutablePath -ieq $resolvedExe)) {
                $matched = $true
            } elseif ($cp.CommandLine -and ($cp.CommandLine -like "*$resolvedCfg*")) {
                $matched = $true
            } elseif (-not [string]::IsNullOrWhiteSpace($Listen) -and $cp.CommandLine -and ($cp.CommandLine -like "*$Listen*")) {
                $matched = $true
            }

            if ($matched) {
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

function Test-AgentEndpoint {
    param([string]$HealthUrl)
    $prevCallback = $null
    $changedCallback = $false
    try {
        if ($HealthUrl -like "https://*") {
            if ($PSVersionTable.PSVersion.Major -ge 6) {
                $resp = Invoke-RestMethod -Uri $HealthUrl -Method Get -TimeoutSec 2 -SkipCertificateCheck -ErrorAction Stop
                return $resp
            }
            if (-not ([System.Management.Automation.PSTypeName]'RemkitTlsBypass').Type) {
                Add-Type -TypeDefinition @"
using System.Net;
using System.Net.Security;
using System.Security.Cryptography.X509Certificates;
public static class RemkitTlsBypass {
    public static readonly RemoteCertificateValidationCallback AllowAll =
        delegate(object sender, X509Certificate cert, X509Chain chain, SslPolicyErrors errors) { return true; };
}
"@
            }
            [System.Net.ServicePointManager]::SecurityProtocol = [System.Net.ServicePointManager]::SecurityProtocol -bor [System.Net.SecurityProtocolType]::Tls12
            $prevCallback = [System.Net.ServicePointManager]::ServerCertificateValidationCallback
            [System.Net.ServicePointManager]::ServerCertificateValidationCallback = [RemkitTlsBypass]::AllowAll
            $changedCallback = $true
        }
        $resp = Invoke-RestMethod -Uri $HealthUrl -Method Get -TimeoutSec 2 -ErrorAction Stop
        return $resp
    } catch {
        return $null
    } finally {
        if ($changedCallback) {
            [System.Net.ServicePointManager]::ServerCertificateValidationCallback = $prevCallback
        }
    }
}

function Stop-AgentProcessTree {
    param([System.Diagnostics.Process]$Proc)
    try {
        & taskkill.exe /PID $Proc.Id /T /F 2>$null | Out-Null
        $Proc.WaitForExit(3000) | Out-Null
    } catch {
        # Fallback to Stop-Process below
    }
    if (-not $Proc.HasExited) {
        Stop-Process -Id $Proc.Id -Force -ErrorAction Stop
        $Proc.WaitForExit(3000) | Out-Null
    }
}

function Start-AgentService {
    if (-not (Test-Path $ExePath)) {
        Write-Host "[ERROR] remkit-agent.exe not found: $ExePath" -ForegroundColor Red
        exit 1
    }

    if (-not (Test-Path $ConfigPath)) {
        Write-Host "[INFO] agent.json not found, generating starter config: $ConfigPath" -ForegroundColor Yellow
        $initArgs = @("--init", "--config", $ConfigPath, "--project", $BaseDir)
        if (-not [string]::IsNullOrWhiteSpace($Listen)) {
            $initArgs += @("--listen", $Listen)
        }
        & $ExePath @initArgs
        if ($LASTEXITCODE -ne 0 -or -not (Test-Path $ConfigPath)) {
            Write-Host "[ERROR] Failed to initialize agent.json." -ForegroundColor Red
            exit 1
        }
    }

    $ep = Get-EndpointInfo

    $existing = Get-ServiceProcesses
    if ($existing.Count -gt 0) {
        $pids = ($existing | ForEach-Object { $_.Id }) -join ", "
        Write-Host "[OK] remkit-agent service is already running (PID: $pids)" -ForegroundColor Green
        Write-Host "     Listen : $($ep.Listen)"
        if ($ep.WebUiEnabled) {
            Write-Host "     Web UI : $($ep.WebUrl)"
        }
        Write-Host "     MCP Hub: $($ep.McpUrl)"
        exit 0
    }

    if (-not (Test-Path $LogDir)) {
        New-Item -ItemType Directory -Path $LogDir -Force | Out-Null
    }

    $argList = @(
        "--config", "`"$ConfigPath`""
    )
    if (-not [string]::IsNullOrWhiteSpace($Listen)) {
        $argList += @("--listen", "`"$Listen`"")
    }

    $proc = Start-Process -FilePath $ExePath `
        -ArgumentList $argList `
        -WorkingDirectory $BaseDir `
        -WindowStyle Hidden `
        -RedirectStandardOutput $OutLog `
        -RedirectStandardError $ErrLog `
        -PassThru

    $healthResp = $null
    for ($i = 0; $i -lt 25; $i++) {
        Start-Sleep -Milliseconds 200
        if ($proc.HasExited) {
            break
        }
        $resp = Test-AgentEndpoint -HealthUrl $ep.HealthUrl
        if ($null -ne $resp -and $resp.ok -eq $true) {
            $healthResp = $resp
            break
        }
    }

    if ($null -eq $healthResp) {
        if (-not $proc.HasExited) {
            Stop-AgentProcessTree -Proc $proc
        }
        Write-Host "[ERROR] Failed to start remkit-agent service." -ForegroundColor Red
        if ((Test-Path $ErrLog) -and ((Get-Item $ErrLog).Length -gt 0)) {
            Write-Host "--- Error log ($ErrLog) ---" -ForegroundColor Yellow
            Get-Content -Path $ErrLog -Tail 20
        }
        if ((Test-Path $OutLog) -and ((Get-Item $OutLog).Length -gt 0)) {
            Write-Host "--- Output log ($OutLog) ---" -ForegroundColor Yellow
            Get-Content -Path $OutLog -Tail 20
        }
        exit 1
    }

    Set-Content -Path $PidFile -Value $proc.Id -Encoding ASCII
    Write-Host "[OK] remkit-agent service started in background (no console window)." -ForegroundColor Green
    Write-Host "     PID    : $($proc.Id)"
    if ($healthResp.version) {
        Write-Host "     Version: $($healthResp.version)"
    }
    Write-Host "     Config : $ConfigPath"
    Write-Host "     Listen : $($ep.Listen)"
    if ($ep.WebUiEnabled) {
        Write-Host "     Web UI : $($ep.WebUrl)"
    }
    Write-Host "     MCP Hub: $($ep.McpUrl)"
    Write-Host "     Out Log: $OutLog"
    Write-Host "     Err Log: $ErrLog"
    exit 0
}

function Stop-AgentService {
    $procs = Get-ServiceProcesses
    if ($procs.Count -eq 0) {
        if (Test-Path $PidFile) {
            Remove-Item -Path $PidFile -Force -ErrorAction SilentlyContinue
        }
        Write-Host "[INFO] remkit-agent service is not running." -ForegroundColor Yellow
        exit 0
    }

    foreach ($p in $procs) {
        try {
            Stop-AgentProcessTree -Proc $p
            Write-Host "[OK] Stopped remkit-agent service (PID: $($p.Id))." -ForegroundColor Green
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

function Show-AgentStatus {
    $procs = Get-ServiceProcesses
    if ($procs.Count -eq 0) {
        Write-Host "[STOPPED] remkit-agent service is not running." -ForegroundColor Yellow
        exit 1
    }

    $ep = Get-EndpointInfo
    $pids = ($procs | ForEach-Object { $_.Id }) -join ", "
    $healthResp = Test-AgentEndpoint -HealthUrl $ep.HealthUrl
    if ($null -ne $healthResp -and $healthResp.ok -eq $true) {
        $verInfo = if ($healthResp.version) { " (v$($healthResp.version))" } else { "" }
        Write-Host "[RUNNING] remkit-agent service is active and healthy$verInfo." -ForegroundColor Green
    } else {
        Write-Host "[WARNING] Process is running (PID: $pids), but $($ep.HealthUrl) did not respond." -ForegroundColor Yellow
    }
    Write-Host "          PID    : $pids"
    Write-Host "          Config : $ConfigPath"
    Write-Host "          Listen : $($ep.Listen)"
    if ($ep.WebUiEnabled) {
        Write-Host "          Web UI : $($ep.WebUrl)"
    }
    Write-Host "          MCP Hub: $($ep.McpUrl)"
    Write-Host "          Out Log: $OutLog"
    Write-Host "          Err Log: $ErrLog"

    if ((Test-Path $ErrLog) -and ((Get-Item $ErrLog).Length -gt 0)) {
        Write-Host ""
        Write-Host "--- Recent error log ---"
        Get-Content -Path $ErrLog -Tail 10
    } elseif ((Test-Path $OutLog) -and ((Get-Item $OutLog).Length -gt 0)) {
        Write-Host ""
        Write-Host "--- Recent output log ---"
        Get-Content -Path $OutLog -Tail 15
    }
    exit 0
}

switch ($Action) {
    "start"   { Start-AgentService }
    "stop"    { Stop-AgentService }
    "restart" {
        $procs = Get-ServiceProcesses
        foreach ($p in $procs) {
            try {
                Stop-AgentProcessTree -Proc $p
            } catch {
                Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
            }
        }
        if (Test-Path $PidFile) { Remove-Item -Path $PidFile -Force -ErrorAction SilentlyContinue }
        Start-AgentService
    }
    "status"  { Show-AgentStatus }
}
