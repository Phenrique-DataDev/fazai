#Requires -Version 7
<#
.SYNOPSIS
  Runs fazai's Windows live tests that inject input inside Windows Sandbox.

.DESCRIPTION
  Builds the test binaries on the host (no Go inside the sandbox), maps them read-only into a
  fresh Windows Sandbox, runs them at logon with FAZAI_LIVE_WIN32_INPUT=1 and collects the logs.
  The tests refuse to inject anything outside the sandbox (account WDAGUtilityAccount), so the
  user's own desktop is never touched. Requires the "Windows Sandbox" optional feature.

.EXAMPLE
  pwsh scripts/windows-sandbox/run.ps1
#>
[CmdletBinding()]
param(
    [string]$Out = (Join-Path ([IO.Path]::GetTempPath()) "fazai-sandbox"),
    [int]$TimeoutMinutes = 10,
    [switch]$KeepOpen
)
$ErrorActionPreference = 'Stop'
$repo = (Resolve-Path (Join-Path $PSScriptRoot '..' '..')).Path
if (-not (Get-Command wsb -ErrorAction SilentlyContinue)) {
    throw "The Windows Sandbox command line (wsb) isn't available. It ships with Windows Sandbox on Windows 11 24H2; enable it with: Enable-WindowsOptionalFeature -Online -FeatureName Containers-DisposableClientVM"
}
if ((wsb list --raw | ConvertFrom-Json).WindowsSandboxEnvironments.Count -gt 0) {
    throw "Windows Sandbox is already running; only one instance can run at a time. Close it and retry."
}

$bin = Join-Path $Out 'bin'
$results = Join-Path $Out 'results'
Remove-Item -Recurse -Force $Out -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force $bin, $results | Out-Null

$packages = [ordered]@{
    'win32'  = './internal/desktop/win32'
    'uia'    = './internal/desktop/uia'
    'winhud' = './internal/ui/winhud'
}
Push-Location $repo
try {
    $env:CGO_ENABLED = '0'
    foreach ($name in $packages.Keys) {
        Write-Host "Building $name tests"
        go test -c -o (Join-Path $bin "$name.test.exe") $packages[$name]
        if ($LASTEXITCODE -ne 0) { throw "go test -c failed for $name" }
    }
} finally { Pop-Location }
Copy-Item (Join-Path $PSScriptRoot 'inside.ps1') $bin

$config = @"
<Configuration>
  <Networking>Disable</Networking>
  <ClipboardRedirection>Disable</ClipboardRedirection>
  <AudioInput>Disable</AudioInput>
  <VideoInput>Disable</VideoInput>
  <PrinterRedirection>Disable</PrinterRedirection>
  <MappedFolders>
    <MappedFolder><HostFolder>$bin</HostFolder><SandboxFolder>C:\fazai\bin</SandboxFolder><ReadOnly>true</ReadOnly></MappedFolder>
    <MappedFolder><HostFolder>$results</HostFolder><SandboxFolder>C:\fazai\results</SandboxFolder><ReadOnly>false</ReadOnly></MappedFolder>
  </MappedFolders>
  <LogonCommand>
    <Command>powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\fazai\bin\inside.ps1</Command>
  </LogonCommand>
</Configuration>
"@

Write-Host "Starting Windows Sandbox (results in $results)"
$id = (wsb start --config ($config -replace '\r?\n\s*', '') --raw | ConvertFrom-Json).Id
if (-not $id) { throw "wsb start returned no sandbox id" }
try {
    # The logon command and SendInput need an interactive desktop: connecting logs the user on.
    # wsb connect returns only when the window closes, so it runs on its own.
    Start-Process wsb -ArgumentList 'connect', '--id', $id -WindowStyle Hidden
    $done = Join-Path $results 'done.txt'
    $deadline = (Get-Date).AddMinutes($TimeoutMinutes)
    while (-not (Test-Path $done)) {
        if ((Get-Date) -gt $deadline) { throw "Timed out after $TimeoutMinutes minutes; partial logs in $results" }
        Start-Sleep -Seconds 3
    }
} finally {
    if ($KeepOpen) { Write-Host "Sandbox $id left running; stop it with: wsb stop --id $id" }
    else { wsb stop --id $id | Out-Null }
}

$failed = 0
foreach ($name in $packages.Keys) {
    $log = Join-Path $results "$name.log"
    $code = (Get-Content (Join-Path $results "$name.exit") -ErrorAction SilentlyContinue) -as [int]
    $verdict = if ($code -eq 0) { 'PASS' } else { $failed++; "FAIL ($code)" }
    Write-Host ("{0,-8} {1}" -f $name, $verdict)
    Get-Content $log -ErrorAction SilentlyContinue | Select-String -Pattern '^(=== RUN|--- |\s+\S+_test\.go:)' | ForEach-Object { "    $_" }
}
Write-Host "Logs: $results"
exit $failed
