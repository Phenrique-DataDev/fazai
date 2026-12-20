# Windows port: map and plan

fazai's Linux build is the reference and stays as it is. The Windows build is an addition that
lives next to it:

- Files that only make sense on the original desktop carry `//go:build !windows`. Their code and
  behavior on Linux are unchanged.
- The Windows counterparts sit in their own `_windows.go` files and packages.
- The Windows build is pure Go: `CGO_ENABLED=0`, no GTK, no MSYS2, no Linux emulation. It calls
  Win32 directly through `golang.org/x/sys/windows`, which is already part of the module graph
  through `golang.org/x/sys`, so no new dependency is added.
- Where the native API does not cover a need, the gap is written down as an optional
  system addition (see the last section) rather than hidden behind a translation layer.

## What we have

| Area | Package | Linux implementation | Portable? |
|---|---|---|---|
| Contracts | `internal/desktop` | `Screen`, `Windows`, `Input`, `A11y` interfaces | yes |
| Orchestration | `internal/core`, `internal/orchestrator`, `internal/mcp`, `internal/ui/hudmodel` | pure Go | yes (`orchestrator` is blocked only through `health`) |
| Screen capture | `internal/desktop/wayland`, `internal/wl/wire` | wlr-screencopy over a hand-written Wayland wire client | no |
| Synthetic input | `internal/desktop/wayland` | zwlr virtual pointer + zwp virtual keyboard | no |
| Windows/focus | `internal/desktop/niri` (+ sway IPC in tests) | compositor IPC socket | no |
| Accessibility | `internal/desktop/atspi` | AT-SPI over the D-Bus session bus | no |
| Takeover | `internal/takeover` | evdev `/dev/input/event*`, uinput filtered as virtual | no |
| Agent process | `internal/agent` | `Setpgid`, `kill(-pgid)`, `waitid(WNOWAIT)` | no |
| Tool processes | `internal/tools` | the same, plus `/bin/sh -c`, `wl-copy`/`wl-paste`, `xdg-open`, `gtk-launch` | no |
| Local socket | `internal/ipc` | AF_UNIX in `$XDG_RUNTIME_DIR/fazai`, `SO_PEERCRED` uid check | partly (AF_UNIX exists on Windows) |
| Settings/history | `internal/config` | XDG dirs, `O_NOFOLLOW\|O_NONBLOCK` reads | partly |
| Hex client | `internal/hexapi` | HTTP to the local Hex API; discovery file under XDG data | mostly (discovery path) |
| Setup probes | `internal/health` | Wayland protocol probe, AT-SPI probe, Claude/Hex probes | partly |
| UI | `internal/ui/...` | GTK4 + gtk4-layer-shell through gotk4 (cgo) | no |
| Test helpers | `internal/ui/uitest` | private sway/niri sessions, uid checks | no (Linux live tests only) |

Cross-compiling with `GOOS=windows CGO_ENABLED=0` on `fa484c8` builds 13 of 34 packages. The
10 test binaries that build pass natively on Windows 11.

## Windows counterparts

