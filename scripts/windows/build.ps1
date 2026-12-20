#!/usr/bin/env pwsh
# Builds bin\fazai.exe for release: pure Go (CGO_ENABLED=0), -trimpath so no local file path
# (C:\Users\<name>\...) is written into the binary, and -s -w to drop the symbol and DWARF tables.
# A plain `go build` embeds the source and module-cache paths of the machine that built it.
#
#   pwsh scripts/windows/build.ps1            # bin\fazai.exe
#   pwsh scripts/windows/build.ps1 -Check     # also fail if a local path is still embedded
[CmdletBinding()]
param(
    [string]$Out = 'bin\fazai.exe',
    [switch]$Check
)
$ErrorActionPreference = 'Stop'
$root = Resolve-Path (Join-Path $PSScriptRoot '..\..')
Push-Location $root
try {
    $version = (git describe --tags --always --dirty 2>$null)
    if (-not $version) { $version = 'dev' }
    $env:CGO_ENABLED = '0'
    go build -trimpath -ldflags "-s -w -X main.version=$version" -o $Out ./cmd/fazai
    if ($LASTEXITCODE -ne 0) { throw "go build failed ($LASTEXITCODE)" }
    $size = [math]::Round((Get-Item $Out).Length / 1MB, 1)
    Write-Host "built $Out ($size MB, version $version)"

    if ($Check) {
        # The paths that would identify the build machine: this checkout and the module cache.
        $needles = @($root.Path, (go env GOMODCACHE)) | Where-Object { $_ } |
            ForEach-Object { $_.Replace('\', '/') }
        $bytes = [System.IO.File]::ReadAllBytes((Resolve-Path $Out))
        $text = [System.Text.Encoding]::Latin1.GetString($bytes)
        foreach ($n in $needles) {
            if ($text.Contains($n) -or $text.Contains($n.Replace('/', '\'))) {
                throw "the binary still embeds a local path: $n"
            }
        }
        Write-Host 'no local paths embedded'
    }
}
finally {
    Pop-Location
}
