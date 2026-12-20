#!/usr/bin/env pwsh
# Brings upstream (Linux) changes into a Windows branch and says what they touch.
#
#   pwsh scripts/windows/sync-upstream.ps1                 # report only: what upstream changed
#   pwsh scripts/windows/sync-upstream.ps1 -Merge          # merge into a new sync/ branch, then check
#   pwsh scripts/windows/sync-upstream.ps1 -Merge -Linux   # also run `make check` in the fazai-ci container
#
# It never rewrites history: upstream is merged (not rebased) into a new branch
# sync/upstream-<sha> cut from the current one, and nothing is pushed. Each changed Go file is
# classified by asking the Go toolchain which platforms compile it:
#   shared        compiled on Windows and Linux: the Windows tests below cover it
#   linux-only    compiled only on Linux: its Windows counterpart may need the same change
#   windows-only  compiled only on Windows
[CmdletBinding()]
param(
    [string]$Upstream = 'origin',
    [string]$UpstreamBranch = 'main',
    [switch]$Merge,
    [switch]$Linux,
    [string]$Report,
    # Classify the files of this revision range instead (e.g. to review an older sync): a..b
    [string]$Range
)
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
Push-Location $root

# Where the Windows side of each Linux-only area lives. A hint for the review, not a rule.
$counterparts = [ordered]@{
    'internal/desktop/wayland/' = 'internal/desktop/win32/ (screen.go, input.go, dxgi.go)'
    'internal/desktop/niri/'    = 'internal/desktop/win32/windows.go'
    'internal/desktop/atspi/'   = 'internal/desktop/uia/'
    'internal/takeover/'        = 'internal/takeover/hook_windows.go'
    'internal/ui/'              = 'internal/ui/winhud/'
    'internal/tools/apps'       = 'internal/tools/apps_windows.go'
    'internal/tools/clipboard'  = 'internal/tools/clipboard_windows.go'
    'internal/tools/shell'      = 'internal/tools/shell_windows.go'
    'internal/agent/prompt'     = 'internal/agent/prompt_windows.go'
    'internal/hexapi/discovery' = 'internal/hexapi/discovery_windows.go'
    'internal/ipc/'             = 'internal/ipc/peer_windows.go'
    'internal/config/'          = 'internal/config/open_windows.go'
    'cmd/fazai/'                = 'cmd/fazai/*_windows.go'
}

function Invoke-Git { git @args; if ($LASTEXITCODE -ne 0) { throw "git $args failed" } }

