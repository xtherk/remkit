$ErrorActionPreference = "Stop"
& (Join-Path $PSScriptRoot "build.ps1") -AllPlatforms
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
