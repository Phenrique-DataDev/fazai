# fazai on Windows

The Windows build runs the same agent, tools and approvals as the Linux build, with native Windows code for the screen, input, windows and capsule. It is pure Go and needs no GTK, MSYS2 or Linux layer.

## Build

You need Go 1.27.4 or newer, and PowerShell 7 (`pwsh`) for the release script. The script runs code from your local checkout, so use one you trust. Run these commands from the root of the checkout.

```powershell
pwsh scripts/windows/build.ps1           # writes bin\fazai.exe
pwsh scripts/windows/build.ps1 -Check    # also fails if the checkout or module cache path is in the binary
```

`-Out <file.exe>` picks another place for the binary, relative to your current folder. For a quick development build, run `go build ./cmd/fazai` with `CGO_ENABLED=0`. That one has no icon or version details in Explorer, which only the script adds.

The examples on this page call `fazai` by name. Put the `bin` folder on your `PATH` for the current PowerShell window first.

```powershell
$env:Path = "$PWD\bin;$env:Path"
fazai version
```

Without that step, run `.\bin\fazai.exe` from the checkout instead. To use `fazai` in every new window, add the full path of `bin` to your user `Path` in Windows settings.

## Set up

1. Install [Hex](https://github.com/anomalyco/hex) for dictation. It has Windows installers for x64 and ARM64, which put `hex` on your `PATH`. fazai runs `hex start` when Hex isn't running.
2. Install an agent CLI and log in to it once, as described in [Get started](./get-started.md#_2-log-in-to-your-agent). Use the Windows account that will run fazai.
3. Run `fazai doctor` to check the setup.

`fazai doctor` checks your selected agent, Hex, takeover detection, input, screen capture, UI Automation and the browser extension. It sends no input and makes no model call.

- The agent, Hex, input and capture are required. So is takeover detection, unless you set `need_takeover` to `false`.
- UI Automation and the browser extension are optional, so a problem there is only a warning. If fazai isn't running, the extension's status is unknown.
- If a required check fails, the command exits with a nonzero code.

## Run

Being logged in to an agent is separate from being signed in to Windows, and fazai needs both. Sign in to Windows, start `fazai` from that desktop session and leave it running. It refuses to start as a Windows service, because a service has no desktop to see or click.

Started from Explorer, a browser or a shortcut, fazai closes the console window Windows opens for it and writes its messages to a [log file](#settings-and-data). The window may flash while fazai starts. If the log can't be created, the window stays open, and closing it ends fazai. Started from a terminal, or with `--headless`, fazai keeps using that terminal. To stop fazai, choose **Quit** in the tray menu.

fazai has no global shortcut for talking or typing. Use a tool of your choice to bind a key to one of these commands.

| command | what it does |
|---|---|
| `fazai ctl talk` | Starts listening, or stops and sends if it is listening. |
| `fazai ctl talk start`, `stop`, `cancel` | Separate actions for hold-to-talk bindings. |
| `fazai ctl ask <text>` | Sends a typed request. |
| `fazai ctl cancel`, `resume`, `new` | Ends the turn, continues after a pause, or starts a new conversation. |
| `fazai ctl show` | Opens the [settings window](#the-settings-window). |
| `fazai ctl status` | Prints the state, any pending approval and the setup checks as JSON. |
| `fazai ctl approve`, `deny` | Answers the pending approval. Read `pending` in `fazai ctl status` first, since these commands don't show the question. |
| `fazai doctor` | Checks the setup. |

`fazai --demo` plays a scripted session, which is a safe way to see the capsule. `fazai --headless` runs without the capsule and the tray and prints events as JSON lines. The [command line](./cli.md) page has the rest.

## The capsule

The capsule sits at the top of the primary monitor, or at the bottom if `hud_edge` says so. It shows the same states as on Linux and follows the monitor's scaling. Its text is in English. If an annotation or marker layer would be larger than 8192 pixels on a side or 64 MiB, fazai doesn't draw it.

It never takes keyboard focus. Clicks pass through it to the window underneath, except on its buttons.

- **Stop** ends a running turn.
- **Allow** and **Deny** answer an approval. **Previous** and **Next** turn its pages when it has more than one.
- **Resume** and **Stop** appear while fazai is paused.
- **Close** dismisses a finished answer.

Move the mouse or press a key while fazai is thinking or acting and it pauses. Press Esc on your keyboard to cancel whatever fazai is doing. Both need takeover detection to be working, and it reacts only to input that Windows doesn't mark as injected. Input from a remote-control tool that injects it goes unnoticed.

### Approvals

An approval shows the exact text of the step. A long one wraps, and the capsule grows up to the height of the monitor's work area. Text that still doesn't fit is split into pages, and **Allow** becomes available only after every page has been shown.

- **Previous** and **Next** turn the pages.
- Ctrl+Alt+Page Up and Ctrl+Alt+Page Down do the same while a paged approval is on screen, unless another program already uses those keys.
- The mouse wheel also works over one of the capsule's buttons, if Windows sends it there.

These keys only turn pages. **Allow** in the capsule always takes a click.

If the text contains unsafe or invisible characters that could disguise it, fazai offers only **Deny**, and you can ask for a simpler step. This check doesn't cover the font, which may lack a glyph for some characters. Deny a step if any part of its text looks wrong or shows as an empty box.

An unanswered approval is denied after two minutes. A click counts only for the question that was on screen when you pressed the button.

## The tray

The notification area icon opens a menu with these entries.

| entry | what it does |
|---|---|
| **Talk** or **Stop listening** | Starts dictation, or stops and sends. |
| **New conversation** | Starts fresh. |
| **Open fazai** | Opens the [settings window](#the-settings-window). |
| **Yolo mode** | Turns approvals off or back on. A check mark shows that it is on. |
| **Pause** or **Resume** | Pauses a running turn or continues it. |
| **Quit** | Stops fazai. |

If Windows can't show the icon, the capsule and `fazai ctl` keep working and your settings stay as they are. fazai tries to add the icon again.

The icon stays in place during screenshots, so it can appear in them. While fazai takes a screenshot, clicks or types, it closes an open menu and ignores clicks on the icon.

### Yolo mode

With Yolo mode on, fazai asks for nothing. Shell commands, messages, purchases and deletions all run without your OK, and a mistake or a misleading web page can cost you data or money. It is off until you turn it on, and it stays on across restarts. The capsule shows **Yolo mode** the whole time, even when fazai is idle.

You can turn Yolo mode on only while no request is running. A request counts as running from the start of dictation until it ends, also while fazai is paused or waiting for an approval. During that time fazai refuses, and the wording depends on where you tried.

| from | message |
|---|---|
| `fazai ctl yolo on` or `toggle` | Wait for the current turn to finish before turning on Yolo |
| The tray | Yolo mode can be turned on when fazai is idle. |

You can turn it off at any time.

The tray entry and `fazai ctl yolo on|off|toggle` change the same setting. Turning it off always returns to **Important steps**, including when you had chosen **Every change** before. While takeover detection works, taking over still pauses and Esc still cancels.

## The settings window

**Open fazai** in the tray menu, `fazai ctl show` and `fazai ctl show settings` open it. Opening it again brings the same window forward. It has the fields of the Linux Settings page: agent, model, effort, approvals, takeover detection, follow-up window, language hint, markers and HUD position. Nothing is written until you press **Save**, or Enter in the language or follow-up field. **Discard changes** drops your draft. Closing the window, or pressing Esc, keeps the draft until fazai quits. Esc in a search you have typed clears the search first.

Use Tab, the arrow keys and the Alt shortcuts to move around. The list of models scrolls, and **Search models** filters it by name or ID. The window uses the light system colours; it has no dark theme.

The agent can't use this window. It is left out of screenshots and of the window list, so the window and element tools can't reach it. While fazai clicks or types, the window is hidden, and it ignores input until that ends. When it comes back it doesn't take the keyboard focus, so it may be behind the window the agent was working in. It has no right-click menus.

## Differences from Linux

The GTK window is part of the Linux build only. Windows has a native [settings window](#the-settings-window) instead of its Settings page, and you do the other things another way.

| on Linux | on Windows |
|---|---|
| Text field in the capsule | `fazai ctl ask <text>` |
| Settings page in the main window | The settings window, without the link to Setup. The model list scrolls instead of using pages |
| Conversations page | History files on disk |
| Setup page | `fazai doctor` |
| **Type a request** in the tray | Left out of the menu |
| **Open fazai** in the tray | Opens the settings window |
| Enter and Esc in the capsule | The capsule's buttons, and Esc through takeover detection |

`fazai ctl show` and `fazai ctl show window` (or `settings`) open the settings window. `fazai ctl show hud` does nothing, since the capsule has no text field.

### What replaces what

| need | Linux | Windows |
|---|---|---|
| Screen capture | wlr-screencopy | DXGI Desktop Duplication, with GDI as the fallback |
| Pointer and keys | Wayland virtual input | `SendInput` |
| Window list and focus | niri IPC | Win32 window calls |
| Elements by name | AT-SPI | UI Automation |
| Takeover detection | evdev | Low-level keyboard and mouse hooks |
| Shell for `run_command` | `/bin/sh` | The system's `cmd.exe` |
| Stopping everything a command started | Process group | Job Object |
| Capsule and markers | GTK 4 and layer shell | Layered Win32 windows |

## Settings and data

| what | where |
|---|---|
| Settings | `%APPDATA%\fazai\settings.json` |
| Notes by app | `%APPDATA%\fazai\app-notes.json` |
| Routines | `%LOCALAPPDATA%\fazai\routines.json` |
| Conversation history | `%LOCALAPPDATA%\fazai\history\` |
| Daemon socket | `%LOCALAPPDATA%\fazai\run\fazai.sock` |
| Messages, when fazai has no terminal | `%LOCALAPPDATA%\fazai\logs\fazai.log`, and `fazai.old.log` from the run before |
| Hex's connection file, which fazai only reads | `%APPDATA%\hex\local-api.json` |
| Temporary agent folders | `%LOCALAPPDATA%\fazai\private\` |

Change settings in the [settings window](#the-settings-window). To edit the file by hand, quit fazai before you edit `settings.json`. Create the file if it isn't there yet, and save it as UTF-8 without a byte order mark. Fields you leave out keep their defaults. [Settings](./settings.md#where-things-are-kept) describes the fields, which are `agent`, `model`, `effort`, `approvals`, `need_takeover`, `continue_within`, `language`, `show_overlay` and `hud_edge`.

```json
{
  "agent": "claude",
  "approvals": "consequential",
  "hud_edge": "bottom"
}
```

An absolute `XDG_CONFIG_HOME` or `XDG_STATE_HOME` moves the settings or the history, and `FAZAI_SOCKET` moves the socket. If Hex keeps its data elsewhere, set `HEX_APPLICATION_SUPPORT_DIR` to the absolute path of that folder. fazai then looks for `local-api.json` there.

These folders are readable by your account only, apart from Windows itself and administrators. fazai refuses a settings or history path that is a link or that other accounts can open. The socket accepts only programs running as your user.

History holds text and step summaries. Screenshots and audio are never written to disk. To delete a conversation, quit fazai and remove its file from the history folder.

### Timing trace

To measure real sessions, set `FAZAI_TRACE_DIR` to a folder before you start fazai. Each run then writes a new `fazai-trace-<date>-<time>.jsonl` file there. If that name is taken, it adds a number, as in `-2`. Tracing is off unless you set the variable.

A trace records when each state, step, approval and turn started or ended, which tools ran, whether setup checks passed, and the length, step count and reported cost of each turn. For your requests and the replies it records only the number of characters. It leaves out their words, screenshots, audio, tool arguments, approval text, the text of notices and errors, model names and the values of your settings. Microphone levels, partial transcripts and partial replies aren't recorded at all. It still shows when you used fazai and what kind of steps ran, so treat a trace as sensitive and read it before you share it.

The folder must be on a local drive and private to your account. fazai creates it if its parent folder exists, and refuses an existing folder that others can open. It never changes the permissions of an existing folder. If the disk falls too far behind, fazai drops records and writes how many were lost. If the trace can't start, fazai logs the reason and runs without it. Delete old traces yourself.

## Agents

Claude Code, Codex and OpenCode all work with the logins you already have. fazai finds each CLI in your `PATH`, as an `.exe` or as the `.cmd` file npm installs. It reads the npm file and starts the program it names, so requests never pass through `cmd.exe`.

- **Working folder.** Each session starts in an empty private folder. On Windows these folders are on disk, under `%LOCALAPPDATA%\fazai\private\`, and are removed when the session ends.
- **Codex.** fazai copies your `auth.json` into the session's private folder. The file must be private to your account. After Codex has exited, fazai compares the copy with what it started from. It writes a refreshed login back only if the copy is still private and valid, and your own file still has exactly its original contents. If your file changed or was removed during the session, fazai leaves it alone.
- **OpenCode.** The session gets a private copy of the stored login. Folders left by a crash are cleaned up the next time fazai starts.
- **Processes.** Each agent runs in a Job Object that ends everything it started.
- **Cleanup.** When a session ends, fazai waits up to two seconds for all of its processes to exit before it deletes the private folder. If it can't confirm that they ended, it keeps the folder and reports an error. OpenCode's kept folders are cleaned up when fazai starts again and nothing is using them. Folders kept for Claude Code or Codex stay in `private`. A kept Codex folder can hold a login that was refreshed but not written back, so removing it can lose that login. Before you remove one, quit fazai, check that no agent process is still running, and check that Codex still works from a terminal. If it asks you to log in, run `codex login`.

[Safety and privacy](./safety.md) covers what each agent can reach and what leaves your machine.

## Browser extension

The [browser extension](./browser.md) lets the agent work with elements in the active tab. Register fazai with your browsers first.

```powershell
fazai browser install
fazai browser install --browser edge    # only one browser
```

| `--browser` | registry key under `HKCU\Software` |
|---|---|
| `chrome` | `Google\Chrome\NativeMessagingHosts\com.fazai.browser` |
| `edge` | `Microsoft\Edge\NativeMessagingHosts\com.fazai.browser` |
| `chromium`, `brave`, `helium` | `Chromium\NativeMessagingHosts\com.fazai.browser` |

`all` is the default. Brave and Helium are expected to use Chromium's registration, but this is unverified on real installs.

The command writes one manifest, `%LOCALAPPDATA%\fazai\browser\com.fazai.browser.json`, and points each key at it. It prints everything it wrote and needs no administrator rights. The manifest names the `fazai.exe` you ran, so run the command again after you move that file. The path must be on a local drive and can't contain any of these characters.

```text
% ! " ^ & | < >
```

Then load the `extension` folder of a source checkout as an unpacked extension, as described in [Load the extension](./browser.md#_2-load-the-extension). In Edge the page is `edge://extensions`. `fazai doctor` shows whether the extension is connected while fazai is running.

To unregister, delete the `com.fazai.browser` keys above and the manifest.

## Screens, input and apps

**Coordinates.** fazai works in physical pixels across all monitors, including ones left of or above the primary. It asks Windows for coordinates that account for each monitor's scaling. A point outside every monitor is an error and nothing is clicked.

**Capture.** fazai asks Windows to leave the capsule and markers out of screenshots. Where Windows can't, fazai hides them first. If it can't confirm either, it takes no screenshot. During fazai's own clicks, typing and key presses, the capsule's buttons are switched off and the pointer passes through.

**Typing.** Text is entered as Unicode, whatever your keyboard layout.

**Commands.** `run_command` runs one line through the system's `cmd.exe`, in your user folder. AutoRun commands are skipped. The whole command line can be at most 8191 UTF-16 code units, which includes the full path of `cmd.exe`, its switches, the quotes and the command itself. Programs it leaves in the background end with it.

**Apps.** `launch_app` takes a program name such as `notepad`, or a Store app ID. Paths, arguments and scripts are refused. The approval names the file that will run, and nothing starts if that name points to another file by then.

### Limits

- The lock screen and administrator prompts are out of reach, since Windows shows them on a separate desktop.
- Windows can block input to programs running as administrator. The step then fails with an error.
- Windows can refuse to bring a window to the front. fazai checks and reports it.
- Games and custom-drawn apps often expose few elements to UI Automation. fazai works from screenshots there.
- When an app marks a field as a password, fazai doesn't read its contents through UI Automation. A password shown in plain text on screen can still appear in a screenshot.

- If Desktop Duplication isn't available, as can happen in Windows Sandbox, fazai captures through GDI and tries Desktop Duplication again later.
- The capsule doesn't follow the Windows setting that turns animations off.
- The Windows build has been tested on Windows Server 2025 with a basic display. It hasn't been tested yet on a Windows 11 desktop with a graphics card.

## Development

Windows code lives beside the Linux code. [Keeping Linux and Windows in step](./windows-sync.md) explains the split and how to bring changes across.

| area | code |
|---|---|
| Capture, input, windows | `internal/desktop/win32` |
| UI Automation | `internal/desktop/uia` |
| Takeover hooks | `internal/takeover/hook_windows.go` |
| Capsule, overlay and tray | `internal/ui/winhud` |
| Private files, jobs, clipboard | `internal/winsys` |
| Wiring | `cmd/fazai/*_windows.go` |

### Tests

`go vet ./...` and `go test ./...` run on Windows with `CGO_ENABLED=0`. Tests that send input or show the live capsule skip themselves there. CI runs them on every pull request, along with the script tests and a release build with `-Check`. From Linux, `make cross` vets the Windows build without running it.

Tests that click, type or take focus run in Windows Sandbox.

```powershell
pwsh scripts/windows-sandbox/run.ps1
```

You need PowerShell 7, Go, and Windows Sandbox with its `wsb` command. Close any open sandbox first. The script does the following.

1. It builds a fixed list of test programs into a new folder.
2. It starts a fresh sandbox with networking, clipboard sharing and device redirection off. The test programs are mapped read-only, and only a results folder is writable.
3. It checks inside the sandbox that it really is one, then runs the tests.
4. It stops the sandbox it started, removes the test programs and keeps the logs.

The run fails if any listed test fails, is skipped or leaves no result. `-Out` picks an existing local folder for the results, and `-TimeoutMinutes` accepts 5 to 90, with 30 as the default.

The project also maintains disposable virtual machines for these tests. Tests that send input need two things, the `FAZAI_LIVE_WIN32_INPUT=1` opt-in and one of these two environments. They skip if either is missing. The sandbox script sets the opt-in inside the sandbox.

`FAZAI_LIVE_WIN32=1` is a separate opt-in for tests that read the real desktop or install input hooks. Use it only on a disposable Windows machine.
