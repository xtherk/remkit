param(
    [switch]$AllPlatforms,
    [string[]]$Target
)

$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $PSScriptRoot
$Dist = Join-Path $Root "dist"
$BinDir = Join-Path $Root "bin"
New-Item -ItemType Directory -Force -Path $Dist | Out-Null

$AllTargets = @(
    "windows/amd64",
    "linux/amd64",
    "linux/arm64",
    "darwin/arm64",
    "darwin/amd64"
)

function Resolve-Targets {
    param([string[]]$RawTargets)

    $resolved = New-Object System.Collections.Generic.List[string]
    foreach ($item in $RawTargets) {
        foreach ($part in ($item -split ',')) {
            $t = $part.Trim().ToLowerInvariant()
            if (-not $t) { continue }
            switch ($t) {
                "all"     { foreach ($x in $AllTargets) { $resolved.Add($x) } }
                "windows" { $resolved.Add("windows/amd64") }
                "win"     { $resolved.Add("windows/amd64") }
                "linux"   { $resolved.Add("linux/amd64"); $resolved.Add("linux/arm64") }
                "darwin"  { $resolved.Add("darwin/arm64"); $resolved.Add("darwin/amd64") }
                "macos"   { $resolved.Add("darwin/arm64"); $resolved.Add("darwin/amd64") }
                "mac"     { $resolved.Add("darwin/arm64"); $resolved.Add("darwin/amd64") }
                default {
                    $norm = $t -replace '-', '/'
                    if ($norm -notmatch '^[a-z0-9]+/[a-z0-9]+$') {
                        throw "Invalid target '$part'. Expected <os>/<arch> (e.g. linux/amd64, darwin/arm64, windows/amd64) or all/windows/linux/darwin."
                    }
                    $resolved.Add($norm)
                }
            }
        }
    }

    # Deduplicate preserving order
    $seen = @{}
    $unique = @()
    foreach ($r in $resolved) {
        if (-not $seen.ContainsKey($r)) {
            $seen[$r] = $true
            $unique += $r
        }
    }
    return $unique
}

# Keep self-contained skill references synced with docs/AI-*.md
$SkillRefs = Join-Path $Root "skills\remkit\references"
New-Item -ItemType Directory -Force -Path $SkillRefs | Out-Null
$DocToSkillMap = @{
    "AI-CLI-GUIDE.md"   = "cli.md"
    "AI-MCP-GUIDE.md"   = "mcp.md"
    "AI-CUA-GUIDE.md"   = "cua.md"
    "AI-SETUP-GUIDE.md" = "setup.md"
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

function Build-Target {
    param([string]$GoOS, [string]$GoArch)
    $ext = if ($GoOS -eq "windows") { ".exe" } else { "" }
    $outDir = Join-Path $Dist "$GoOS-$GoArch"
    New-Item -ItemType Directory -Force -Path $outDir | Out-Null

    $prevGOOS = $env:GOOS
    $prevGOARCH = $env:GOARCH
    $prevCGO = $env:CGO_ENABLED

    Write-Host "Building remkit + remkit-agent for $GoOS/$GoArch..."
    Push-Location $Root
    try {
        $env:CGO_ENABLED = "0"
        $env:GOOS = $GoOS
        $env:GOARCH = $GoArch

        go build -trimpath -ldflags="-s -w" -o (Join-Path $outDir "remkit$ext") ./cmd/remkit
        if ($LASTEXITCODE -ne 0) {
            throw "go build remkit failed for $GoOS/$GoArch (exit $LASTEXITCODE)"
        }
        go build -trimpath -ldflags="-s -w" -o (Join-Path $outDir "remkit-agent$ext") ./cmd/remkit-agent
        if ($LASTEXITCODE -ne 0) {
            throw "go build remkit-agent failed for $GoOS/$GoArch (exit $LASTEXITCODE)"
        }
    } finally {
        $env:GOOS = $prevGOOS
        $env:GOARCH = $prevGOARCH
        $env:CGO_ENABLED = $prevCGO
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

    # Bundle RemKit Browser Bridge Chrome/Edge extension (unpacked)
    $srcExt = Join-Path $Root "browser_extension"
    if (Test-Path $srcExt) {
        $distExt = Join-Path $outDir "browser_extension"
        if (Test-Path $distExt) {
            Remove-Item -Recurse -Force $distExt
        }
        Copy-Item -Recurse -Force $srcExt $distExt
    }
    Write-Host "  Bundled docs/ + skills/remkit/ + browser_extension/ -> $outDir"
}

$targetsToBuild = @()
if ($AllPlatforms) {
    $targetsToBuild = $AllTargets
} elseif ($Target -and $Target.Count -gt 0) {
    $targetsToBuild = Resolve-Targets $Target
} else {
    $targetsToBuild = @("$(go env GOOS)/$(go env GOARCH)")
}

foreach ($t in $targetsToBuild) {
    $parts = $t -split '/'
    Build-Target $parts[0] $parts[1]
}

Write-Host "Done! Artifacts in $Dist"
