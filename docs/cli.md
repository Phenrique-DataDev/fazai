# Command line

Everything the keys and the window do is also a command, so you can bind keys in any compositor or script fazai.

```
fazai daemon [--demo] [--headless]   run the daemon (also what plain `fazai` does)
fazai ctl talk                       start listening, or stop and send if listening
fazai ctl talk start|stop|cancel     start, stop and send, or drop the recording
fazai ctl ask <text>                 send a typed request
fazai ctl show [hud|window]          open the capsule's text field, or the window
fazai ctl cancel                     cancel the current turn
fazai ctl resume                     continue after a pause
fazai ctl new                        start a new conversation
fazai ctl approve | deny             answer the pending approval
fazai ctl yolo on|off|toggle         toggle approvals between yolo (ask for nothing) and the default
fazai ctl notes                      list your notes by app
fazai ctl notes add <app> <text>     add a note for an app or site
fazai ctl notes remove <app> [n]     remove note n, or all of the app's notes
fazai ctl routine                    list your saved routines
fazai ctl routine save <name>        save the last finished request as a routine
fazai ctl routine run <name>         run a routine
fazai ctl routine show <name>        print a routine's request and steps
fazai ctl routine remove <name>      delete a routine
fazai ctl status                     print the daemon's state as JSON
fazai doctor                         check the setup and print fixes
fazai mcp                            the MCP server fazai starts for the selected agent (not for you)
fazai version
```

## The daemon

`fazai daemon` must run inside your Wayland session. It refuses to start without `WAYLAND_DISPLAY`, except with `--demo`.

- `--demo` plays a scripted session with no Hex, agent or compositor protocols needed. Good for seeing the capsule.
- `--headless` prints events as JSON lines instead of drawing the capsule. On macOS it only works together with `--demo`.

Only one daemon runs per user. `fazai ctl` talks to it over `$XDG_RUNTIME_DIR/fazai/fazai.sock`, which only your user can open; set `FAZAI_SOCKET` to use another path.

## Hold to talk

niri can't bind a key release, so the suggested binding is a toggle. Compositors that can bind releases (sway's `bindsym --release`, Hyprland's `bindr`) can do hold-to-talk:

```
bindsym Mod4+Mod1+space exec fazai ctl talk start
bindsym --release Mod4+Mod1+space exec fazai ctl talk stop
```

## Notes

`fazai ctl notes add Gmail "Sign as Ana"` saves a short instruction the agent follows when it works in that app or site. See [Notes for an app](./using.md#notes-for-an-app). Quote an app name that has spaces. Each form of the command prints the notes with the numbers `remove` takes.

## Routines

After a request you want to repeat, `fazai ctl routine save weekly report` saves it under that name, and `fazai ctl routine run weekly report` runs it again. See [Routines](./using.md#routines). Names need no quotes. `save` and `run` refuse while a request is in progress. To replace a routine, remove it first.

## Status

`fazai ctl status` prints the current state, the conversation, any approval waiting for an answer, the setup checks and the settings as JSON, for status bars and scripts.

## Doctor

`fazai doctor` reads your settings and checks the selected agent CLI. Claude Code is the default. Its doctor check is a login check and does not enforce a minimum version. Codex must be a stable 0.177.4 or newer with a ChatGPT login in its file credential store. OpenCode must be a stable 2.2.6 or newer with a provider account stored by `opencode auth login`. Codex runtime validates strict configuration and fails closed on unsupported options. The accessibility bus and browser extension are optional warnings. Doctor makes no model call.

## Yolo

`fazai ctl yolo on` turns approvals off completely: the agent's steps run without asking, shell commands included. `fazai ctl yolo off` goes back to the default (important steps), and `toggle` flips between the two. The command prints the resulting mode. Taking over still pauses and Esc still cancels; the setting is kept in `settings.json` like any other.

While it is on, the capsule stays on screen to remind you.

![The idle capsule with the words Yolo mode](./images/yolo.webp)
