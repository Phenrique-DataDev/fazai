# Settings

Change settings on the Settings page of the fazai window (`fazai ctl show window`). Edits are a draft until you press **Save**; then they apply at once, including the capsule's position. **Discard changes** goes back to what was saved.

![The Settings page, with agent, model and effort](./images/settings-dark.webp "The top of the Settings page. Approvals, dictation and screen settings are below.")

![The Approvals settings: ask before, and require takeover detection](./images/approvals-dark.webp "When fazai asks, and whether it needs to notice you taking over.")

## What you can set

| setting | default | what it does |
|---|---|---|
| **Agent** | Claude Code | Which agent CLI does the work: Claude Code, Codex or OpenCode. Empty or `claude` means Claude Code. |
| **Model** | The default model | A model name for the selected agent. Empty uses the default described in [Agent, model and effort](#agent-model-and-effort). OpenCode model names are `provider/model`. An explicit effort variant can be written `provider/model#variant`. |
| **Effort** | Default | How long the agent thinks before acting: Low, Medium, High, X-high or Max. Empty uses the CLI default. |
| **Ask before** | Important steps | When to stop for your OK. See [Approvals](./using.md#approvals). Commands always ask, unless yolo is on (`fazai ctl yolo on`). |
| **Require takeover detection** | on | Act only while fazai can tell when you touch the mouse or keyboard. Turn off only if you can't join the `input` group. On macOS it is always on. |
| **Language hint** | Hex's setting | Passed to Hex for dictation, like `pt-BR`. |
| **Follow-up window** | 3m | Requests within this time continue the same conversation. Write it like `3m` or `90s`; `0s` makes every request a new conversation. |
| **Show markers and annotations** | on | The ring before each click, and the circles, arrows and labels the agent draws to point things out. |
| **HUD position** | Top | The edge of the screen the capsule appears on. |

## Agent, model and effort

Claude Code is the default agent. Codex uses a ChatGPT login stored in Codex's file credential store. OpenCode uses a provider account stored by `opencode auth login`. [Get started](./get-started.md#_2-log-in-to-your-agent) has the exact login and version requirements.

Model names belong to one agent. Switching the agent in the window clears the saved model instead of carrying a name from one CLI into another.

### Which models are listed

The model list contains only entries for which fazai has positive evidence of image input. fazai works from screenshots, so unknown capabilities are left out rather than guessed.

- **Claude Code** has no model-listing command. The list is its documented portable aliases: `opus`, `sonnet`, `haiku` and `fable`. None is marked as the default because the CLI doesn't report one.
- **Codex** entries come from the catalog bundled with the installed CLI, filtered to visible entries whose input modalities include images. That catalog is picker evidence, not proof that your account can use the model. When a session starts, fazai checks Codex's live provider catalog and accepts the effective model only when that catalog shows image input. If a requested model isn't usable there and the live catalog positively identifies one image-capable default, that default is used before the first paid turn and the capsule says so. Without such a default, startup fails.
- **OpenCode** entries are the installation's `provider/model` list intersected with fresh [models.dev](https://models.dev/) metadata. An entry is included only when that metadata positively says the model accepts images. The first entry is marked Default. An explicit `provider/model` is checked against this catalog when a session starts. For `provider/model#variant`, the `provider/model` base is checked. If the catalog loads successfully but omits that model, fazai may try one other listed model before any action. If no listed model is available, startup ends with a clear error.

A missing model is not proof that the model is invalid or that your account lacks it. For OpenCode it means only that image input isn't positively verified. A listed model is positive evidence of image input, not a guarantee of vision support or account access. Prefer a listed model, or leave **Model** empty to use the model marked Default (for OpenCode, the first listed vision model, so fazai never runs a model that can't see the screen).

OpenCode's list needs the network request for models.dev metadata. If you are offline, the request times out or the metadata is missing, too large or malformed, the list fails with “image-capable models cannot be verified” instead of guessing. Because startup uses the same positive evidence, that failure also stops an OpenCode session from starting. It is not proof that your account or the model itself is down. It means image input could not be verified.

### Empty models and stale choices

Leave **Model** empty unless you know you want another one. For Claude Code and Codex, empty means the CLI's own default, subject to the vision checks above. For OpenCode, empty means the first entry marked Default in the positive-image catalog, chosen by fazai rather than OpenCode's unverified CLI default.

A saved model can go stale after an update, an account change or an edit to `settings.json`. For Claude Code and Codex, absence from a picker catalog is not proof of that. OpenCode checks the explicit base before any `#variant` against its positive catalog. A catalog or metadata error stops startup before any action.

Only when the backend positively verifies before the turn acts that the requested model isn't available does fazai substitute another model and show a notice. Claude Code and Codex use the CLI default, as in `The model "old-model" isn't available; using Claude's default model`. OpenCode tries one other listed `provider/model` base instead of its CLI default. If no listed model with positive image evidence remains, the turn fails with a clear error. Ambiguous startup, network or provider failures are reported as errors rather than silently retried on another model.

### Effort

The valid values are Low, Medium, High, X-high and Max (`low`, `medium`, `high`, `xhigh` and `max` in `settings.json`). Empty is the CLI default. Claude Code receives the selected value as its `--effort` flag. Codex and OpenCode apply it only when the live selected model advertises exactly that level. For OpenCode, when the live model advertises the variant after `#` in an explicit `provider/model#variant`, that variant takes precedence over the separate **Effort** setting. An unsupported variant is ignored, so a supported effort can still apply. An unsupported effort itself is never replaced with another level.

## Where things are kept

| what | where |
|---|---|
| settings | `~/.config/fazai/settings.json` (or `$XDG_CONFIG_HOME/fazai`) |
| notes by app | `~/.config/fazai/app-notes.json` |
| routines | `~/.local/state/fazai/routines.json` |
| conversation history | `~/.local/state/fazai/history/` (or `$XDG_STATE_HOME/fazai`), one JSON file per conversation |
| daemon socket | `$XDG_RUNTIME_DIR/fazai/fazai.sock` |

These are the Linux paths. [Windows](./windows.md#settings-and-data) and [macOS](./macos.md#settings-and-data) have their own.

History holds your requests, the agent's answers and a one-line summary of each step. It never holds screenshots or audio. Delete conversations from the Conversations page, or remove the folder.

`settings.json` is written by the window; you rarely need to edit it. If you do, stop the daemon first. Fields you leave out keep their defaults, and if fazai can't read the file it reports the problem and runs with the defaults. The field names are `agent` (`claude`, `codex` or `opencode`, with empty meaning `claude`), `model`, `effort`, `approvals` (`consequential`, `everything`, `nothing` or `yolo`), `need_takeover`, `language`, `continue_within` (in nanoseconds), `show_overlay` and `hud_edge` (`top` or `bottom`).

## Environment

| variable | effect |
|---|---|
| `FAZAI_SOCKET` | Use another socket path for the daemon and `fazai ctl`. Handy for a second, test instance. |
| `FAZAI_DEBUG=1` | Let GTK and GLib messages below warning level through to the log. |
| `G_MESSAGES_DEBUG=all` | Also needed for debug lines from GLib's named domains. |

For the systemd unit, add them with `systemctl --user edit fazai`:

```ini
[Service]
Environment=FAZAI_DEBUG=1
Environment=G_MESSAGES_DEBUG=all
```

and read the log with `journalctl --user -u fazai -f`.
