param(
    [switch]$AllPlatforms
)

$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $PSScriptRoot
$Dist = Join-Path $Root "dist"
$BinDir = Join-Path $Root "bin"
New-Item -ItemType Directory -Force -Path $Dist | Out-Null

# Keep self-contained skill references synced with docs/AI-*.md
$SkillRefs = Join-Path $Root "skills\remkit\references"
New-Item -ItemType Directory -Force -Path $SkillRefs | Out-Null
$DocToSkillMap = @{
    "AI-CLI-GUIDE.md" = "cli.md"
    "AI-MCP-GUIDE.md" = "mcp.md"
    "AI-CUA-GUIDE.md" = "cua.md"
}
foreach ($docName in $DocToSkillMap.Keys) {
    $srcDoc = Join-Path $Root "docs\$docName"
    if (Test-Path $srcDoc) {
        Copy-Item -Force $srcDoc (Join-Path $SkillRefs $DocToSkillMap[$docName])
    }
}

function Get-ArchiveSortKey {
    param([string]$FileName)
    if ($FileName -match '(\d+)\.(\d+)\.(\d+)') {
        return "{0:D6}.{1:D6}.{2:D6}-{3}" -f [int]$Matches[1], [int]$Matches[2], [int]$Matches[3], $FileName
    }
    return "000000.000000.000000-$FileName"
}

function Bundle-CUA {
    param(
        [string]$GoOS,
        [string]$GoArch,
        [string]$OutDir
    )

    $ext = if ($GoOS -eq "windows") { ".exe" } else { "" }
    $destPath = Join-Path $OutDir "open-computer-use$ext"

    # Remove stale bundled CUA binary before probing current bin/ contents
    Remove-Item -Force -ErrorAction SilentlyContinue $destPath
    Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path $OutDir "ocu$ext")

    if (-not (Test-Path $BinDir)) {
        return
    }

    # 1. Direct platform-specific binary in bin/
    $directCandidates = @(
        (Join-Path $BinDir "$GoOS-$GoArch\open-computer-use$ext"),
        (Join-Path $BinDir "$GoOS-$GoArch\ocu$ext"),
        (Join-Path $BinDir "open-computer-use-$GoOS-$GoArch$ext"),
        (Join-Path $BinDir "ocu-$GoOS-$GoArch$ext")
    )
    foreach ($cand in $directCandidates) {
        if (Test-Path $cand -PathType Leaf) {
            Copy-Item -Force $cand $destPath
            Write-Host "  Bundled open-computer-use ($cand) -> $destPath"
            return
        }
    }

    # 2. Official release archive in bin/ (e.g. open-computer-use-cli-1.1.7-windows-amd64.zip / .tar.gz)
    $patterns = @(
        "open-computer-use*-$GoOS-$GoArch.zip",
        "open-computer-use*-$GoOS-$GoArch.tar.gz",
        "open-computer-use*-$GoOS-$GoArch.tgz",
        "ocu*-$GoOS-$GoArch.zip",
        "ocu*-$GoOS-$GoArch.tar.gz",
        "ocu*-$GoOS-$GoArch.tgz"
    )
    $archives = @()
    foreach ($pat in $patterns) {
        $archives += Get-ChildItem -Path $BinDir -Filter $pat -File -ErrorAction SilentlyContinue
    }
    if ($archives.Count -gt 0) {
        $picked = $archives | Sort-Object -Property @{ Expression = { Get-ArchiveSortKey $_.Name } } -Descending | Select-Object -First 1
        $tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("remkit-cua-" + [System.Guid]::NewGuid().ToString("N"))
        New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null
        try {
            if ($picked.Name -like "*.zip") {
                Expand-Archive -Path $picked.FullName -DestinationPath $tmpDir -Force
            } else {
                & tar -xzf $picked.FullName -C $tmpDir
                if ($LASTEXITCODE -ne 0) {
                    throw "tar failed extracting $($picked.FullName) (exit $LASTEXITCODE)"
                }
            }
            $wantedNames = @("open-computer-use$ext", "ocu$ext")
            $extracted = Get-ChildItem -Path $tmpDir -Recurse -File | Where-Object { $wantedNames -contains $_.Name } | Select-Object -First 1
            if ($null -eq $extracted) {
                throw "archive $($picked.Name) does not contain $($wantedNames -join ' or ')"
            }
            Copy-Item -Force $extracted.FullName $destPath
            Write-Host "  Bundled open-computer-use ($($picked.Name)) -> $destPath"
            return
        } finally {
            Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $tmpDir
        }
    }

    # 3. Windows amd64 convenience fallback (mirrors bin/bash.exe)
    if ($GoOS -eq "windows" -and $GoArch -eq "amd64") {
        foreach ($cand in @((Join-Path $BinDir "open-computer-use.exe"), (Join-Path $BinDir "ocu.exe"))) {
            if (Test-Path $cand -PathType Leaf) {
                Copy-Item -Force $cand $destPath
                Write-Host "  Bundled open-computer-use ($cand) -> $destPath"
                return
            }
        }
    }

    Write-Host "  Skipped open-computer-use (optional: no binary/archive found in bin/ for $GoOS/$GoArch)"
}

