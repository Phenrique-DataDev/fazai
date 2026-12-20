# Keeping Linux and Windows in step

The Windows port lives beside the Linux code, not in a fork of it: most packages are shared, and
each platform adds only its own backend files. This page is the routine for changes going either
way.

## How the code is split

| Kind | How to recognise it | Who it affects |
|---|---|---|
| Shared | no build constraint | both platforms; tests run on both |
| Linux only | `//go:build !windows`, `_unix.go`, or a Linux-only package (`desktop/wayland`, `desktop/niri`, `desktop/atspi`, `ui/…`) | Linux |
| Windows only | `_windows.go`, or `desktop/win32`, `desktop/uia`, `ui/winhud`, `winsys` | Windows |

The frozen contracts (`internal/desktop` interfaces, `internal/core`, `internal/wl/wire`) are
shared, so both backends implement the same thing. The tool list is the same on both:
`TestListTools` runs on both platforms against one expected list.

| Linux side | Windows side |
|---|---|
| `internal/desktop/wayland` (capture, virtual input) | `internal/desktop/win32` (`screen.go`, `dxgi.go`, `input.go`) |
| `internal/desktop/niri` (windows, focus) | `internal/desktop/win32/windows.go` |
| `internal/desktop/atspi` | `internal/desktop/uia` |
| `internal/takeover` (evdev) | `internal/takeover/hook_windows.go` |
| `internal/ui` (GTK 4, layer shell) | `internal/ui/winhud` |
| `tools/apps.go`, `clipboard.go`, `shell_unix.go` | `apps_windows.go`, `clipboard_windows.go`, `shell_windows.go` |
| `agent/prompt_unix.go` | `agent/prompt_windows.go` |

## Guards that run on every change

- `make check` includes `cross`: `GOOS=windows CGO_ENABLED=0 go vet ./...`. A Linux contributor
  who changes a shared signature finds out on their own machine that Windows no longer compiles,
  without a Windows toolchain.
- CI has a `windows` job (`windows-latest`, `CGO_ENABLED=0`): gofmt, `go vet`, `go test`, and a
  release build that must not embed local paths.
- The Linux job is unchanged: `make check` in the Arch container.

## Linux → Windows: bringing upstream in

`pwsh scripts/windows/sync-upstream.ps1` fetches upstream and reports what it changed, with each
Go file classified by asking the toolchain which platforms compile it:

- **shared**: the Windows tests cover it;
- **linux-only**: the Windows counterpart (from the table above) may need the same change;
- **windows-only**, and files that are not Go.

With `-Merge` it merges upstream into a new branch `sync/upstream-<sha>` cut from the current one
(a merge, never a rebase, so a branch under review keeps its history), then runs gofmt, vet and
tests on Windows, `go vet` for Linux on every package that needs no cgo, and the release-build
path check. `-Linux` also runs `make check` in the `fazai-ci` container. Nothing is pushed. On a
conflict it stops and lists the files.

```powershell
pwsh scripts/windows/sync-upstream.ps1                       # what changed upstream?
pwsh scripts/windows/sync-upstream.ps1 -Merge -Linux -Report sync.md
pwsh scripts/windows/sync-upstream.ps1 -Range a1b2c3..d4e5f6 # classify an older range
```

## Windows → Linux: sending a change upstream

1. Keep Windows code in Windows files. A change to a shared file needs a reason that holds on
   Linux too.
2. Run `make check` in the Linux container (`scripts/ci.sh make check`, or `-Linux` above) and
   the live suites a change could touch. Linux behaviour must not move.
3. Run `go test ./...` on Windows, and `pwsh scripts/windows-sandbox/run.ps1` when input, UI
   Automation or the HUD changed (those tests only run inside Windows Sandbox).
4. Say in the pull request which shared files changed and why.
