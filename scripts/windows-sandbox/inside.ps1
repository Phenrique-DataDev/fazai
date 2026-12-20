# Runs inside Windows Sandbox at logon (Windows PowerShell 5.1): every test binary with the input
# tests enabled, one log and exit code per package, then done.txt so the host knows it finished.
$ErrorActionPreference = 'Continue'
$bin = 'C:\fazai\bin'
$results = 'C:\fazai\results'
$env:FAZAI_LIVE_WIN32 = '1'
$env:FAZAI_LIVE_WIN32_INPUT = '1'
$env:FAZAI_HUD_PNG_DIR = $results
"user=$env:USERNAME os=$([Environment]::OSVersion.VersionString)" | Set-Content "$results\env.txt"
# Let the shell settle so the test windows can take the foreground.
Start-Sleep -Seconds 5
foreach ($t in Get-ChildItem "$bin\*.test.exe") {
    $name = $t.BaseName -replace '\.test$', ''
    $work = "$env:TEMP\fazai-$name"
    New-Item -ItemType Directory -Force $work | Out-Null
    Push-Location $work
    # Through cmd: Windows PowerShell splits "-test.v" at the dot and writes logs as UTF-16.
    cmd.exe /c "`"$($t.FullName)`" -test.v -test.count=1 -test.timeout=5m > `"$results\$name.log`" 2>&1"
    $LASTEXITCODE | Set-Content "$results\$name.exit"
    Pop-Location
}
Get-Date -Format o | Set-Content "$results\done.txt"
