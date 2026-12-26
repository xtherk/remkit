param(
    [ValidateSet("all", "amd64", "arm64")]
    [string]$Arch = "all"
)

$ErrorActionPreference = "Stop"
$targets = switch ($Arch) {
    "all"   { @("linux/amd64", "linux/arm64") }
    default { @("linux/$Arch") }
}
& (Join-Path $PSScriptRoot "build.ps1") -Target $targets
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
