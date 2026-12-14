param(
    [switch]$AllPlatforms
)

$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $PSScriptRoot
$Dist = Join-Path $Root "dist"
New-Item -ItemType Directory -Force -Path $Dist | Out-Null

# Keep self-contained skill references synced with docs/AI-*.md
$SkillRefs = Join-Path $Root "skills\remkit\references"
New-Item -ItemType Directory -Force -Path $SkillRefs | Out-Null
if (Test-Path (Join-Path $Root "docs\AI-CLI-GUIDE.md")) {
    Copy-Item -Force (Join-Path $Root "docs\AI-CLI-GUIDE.md") (Join-Path $SkillRefs "cli.md")
}
if (Test-Path (Join-Path $Root "docs\AI-MCP-GUIDE.md")) {
    Copy-Item -Force (Join-Path $Root "docs\AI-MCP-GUIDE.md") (Join-Path $SkillRefs "mcp.md")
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
        $bundledBash = Join-Path $Root "bin\bash.exe"
        if (Test-Path $bundledBash) {
            Copy-Item -Force $bundledBash (Join-Path $outDir "bash.exe")
            Write-Host "  Bundled bash.exe -> $outDir\bash.exe"
        }
    }

    # Bundle AI guides (docs/) and Agent Skill (skills/remkit/) into every dist package
    $distDocs = Join-Path $outDir "docs"
    New-Item -ItemType Directory -Force -Path $distDocs | Out-Null
    Copy-Item -Force (Join-Path $Root "docs\AI-CLI-GUIDE.md") (Join-Path $distDocs "AI-CLI-GUIDE.md")
    Copy-Item -Force (Join-Path $Root "docs\AI-MCP-GUIDE.md") (Join-Path $distDocs "AI-MCP-GUIDE.md")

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