$env:CGO_ENABLED = "0"

function Build-Target {
    param([string]$GoOS, [string]$GoArch)
    $ext = if ($GoOS -eq "windows") { ".exe" } else { "" }
    $outDir = Join-Path $Dist "$GoOS-$GoArch"
    New-Item -ItemType Directory -Force -Path $outDir | Out-Null

    $env:GOOS = $GoOS
    $env:GOARCH = $GoArch

    Write-Host "Building remkit + remkit-agent for $GoOS/$GoArch..."
    Push-Location $Root
    try {
        go build -trimpath -ldflags="-s -w" -o (Join-Path $outDir "remkit$ext") ./cmd/remkit
        go build -trimpath -ldflags="-s -w" -o (Join-Path $outDir "remkit-agent$ext") ./cmd/remkit-agent
    } finally {
        Pop-Location
    }

    # Bundle baocode-dev/bash-exe alongside Windows remkit-agent.exe if present in bin/bash.exe
    if ($GoOS -eq "windows") {
        $bundledBash = Join-Path $BinDir "bash.exe"
        if (Test-Path $bundledBash) {
            Copy-Item -Force $bundledBash (Join-Path $outDir "bash.exe")
            Write-Host "  Bundled bash.exe -> $outDir\bash.exe"
        }
    }

    # Optionally bundle iFurySt/open-computer-use binary alongside remkit-agent if present in bin/
    Bundle-CUA -GoOS $GoOS -GoArch $GoArch -OutDir $outDir

    # Bundle AI guides (docs/) and Agent Skill (skills/remkit/) into every dist package
    $distDocs = Join-Path $outDir "docs"
    New-Item -ItemType Directory -Force -Path $distDocs | Out-Null
    foreach ($docName in $DocToSkillMap.Keys) {
        $srcDoc = Join-Path $Root "docs\$docName"
        if (Test-Path $srcDoc) {
            Copy-Item -Force $srcDoc (Join-Path $distDocs $docName)
        }
    }

    $distSkill = Join-Path $outDir "skills\remkit"
    if (Test-Path $distSkill) {
        Remove-Item -Recurse -Force $distSkill
    }
    New-Item -ItemType Directory -Force -Path (Join-Path $outDir "skills") | Out-Null
    Copy-Item -Recurse -Force (Join-Path $Root "skills\remkit") $distSkill
    Write-Host "  Bundled docs/ + skills/remkit/ -> $outDir"
}

if ($AllPlatforms) {
    Build-Target "windows" "amd64"
    Build-Target "linux" "amd64"
    Build-Target "linux" "arm64"
    Build-Target "darwin" "arm64"
    Build-Target "darwin" "amd64"
} else {
    Build-Target (go env GOOS) (go env GOARCH)
}

Write-Host "Done! Artifacts in $Dist"
