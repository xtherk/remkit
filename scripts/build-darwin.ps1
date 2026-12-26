param(
    [ValidateSet("all", "arm64", "amd64")]
    [string]$Arch = "all"
)

$ErrorActionPreference = "Stop"
$targets = switch ($Arch) {
    "all"   { @("darwin/arm64", "darwin/amd64") }
    default { @("darwin/$Arch") }
}
& (Join-Path $PSScriptRoot "build.ps1") -Target $targets
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
