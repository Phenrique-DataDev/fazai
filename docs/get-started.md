# Get started

fazai runs as a small daemon in your Wayland session. You press a key and speak. [Hex](https://github.com/anomalyco/hex) turns your voice into text on your own machine, and the agent you choose does the task on screen. Claude Code, logged in with your Claude subscription, is the default. Codex and OpenCode can be selected instead.

This page takes you from nothing to your first request in about ten minutes.

## What you need

- **A wlroots-style Wayland compositor.** fazai is built for [niri](https://github.com/YaLTeR/niri). sway, Hyprland, river and other compositors with screencopy and the virtual pointer and keyboard protocols work too. GNOME and KDE don't offer those protocols yet, so fazai can't run there.
- **[Hex](https://github.com/anomalyco/hex)** for dictation. fazai starts it with `hex start` if it isn't running.
- **An agent CLI.** Claude Code (the `claude` command), logged in with a Claude subscription, is the default. Codex and OpenCode are alternatives. Their exact login and version requirements are in [step 2](#_2-log-in-to-your-agent).
- **GTK 4 and gtk4-layer-shell**, which draw the capsule.
- **Your user in the `input` group**, so fazai can notice when you touch the mouse or keyboard and stop at once. See [step 3](#_3-let-fazai-see-when-you-take-over).

Optional, for some of what the agent can do:

| package | what it adds |
|---|---|
| `wl-clipboard` | reading and setting the clipboard |
| `xdg-utils` | opening links in your browser |
| `gtk3` (for `gtk-launch`) | launching apps by name |
| `at-spi2-core` | reading buttons and fields by name from the accessibility tree |

The [browser extension](./browser.md) is also optional. It makes browser tasks faster and more reliable. Without it, fazai keeps working in web pages with ordinary screenshots, clicks and typing.

## 1. Install fazai

### Arch Linux

Download the package from the [latest release](https://github.com/nathabonfim59/fazai/releases/latest) and install it:

```bash
sudo pacman -U fazai-0.1.0-1-x86_64.pkg.tar.zst
```

To build from the latest `main` instead, use the `fazai-git` recipe in the repository:

```bash
git clone https://github.com/nathabonfim59/fazai
cd fazai/packaging
makepkg -si
```

Either way you get `/usr/bin/fazai`, a systemd user unit, a launcher and the niri key bindings at `/usr/share/doc/fazai/niri-binds.kdl`. Nothing starts on its own.

### Other distributions

Each release also has a `fazai-<version>-linux-amd64.tar.gz` with the same files under `usr/`. Install GTK 4 and gtk4-layer-shell from your distribution first. Or build it yourself with Go 1.27:

```bash
git clone https://github.com/nathabonfim59/fazai
cd fazai
make build          # bin/fazai
./bin/fazai --demo  # a scripted demo of the capsule, no Hex or agent needed
```

## 2. Log in to your agent

Claude Code is the default agent. You only need to set up Codex or OpenCode if you plan to select one of them.

### Claude Code (default)

```bash
claude auth login
```

Choose your Claude subscription, not an API key. If an `ANTHROPIC_API_KEY` is set in your environment, fazai removes it before starting Claude, so that environment key is not used for the work.

### Codex

Before logging in, set the file credential store in your normal Codex config (`~/.codex/config.toml`, or `$CODEX_HOME/config.toml` if you use `CODEX_HOME`):

```toml
cli_auth_credentials_store = "file"
```

Then:

```bash
codex login
```

Sign in with ChatGPT. fazai needs a stable Codex 0.177.4 or newer and a login stored in Codex's file credential store (`auth.json`). Keyring-only logins and API-key logins don't pass the setup check. Don't edit `auth.json` or keyring entries directly. `OPENAI_API_KEY` and other provider settings are removed from the environment before Codex starts. Codex runtime validates strict configuration and fails closed on unsupported options.

### OpenCode

```bash
opencode auth login
```

Connect a provider and let OpenCode store the account. fazai needs a stable OpenCode 2.2.6 or newer. A stored OAuth account or a key you stored in OpenCode can be used. A key that exists only in the environment cannot. Credentials that merely point at an external secret store are not supported.

If you plan to use Claude Code, no setting change is needed. If you set up Codex or OpenCode, choose it after the daemon is running in [step 4](#_4-start-the-daemon). Leaving the agent empty or set to `claude` uses Claude Code.

## 3. Let fazai see when you take over

```bash
sudo usermod -aG input "$USER"
```

Log out and back in. fazai only watches for activity on your mouse and keyboard so it can pause; it never records what you type. You can turn this requirement off in [Settings](./settings.md), but then fazai can't stop when you grab the mouse.

## 4. Start the daemon

```bash
systemctl --user enable --now fazai
```

Or run `fazai` in a terminal inside your session to watch its log.

Open the Settings page (`fazai ctl show window`), choose the agent you set up, and save before running the setup check. You don't need to change anything for Claude Code.

## 5. Bind the keys

In niri, add these inside the `binds {}` section of `~/.config/niri/config.kdl` (pick other keys if these are taken):

```kdl
Mod+Alt+Space hotkey-overlay-title="fazai: talk" { spawn "fazai" "ctl" "talk"; }
Mod+Alt+Return hotkey-overlay-title="fazai: type" { spawn "fazai" "ctl" "show" "hud"; }
```

niri runs a bind when the key goes down, never when it comes up, so talking is a toggle: press once to start, again to send.

On sway, the same commands go in `bindsym` lines:

```
bindsym Mod4+Mod1+space exec fazai ctl talk
bindsym Mod4+Mod1+Return exec fazai ctl show hud
```

## 6. Check the setup

```bash
fazai doctor
```

```
  ok    Claude Code        Logged in with a Claude subscription (max)
  ok    Hex                Hex API socket reachable
  ok    Takeover detection Keyboard and mouse can be watched
  ok    Virtual input      Compositor offers virtual pointer and keyboard
  ok    Screen capture     Compositor offers screen capture
  ok    Accessibility bus  Accessibility bus reachable
  warn  Browser extension  Browser extension is not connected
```

The first line is the selected agent, so it can say Claude Code, Codex CLI or OpenCode. Anything required that is not `ok` comes with the fix. The accessibility bus and browser extension are optional. A `warn` there doesn't stop fazai. [Troubleshooting](./troubleshooting.md) explains each one. The same checks are on the Setup page of the fazai window (`fazai ctl show window`).

![The Setup page, with one problem to fix](./images/setup-dark.webp "The Setup page in the demo, which reports takeover detection as off.")

## 7. Ask for something

Press `Mod+Alt+Space` and say, for example, *“open the Downloads folder and sort it by date”*. Press it again to send. The capsule shows each step as the agent works. [Using fazai](./using.md) covers the rest.
