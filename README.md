# fazai

> *faz aí* (Brazilian Portuguese): "go on, do it".

Say what you want; fazai does it on your Linux desktop. Hold a key, speak (transcribed locally by
[Hex](https://github.com/anomalyco/hex)), and Claude, running on your own Claude Code
subscription, looks at the screen and clicks, types and scrolls for you, showing each step
in a small capsule at the top of the screen. Touch your mouse or keyboard and it stops.

Wayland first, [niri](https://github.com/YaLTeR/niri) first (also sway, Hyprland, river).

**Docs:** https://nathabonfim59.github.io/fazai/

**Status:** early development. macOS support is in [beta](docs/macos.md), and Windows is an
[early preview](docs/windows.md). The rest of this page is about Linux.

## Requirements

- A Wayland compositor — niri first; sway, Hyprland and other wlroots compositors that
  implement wlr-screencopy and the virtual pointer/keyboard protocols should work too.
  GNOME and KDE are not supported yet (screen capture needs a portal implementation and
  there is no virtual input).
- [Hex](https://github.com/anomalyco/hex) installed (local dictation). fazai runs `hex start`
  if Hex isn't running.
- The `claude` CLI, logged in with your Claude Code subscription. fazai never uses an API key.
- Membership in the `input` group, so fazai can watch your real mouse and keyboard and pause
  the agent the instant you take over:

      sudo usermod -aG input "$USER"

  Log out and back in afterwards.
- Optional tools used by the agent: `wl-clipboard` (clipboard get/set), `xdg-utils`
  (`xdg-open` for URLs), `gtk-launch` from `gtk3` (launching apps), `at-spi2-core`
  (accessibility tree).

Run `fazai doctor` to check all of this; it prints what is missing and how to fix it.

## Install

### Arch Linux

Build and install the package from this repository (`packaging/PKGBUILD`):

    cd packaging
    makepkg -si

It installs the binary, a systemd user unit, a `.desktop` launcher and the niri key
bindings snippet at `/usr/share/doc/fazai/niri-binds.kdl`. Nothing is enabled
system-wide; the user unit stays off until you enable it (below). An AUR package
is planned once fazai is released.

### From source

    git clone https://github.com/nathabonfim59/fazai
    cd fazai
    make build            # needs go 1.27, pkgconf, gtk4 and gtk4-layer-shell
    ./bin/fazai --demo    # scripted demo, no Hex/Claude needed

## Running

Start the daemon inside your graphical session (the HUD appears when you press the key):

    fazai                 # same as `fazai daemon`

Or via the user unit installed by the package (not enabled automatically):

    systemctl --user enable --now fazai

## Key bindings (niri)

Add inside the `binds {}` section of `~/.config/niri/config.kdl`:

```kdl
// Press to start listening, press again to stop and send.
Mod+Alt+Space { spawn "fazai" "ctl" "talk"; }
// Type a request instead of speaking (HUD text mode).
Mod+Alt+Return { spawn "fazai" "ctl" "show" "hud"; }
```

These are suggested defaults — pick combinations that are unused in your own
config. niri binds fire on key press only — there is no key-release action, so
hold-to-talk isn't possible; the toggle is the niri-native way. Esc inside the
HUD cancels the current turn (or bind `fazai ctl cancel` to a key, see
`niri-binds.kdl`).

## Command line

    fazai daemon [--demo] [--headless]   run the daemon (default command)
    fazai ctl talk                       start listening, or stop and send if listening
    fazai ctl talk start|stop|cancel     explicit hold-style control
    fazai ctl ask <text>                 send a typed request
    fazai ctl show [hud|window]          HUD in text mode / the main window
    fazai ctl cancel | resume            cancel the turn / resume after a pause
    fazai ctl new                        start a new conversation
    fazai ctl approve | deny             answer a pending approval
    fazai ctl status                     print the daemon state as JSON
    fazai doctor                         check the setup, print fixes
    fazai mcp                            MCP stdio server (fazai starts it for claude)
    fazai version

`FAZAI_SOCKET` overrides the daemon socket (`$XDG_RUNTIME_DIR/fazai/fazai.sock`).

Debug logs: GLib and GTK messages below warning level are hidden unless you set
`FAZAI_DEBUG=1`, and GLib also drops debug lines from named domains unless
`G_MESSAGES_DEBUG=all` is set. For everything: `FAZAI_DEBUG=1 G_MESSAGES_DEBUG=all fazai daemon`,
or `systemctl --user edit fazai` and add both as `Environment=` lines, then
`journalctl --user -u fazai -f`.

## Safety

- Touching your own mouse or keyboard pauses the agent immediately; Esc cancels.
- Shell commands always ask first in the HUD; other consequential actions (send,
  delete, submit…) ask according to your settings — they ask by default.
- `claude` runs with only fazai's MCP tools, no API key, in an empty private directory.
- No screenshots or audio are written to disk; history stores text and step summaries.

## License

MIT
