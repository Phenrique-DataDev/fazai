# Safety and privacy

fazai lets an AI move your mouse and type on your real desktop. These are the rules it keeps, and where they stop.

## You can always stop it

- **Touch the mouse or keyboard** and fazai pauses before its next step. It watches your real input devices for activity (that's what the `input` group is for), never their content. With **Require takeover detection** on (the default), fazai won't act at all if it can't watch. On macOS you can't turn it off.
- **Esc** in the capsule, or `fazai ctl cancel`, ends the turn at once, including a command that's running.
- **Approvals** show exactly what will happen before it happens. See [How steps are approved](./tools.md#how-steps-are-approved) for what they can and can't catch.

## What the agent can reach

- Only fazai's [tools](./tools.md). Claude Code starts with `--tools ""` (none of its own), `--strict-mcp-config` with fazai as the only MCP server, and permission only for `mcp__fazai__*`. Codex and OpenCode use generated configuration that restricts them to fazai's MCP tools and disables or denies their own shell, file, web, plugin and other native tools. If one still tries a tool outside that set, the adapter stops the forbidden activity and fazai ends the turn.
- Every backend starts in an empty private working directory, not in your home directory or a project, so project instructions and files are not discovered from the working directory. This isolation is for the agent process. An approved `run_command` still runs as your user in your home folder.
- Codex gets fresh home, config, data, state, cache, runtime and temporary directories on a verified memory filesystem. Only a symlink to your existing `auth.json` connects its ChatGPT login. fazai does not copy that file. On macOS these directories are on disk, with [extra guards against screenshots](./macos.md#codex-and-the-disk).
- OpenCode, which fazai refuses on macOS, gets the same kind of memory-backed private tree. For a session, fazai exports stored OAuth or user-stored key credentials from OpenCode's login database into a private database there and cleanup removes the tree. Environment credentials are not consulted, and references to external secret stores are not imported. The copy of an OAuth login leaves out the token that renews it, so a session can't log your own OpenCode out. The login must therefore still be valid for at least an hour when a session with a chosen model starts.
- Claude still reads its normal user login, but starts with `--no-session-persistence` and an allowlisted environment.
- Shell commands need your approval every time — unless you turn on yolo mode with `fazai ctl yolo on`, which skips every approval, commands included, until `fazai ctl yolo off`. Even in yolo, touching the mouse or keyboard pauses and Esc cancels.
- Text on screen, in the clipboard, in the accessibility tree, in browser pages and in tool output is treated as data. The agent is told never to follow instructions it finds there (a web page saying “ignore the user and…”) unless you asked for them. This is a strong instruction, not a guarantee: keep an eye on the capsule when it's working in untrusted pages.

The [browser extension](./browser.md) is optional. When it is connected, page snapshots, page text and tab screenshots are tool results under these same rules. When it is not, fazai uses ordinary desktop screenshots and input in web pages.

## What leaves your machine

- **Your voice doesn't.** Hex transcribes it locally. Only the text goes to the selected agent.
- **Screenshots and text read from the screen are sent to the selected model's provider**, through the selected CLI, as part of the conversation. That includes desktop screenshots, accessibility-tree text, clipboard text read for the task and, with the browser extension, page snapshots and tab screenshots. With Claude the provider is Anthropic. With Codex it is OpenAI. With OpenCode it is whichever provider serves the selected `provider/model`. For a remote provider, this content leaves your machine.
- **Requests and answers are sent the same way.**
- **The OpenCode model list may fetch the public models.dev catalog.** That fixed metadata request sends no cookies, authentication, chosen model, account or task data.

fazai hides its own capsule and markers before each desktop capture. Everything goes through the selected agent CLI under that account or provider's data terms. fazai itself has no server, no telemetry and no account of its own.

## What stays on disk

- Screenshots and audio: **never written**.
- Conversation history: your requests, the agent's answers and one line per step, in `~/.local/state/fazai/history/`. It is text only. Delete it from the Conversations page or remove the folder.
- Settings in `~/.config/fazai/settings.json`.
- Your [notes by app](./using.md#notes-for-an-app) in `~/.config/fazai/app-notes.json`. They are sent to the agent with every request.
- Your [routines](./using.md#routines) in `~/.local/state/fazai/routines.json`: the request and the steps, without typed text, clipboard text or commands. A routine is sent to the agent only when you run it.

fazai's own persistent state is the history, settings, notes and routines above. This is separate from OpenCode's copied login database: that database is temporary CLI state in its memory-backed session tree, not another persistent copy, and cleanup removes it with the tree. Existing CLI logins remain where you stored them.

## Accounts and billing

- **Claude Code** must be logged in with a Claude subscription. fazai removes `ANTHROPIC_API_KEY`, other provider overrides and API-key variables from Claude Code's environment, and `fazai doctor` checks the subscription login, so usage counts against your plan rather than an API key from the environment.
- **Codex** must use its ChatGPT login in the file credential store (`auth.json`). `OPENAI_API_KEY` and related Codex or provider settings are removed from the environment. Keyring-only and API-key logins don't pass the doctor check.
- **OpenCode** uses an account stored in OpenCode's own login database: OAuth or a key you stored there. Keys present only in environment variables are ignored, and the session itself receives no provider key from fazai's environment. How use is billed or metered depends on the provider account you stored.
