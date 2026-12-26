param(
    [ValidateSet("amd64", "arm64", "all")]
    [string]$Arch = "amd64"
)

$ErrorActionPreference = "Stop"
$targets = switch ($Arch) {
    "all"   { @("windows/amd64", "windows/arm64") }
    default { @("windows/$Arch") }
}
& (Join-Path $PSScriptRoot "build.ps1") -Target $targets
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