# Files each platform compiles, as repo-relative paths with forward slashes.
function Get-CompiledFiles([string]$goos) {
    $old = $env:GOOS; $env:GOOS = $goos
    try {
        $lines = go list -e -f '{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}{{range .CgoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}{{range .TestGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}' ./... 2>$null
    }
    finally { $env:GOOS = $old }
    $set = [System.Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
    foreach ($l in $lines) {
        if (-not $l) { continue }
        $rel = [IO.Path]::GetRelativePath($root, $l).Replace('\', '/')
        [void]$set.Add($rel)
    }
    return , $set
}

$out = [System.Collections.Generic.List[string]]::new()
function Say([string]$s) { Write-Host $s; $out.Add($s) }

try {
    if ((git status --porcelain --untracked-files=no) -and $Merge) {
        throw 'the working tree has uncommitted changes; commit or stash them first'
    }
    Invoke-Git fetch $Upstream --quiet
    $up = "$Upstream/$UpstreamBranch"
    $here = (git rev-parse --abbrev-ref HEAD).Trim()
    $commits = @(git log --oneline "HEAD..$up")
    Say "# Upstream sync: $up into $here"
    Say ''
    if ($commits.Count -eq 0) {
        Say "$here already contains $up."
    }
    else {
        Say "## $($commits.Count) new upstream commit(s)"
        $commits | ForEach-Object { Say "- $_" }
    }
    $base = (git merge-base HEAD $up).Trim()
    $changed = @(git diff --name-only $base $up)
    if ($Range) { $changed = @(git diff --name-only $Range); Say ''; Say "Classifying $Range instead." }

    if ($Merge -and $commits.Count -gt 0) {
        $sha = (git rev-parse --short $up).Trim()
        $branch = "sync/upstream-$sha"
        Invoke-Git switch -c $branch --quiet
        git merge --no-ff --no-edit $up -m "chore(sync): integra $up ($sha) na porta Windows"
        if ($LASTEXITCODE -ne 0) {
            Say ''
            Say "## Merge conflicts on $branch"
            git diff --name-only --diff-filter=U | ForEach-Object { Say "- $_" }
            Say 'Resolve them, commit, and run this script again without -Merge to check.'
            exit 2
        }
        Say ''
        Say "Merged into new branch $branch (nothing pushed)."
    }

    if ($changed.Count -gt 0) {
        $win = Get-CompiledFiles 'windows'
        $lin = Get-CompiledFiles 'linux'
        $rows = foreach ($f in $changed) {
            $kind = if (-not $f.EndsWith('.go')) { 'not go' }
            elseif (-not (Test-Path $f)) { 'deleted' }
            elseif ($win.Contains($f) -and $lin.Contains($f)) { 'shared' }
            elseif ($lin.Contains($f)) { 'linux-only' }
            elseif ($win.Contains($f)) { 'windows-only' }
            else { 'other build tag' }
            $hint = ''
            if ($kind -eq 'linux-only') {
                foreach ($k in $counterparts.Keys) { if ($f.StartsWith($k)) { $hint = $counterparts[$k]; break } }
            }
            [pscustomobject]@{ File = $f; Kind = $kind; Hint = $hint }
        }
        Say ''
        Say '## Changed files'
        foreach ($g in ($rows | Group-Object Kind | Sort-Object Name)) {
            Say "### $($g.Name) ($($g.Count))"
            foreach ($r in $g.Group) {
                if ($r.Hint) { Say "- $($r.File) -> review $($r.Hint)" } else { Say "- $($r.File)" }
            }
        }
    }

    Say ''
    Say '## Checks'
    $failed = 0
    function Check([string]$name, [scriptblock]$body) {
        & $body *> $null
        $ok = ($LASTEXITCODE -eq 0)
        if ($name -eq 'gofmt') { $ok = -not (gofmt -l cmd internal) }
        Say ("- {0}: {1}" -f $name, ($(if ($ok) { 'ok' } else { 'FAILED' })))
        if (-not $ok) { $script:failed++ }
    }
    $env:CGO_ENABLED = '0'
    Check 'gofmt' { gofmt -l cmd internal }
    Check 'go vet (windows)' { go vet ./... }
    Check 'go test (windows)' { go test -count=1 ./... }
    # Linux packages that need cgo (GTK) cannot be checked from here; the rest can.
    $old = $env:GOOS; $env:GOOS = 'linux'
    $pure = @(go list -e -f '{{if not .CgoFiles}}{{.ImportPath}} {{join .Deps " "}}{{end}}' ./... |
        Where-Object { $_ -and $_ -notmatch 'gotk4|internal/ui/layershell' } | ForEach-Object { ($_ -split ' ')[0] })
    Check "go vet (linux, $($pure.Count) packages without cgo)" { go vet @pure }
    $env:GOOS = $old
    Check 'release build has no local paths' { pwsh -NoProfile -File (Join-Path $PSScriptRoot 'build.ps1') -Check -Out (Join-Path ([IO.Path]::GetTempPath()) 'fazai-sync-check.exe') }

    if ($Linux) {
        docker image inspect fazai-ci:latest *> $null
        if ($LASTEXITCODE -ne 0) {
            Say '- linux make check: skipped (no fazai-ci image; build it once with `bash scripts/ci.sh true` from WSL)'
        }
        else {
            Check 'make check (linux container)' {
                docker run --rm -v "${root}:/src:ro" -v fz-go:/fz-go --user 1000:1000 -e HOME=/tmp `
                    fazai-ci:latest bash -c 'cp -a /src /tmp/w && cd /tmp/w && make check'
            }
        }
    }
    if ($Report) { $out | Set-Content -Encoding utf8 $Report; Write-Host "report: $Report" }
    exit $failed
}
finally {
    Remove-Item -ErrorAction SilentlyContinue (Join-Path ([IO.Path]::GetTempPath()) 'fazai-sync-check.exe')
    Pop-Location
}
