# fazai on macOS

The macOS build runs the same agent, tools and approvals as the Linux build, with native code for the screen, input, windows and capsule. macOS support is in beta, for macOS 14 or newer on Apple silicon and Intel. Read [what hasn't been tested](#not-tested-yet) before you rely on it.

Two parts depend on your Mac.

- **Voice** needs [Hex](https://github.com/anomalyco/hex), which needs Apple silicon and macOS 15. On an Intel Mac, or on macOS 14, you type your requests.
- **OpenCode** isn't supported, because it saves screenshots to disk. Use Claude Code or Codex.

## Build

You need Go 1.27.4 or newer and Apple's Command Line Tools (`xcode-select --install`). Xcode isn't needed. The script runs code from your local checkout, so use one you trust.

```bash
scripts/macos/build.sh                  # writes dist/macos/Fazai.app and a zip of it
scripts/macos/build.sh --out <folder>   # another place, relative to your current folder
```

The app runs on both processors. Move `Fazai.app` to your Applications folder before you open it, and keep it there. macOS doesn't list an app in a temporary folder such as `/tmp` under **Privacy & Security**, so you couldn't give it permissions.

Without a certificate the app gets an ad-hoc signature. It isn't notarized, so macOS blocks a copy that came through a browser or a message. If you trust where it came from, try to open it once, then choose **Open Anyway** under **Privacy & Security** in System Settings. An app you built on the same Mac opens normally.

### Rebuilding and permissions

macOS ties the permissions below to the app's signature. An ad-hoc signature changes with every build, so macOS can forget them after you rebuild or update, even while System Settings still shows them turned on. If that happens, remove Fazai from each list with the minus button, open it again and allow it again.

A certificate that stays the same should avoid this. If you have a code signing certificate in your keychain, name it.

```bash
FAZAI_SIGN_IDENTITY="My certificate" scripts/macos/build.sh
```

`codesign` then uses the certificate, and macOS may ask you to allow that. The script never reads or changes a keychain itself.

## Set up

1. Install [Hex](https://github.com/anomalyco/hex) if your Mac can run it. fazai runs `hex start` when Hex isn't running, and also finds the command inside `/Applications/Hex.app`.
2. Install Claude Code or Codex and log in to it once, as described in [Get started](./get-started.md#_2-log-in-to-your-agent).
3. Open Fazai from your Applications folder. It lives in the menu bar and has no Dock icon.
4. Give it the [permissions](#permissions) it needs, then quit and open it again.
5. Check the setup with `fazai doctor`.

The command line program is inside the app. To call it by name in a terminal, add its folder to your `PATH`.

```bash
export PATH="/Applications/Fazai.app/Contents/MacOS:$PATH"
fazai doctor
```

An app opened from Finder doesn't see the `PATH` of your terminal. fazai also looks for the agent in the usual install folders, such as `/opt/homebrew/bin`, `/usr/local/bin` and the ones in your home folder.

Start fazai as an app, not by running `fazai` in a terminal. macOS gives permissions to the program that started another one, so from a terminal they would go to the terminal and everything you run in it.

### Permissions

macOS asks for each of these separately. You find them in System Settings, under **Privacy & Security**.

| permission | why fazai needs it |
|---|---|
| **Screen Recording** (**Screen & System Audio Recording** on newer versions) | To take the screenshots the agent works from, and to read window titles. fazai records no audio. |
| **Accessibility** | To click and type, bring windows to the front, and read buttons and fields by name. |
| **Input Monitoring** | To notice when you use your mouse or keyboard, so it can pause. It never records what you type. |

fazai asks for a permission only when you choose to, never on its own or because the agent wants it. Without Screen Recording or Accessibility it can't work. Without Input Monitoring it doesn't act, because it couldn't stop when you take over. **Require takeover detection** can't be turned off on macOS. macOS applies Screen Recording only after fazai starts again.

These permissions are broad. An app that has them can see your screen and control your Mac, and macOS may treat a command you approved as part of fazai. Read a command before you allow it.

macOS may also ask whether fazai can use your Desktop, Documents or Downloads folder. That comes from an approved command that reaches into the folder.

`fazai doctor` changes nothing and never asks for a permission. macOS answers a check run in a terminal for the terminal, so it can differ from what the app has. `fazai ctl status` shows the checks of the running app.

### Start at login

fazai doesn't add itself to your login items. To start it with your Mac, add Fazai under **General**, **Login Items** in System Settings.

## Talk and type

Press **Control-Option-Space** in any app to open or close the text prompt. macOS uses the same keys to switch between input sources if you have several, and then both happen. fazai's shortcut can't be changed yet, but you can change the macOS one in System Settings, under **Keyboard**, **Keyboard Shortcuts**, **Input Sources**.

You can also use the menu bar icon, or bind a key to one of these commands with a tool of your choice.

| command | what it does |
|---|---|
| `fazai ctl talk` | Starts listening, or stops and sends if it is listening. Needs Hex. |
| `fazai ctl ask <text>` | Sends a typed request. |
| `fazai ctl cancel`, `resume`, `new` | Ends the turn, continues after a pause, or starts a new conversation. |
| `fazai ctl status` | Prints the state, any pending approval and the setup checks as JSON. |
| `fazai ctl approve`, `deny` | Answers the pending approval. Read `pending` in `fazai ctl status` first, since these commands don't show the question. |
| `fazai doctor` | Checks the setup. |

The [command line](./cli.md) page has the rest.

The capsule shows the same states as on Linux. It stays clear of the menu bar and the camera housing, appears on every Space and never takes the keyboard from your app. fazai hides the capsule and its markers before each screenshot. If it can't confirm that they are gone, it takes no screenshot.

Move the mouse or press a key while fazai is working and it pauses at once. Press Esc to cancel. fazai refuses to act while it can't watch for this, which includes the lock screen and any time an app hides the keyboard from others (Secure Input, as in password fields).

## Agents

fazai uses the login you already have.

- **Claude Code** keeps its login in the macOS keychain. Claude Code reads it, and fazai never does. fazai starts Claude Code so that it doesn't save the session.
- **Codex** needs the file login described in [Get started](./get-started.md#codex). fazai links to your `auth.json` and never copies it.
- **OpenCode** is refused with a message that says why.

### Codex and the disk

Linux gives Codex a folder in memory. A normal macOS user has no such place, so its session folder is on disk, under `~/Library/Caches/fazai/private/`. Only your account can open it. fazai removes it when the session ends, and clears what a crash left behind the next time it starts.

fazai still writes no screenshot there, and stops Codex from doing so.

- The session isn't saved, and fazai refuses to go on if Codex says otherwise.
- Codex normally copies its internal log to a database. It leaves screenshots out, but fazai doesn't rely on that. It keeps the database from being created, and checks that before the first request.
- fazai accepts only Codex versions whose code was read for this, now 0.177.4 up to 0.179. It refuses a newer one until someone has checked it.

This was established by reading Codex's source, not by watching a real session. macOS can also move memory to its swap file, which it encrypts.

## Browser extension

The [browser extension](./browser.md) lets the agent work with elements in the active tab. Register fazai with your browsers first, from the copy in your Applications folder.

```bash
fazai browser install
```

Browsers don't open folders inside an app easily, so copy the extension out before you load it as described in [Load the extension](./browser.md#_2-load-the-extension).

```bash
cp -R /Applications/Fazai.app/Contents/Resources/extension ~/fazai-extension
```

[Register the native host](./browser.md#_1-register-the-native-host) lists the files this writes on macOS. Run `fazai browser install` again if you move the app, and copy the extension again after an update.

## Settings and data

| what | where |
|---|---|
| Settings | `~/Library/Application Support/fazai/settings.json` |
| Notes by app | `~/Library/Application Support/fazai/app-notes.json` |
| Routines | `~/Library/Application Support/fazai/routines.json` |
| Conversation history | `~/Library/Application Support/fazai/history/` |
| Daemon socket | `~/Library/Application Support/fazai/run/fazai.sock` |
| Hex's connection file, which fazai only reads | `~/Library/Application Support/hex/local-api.json` |
| Codex session folders, only while in use | `~/Library/Caches/fazai/private/` |

To edit the settings by hand, quit fazai first. [Settings](./settings.md#where-things-are-kept) describes the fields. An absolute `XDG_CONFIG_HOME` or `XDG_STATE_HOME` moves the settings or the history, and `FAZAI_SOCKET` moves the socket.

History holds text and step summaries. Screenshots and audio are never written to disk.

To uninstall, quit fazai and delete the app and the folders above that belong to fazai. Remove the [browser files](./browser.md#uninstall) and the entries in **Privacy & Security** too.

## What replaces what

| need | Linux | macOS |
|---|---|---|
| Screen capture | wlr-screencopy | ScreenCaptureKit |
| Pointer and keys | Wayland virtual input | `CGEvent` |
| Window list and focus | niri IPC | Window list and Accessibility |
| Elements by name | AT-SPI | Accessibility |
| Takeover detection | evdev | A listen-only event tap |
| Clipboard | `wl-clipboard` | The system clipboard |
| Shell for `run_command` | `/bin/sh` | `/bin/sh` |
| Capsule and markers | GTK 4 and layer shell | AppKit panels |

`launch_app` takes an app name such as `Safari`, or its identifier such as `com.apple.Safari`. Paths and arguments are refused. Shortcuts follow your current keyboard layout.

## Not tested yet

The macOS build was written on one Intel Mac with macOS 26 and a single screen. Its automatic tests use stand-ins for the parts that see or control the screen. The beta was built and tested on that Mac, and its demo was tried by hand there. The real sessions below ran on a slightly older build. These still need a check on a real desktop.

- Everything on Apple silicon. The app is built for it, and no one has run it there.
- macOS 14, 15 and 27, and Macs with a camera housing.
- Several screens, screens with different scaling, and apps in full screen.
- Long sessions and other apps. On that Mac, Claude Code opened TextEdit and typed one line. A script in place of the agent also tried two shortcuts, scrolling, dragging, and a command that was allowed and one that was denied, only with TextEdit.
- How fast fazai pauses when you touch a real mouse, trackpad or keyboard.
- Whether permissions survive a rebuild with a certificate, and what an approved command can do with them.
- Voice through Hex.
- A real Codex session.
- The browser extension in each browser.

If something goes wrong, please open an issue with your macOS version, your Mac's processor and the output of `fazai doctor`.

## Development

| area | code |
|---|---|
| App, signature and icon | `scripts/macos/build.sh`, `packaging/macos/Info.plist` |
| Codex's folder on disk | `internal/agent/private_dir_darwin.go`, `internal/agent/codex_logs_darwin.go` |
| Processes | `internal/macsys` |
| Wiring | `cmd/fazai/*_darwin.go` |

```bash
go build ./cmd/fazai           # a quick build without the app around it
scripts/macos/build.test.sh    # tests the build script; signs nothing with a certificate
```

Tests never touch your desktop. The ones that need a real screen, input or permission skip themselves unless a `FAZAI_LIVE_MACOS_*` variable is set, and belong on a Mac you can spare. `make check` needs GTK, so it doesn't run on macOS.

To accept a newer Codex, read what it writes to disk first. The comments in `internal/agent/codex_logs_darwin.go` say where to look.