| Need | Windows API (native) | Notes |
|---|---|---|
| Outputs | `EnumDisplayMonitors`, `GetMonitorInfoW` | Per-monitor DPI v2 awareness. Windows has no single logical plane once monitors use different DPIs, so the desktop layout is the physical virtual desktop and `Scale` is 1: capture, hit-testing and `SendInput` all agree on it |
| Capture | DXGI Desktop Duplication per monitor, GDI `BitBlt` as the fallback | One duplication per monitor on that monitor's adapter, a staging texture reused between frames, an unchanged screen served from the last frame. A failure falls back to GDI; the retry delay starts at 30 s and doubles up to 10 min, so a session where duplication never works stops paying for it |
| Pointer and keys | `SendInput` (`MOUSEEVENTF_ABSOLUTE\|MOUSEEVENTF_VIRTUALDESK`, `KEYEVENTF_UNICODE` for `Type`) | Unicode typing is layout-independent, like the Wayland keymap trick |
| Window list/focus | `EnumWindows`, `GetWindowTextW`, `GetWindowThreadProcessId`, `DwmGetWindowAttribute(DWMWA_CLOAKED)`, `SetForegroundWindow` | Foreground lock: an empty relative `SendInput` move makes fazai the last input sender, which may set the foreground; `AttachThreadInput` is the fallback. No key is pressed (an `ALT` tap can open menus) |
| Takeover | `SetWindowsHookExW(WH_MOUSE_LL / WH_KEYBOARD_LL)` on a dedicated locked OS thread with a message loop | Events with `LLMHF_INJECTED` / `LLKHF_INJECTED` are fazai's own (or another injector's) and are ignored, the same rule as `isVirtualDevice` |
| Process groups | Job Object with `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, `TerminateJobObject` | Replaces `Setpgid` + `kill(-pgid)`; the job also reaps grandchildren |
| Shell | `cmd.exe /d /s /c` (`ComSpec`) | `pwsh` is not assumed |
| Clipboard | `OpenClipboard`, `GetClipboardData(CF_UNICODETEXT)`, `SetClipboardData` | No helper process |
| Open URL / launch app | `ShellExecuteW` (`open`) / `shell:AppsFolder\<AUMID>` through `explorer.exe` | `launch_app` takes a Start-menu app ID instead of a desktop-file ID |
| Local socket | AF_UNIX (Windows 10 1803+) in `%LOCALAPPDATA%\fazai`; peer check with `SIO_AF_UNIX_GETPEERPID` + the peer's token user SID | Same wire, same clients |
| Settings/history | `%APPDATA%\fazai` / `%LOCALAPPDATA%\fazai` (`os.UserConfigDir`, `os.UserCacheDir`) | Symlink refusal through `Lstat` + reparse-point check |
| Accessibility | UI Automation (`IUIAutomation`, `CUIAutomation8`) through COM vtables, no cgo | One COM worker thread (MTA). The control-view tree is read with one cache request (19 properties), roles are mapped to the AT-SPI vocabulary the model already knows, and actions use the Invoke, Toggle, SelectionItem, ExpandCollapse and Value patterns after a live recheck of the element |
| HUD | Layered, topmost, no-activate windows (`WS_EX_LAYERED\|WS_EX_TOPMOST\|WS_EX_NOACTIVATE`, plus `WS_EX_TRANSPARENT` for pulses and annotations) updated with `UpdateLayeredWindow` | The capsule is drawn in Go (premultiplied BGRA, antialiased shapes); GDI only rasterizes the text. `SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE)` keeps every fazai surface out of screenshots; without it `HideForCapture` hides them and waits for `DwmFlush`. The GTK UI stays Linux-only |

## Order of work

| Step | State |
|---|---|
| 1. **Split**: Linux-only files carry `!windows`, mixed functions move verbatim to `_unix.go` | done |
| 2. **Core on Windows**: Job Objects, `cmd.exe`, Win32 clipboard, `ShellExecute`, AF_UNIX peer check, config dirs, Hex discovery | done |
| 3. **Desktop backend** `internal/desktop/win32`: outputs, BitBlt capture, `SendInput`, window list and focus | done; input checked live in Windows Sandbox |
| 4. **Takeover** with low-level hooks (`internal/takeover/hook_windows.go`) | done |
| 5. **HUD** `internal/ui/winhud`: capsule, approval and stop buttons, pulses, annotations | done; the settings, history and text-entry windows of the GTK UI are not ported |
| 6. **UI Automation** `internal/desktop/uia` | done |
| 7. **DXGI capture** `internal/desktop/win32/dxgi.go` | done |

`cmd/fazai` picks the backends in `platform_unix.go` / `platform_windows.go`. On Windows
`fazai doctor` checks synthetic input and capture on the interactive desktop (`OpenInputDesktop`
plus a 1×1 capture, nothing sent), the takeover hooks, Claude Code and Hex.

### How it is tested

- `go vet ./...` and `go test ./...` pass natively on Windows (`CGO_ENABLED=0`). The tests whose
  fixtures are POSIX (shell scripts standing in for `claude`, `/home` paths, Linux desktop helpers)
  call `posixOnly(t)` and skip there; the Windows behavior has tests of its own
  (`*_windows_test.go`).
- Tests never touch the user's profile or desktop: the Win32 clipboard, `ShellExecute` and app
  launches go to an injected `tools.Exec.Runner` as `fazai-win32:*` pseudo commands, and the
  test binaries point `%APPDATA%`/`%LOCALAPPDATA%` at a temp folder.
- `FAZAI_LIVE_WIN32=1` runs read-only live tests: monitors, windows, one capture held in memory,
  DXGI against GDI, a UI Automation snapshot of the focused window, and the hooks installed and
  removed.
- Tests that inject input or act on windows (`TestSandbox*`) need `FAZAI_LIVE_WIN32_INPUT=1` and
  skip unless the account is `WDAGUtilityAccount`, so they only ever run inside Windows Sandbox.
  `pwsh scripts/windows-sandbox/run.ps1` builds the test binaries on the host, starts a sandbox
  with networking and clipboard off through the `wsb` command line, runs them at logon and copies
  the logs back. They open their own windows (`internal/winsys/wintest`) and check what arrived:
  - **Input:** clicks, a double click, drag, wheel, Unicode typing (including a surrogate pair)
    and a chord. The takeover hooks report none of it as physical input.
  - **UI Automation:** a button is invoked, an edit is set, a check box is toggled and an
    element is focused. A stale snapshot is refused.
  - **HUD:** a scripted turn runs, Allow is clicked with real input, and the foreground does not
    move. The capsule is excluded from capture, and pulses and annotations come and go.
- Windows Sandbox may refuse Desktop Duplication (`DXGI_ERROR_INVALID_CALL` or `ACCESS_LOST`,
  sometimes after a good first frame). There the DXGI test skips and capture uses GDI.
- Linux is checked in the Arch container as before: `make check` and the sway/niri live suites.

## Capture speed

`FAZAI_LIVE_WIN32=1 go test ./internal/desktop/win32 -run LiveDXGI` captures each monitor ten
times with each path (RTX 4080 SUPER, two 2560×1440 monitors):

| Path | Per capture | Notes |
|---|---|---|
| DXGI, first frame | 30–220 ms | opens the duplication; once per monitor |
| DXGI, after that | 5.6–6.3 ms | 99.6–100% of pixels match GDI (the screen keeps changing between the two captures) |
| GDI `BitBlt` | 23–30 ms | |

## Screenshot pipeline speed

`go run -tags fazbench ./internal/tools/fazbench` is a deterministic workload (1080p, 1440p
and 4K desktops, scaled to `maxImageEdge` and PNG-encoded) that prints one digest of every
image. Profiling it put 35% of CPU time in `scaleDown`. The filter now computes each column's
footprint once, reads `Pix` directly and splits rows across up to 8 CPUs. Each pixel sums the same
terms in the same order, so the output is byte-for-byte the same
(`TestScaleDownMatchesReferenceFilter` checks it against the old filter):

| Capture | Before | After, 1 CPU | After, 16 CPUs |
|---|---|---|---|
| 1920×1080 | 136 ms | 32 ms | 6 ms |
| 2560×1440 | 107 ms | 29 ms | 5.4 ms |
| 3840×2160 | 207 ms | 52 ms | 10.7 ms |

## Optional system additions

These are not required to build or run. They help only where the native path falls short.

- **Go 1.27.4+** to build (`winget install GoLang.Go`).
- **Hex for Windows** (`hex-setup-<ver>-windows-x64.exe`) for dictation, and the `claude` CLI.
- If a remote session or a secure desktop (UAC prompt, lock screen) blocks `SendInput`, no user-mode
  API can inject there. That limit is the same for every Windows automation tool and is reported,
  not worked around.
