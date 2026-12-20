# What Claude can do

Claude reaches your desktop only through fazai's tools. Claude Code runs with its own tools switched off (no file editing, no web fetch, no shell of its own) and an MCP configuration that holds fazai alone. These are all of them.

## See

| tool | what it does |
|---|---|
| `screenshot` | Captures one screen and lists every screen there is. fazai hides its own capsule and markers first, so Claude sees your desktop as you left it. The image goes straight to Claude and is never saved. Given a box from the last screenshot, it zooms: that area comes back at up to full resolution, for small text and small targets. |
| `windows` | Lists open windows: app, title, screen, workspace and which one has focus. |
| `elements` | Reads the accessibility tree of a window: buttons, fields and links with their names and states. Needs `at-spi2-core` and an app that exposes it: GTK, Qt and Firefox usually do; Chromium and Electron apps often need accessibility switched on. |
| `clipboard_get` | Reads the text on the clipboard, up to 64 KiB. |
| `wait` | Waits 0.1 to 30 seconds for something to load, then looks again. |

## Act

| tool | what it does |
|---|---|
| `click`, `double_click`, `right_click` | Clicks at a point in the last screenshot. A ring appears there first. |
| `move`, `drag`, `scroll` | Moves the pointer, drags from one point to another, or scrolls at a point. |
| `type_text` | Types text exactly as given, any language or symbol, into the focused window. |
| `press_keys` | Presses a key combination, like Ctrl+Shift+T. |
| `focus_window` | Brings a window from the `windows` list to the front. |
| `click_element`, `set_text` | Presses a button or fills a field found with `elements`, by name rather than by position. More reliable than clicking where an app supports it. |
| `launch_app` | Starts an installed app by its desktop entry name, like `firefox`. Needs `gtk-launch`. |
| `open_url` | Opens an `http` or `https` link in your default browser. Other kinds of link are refused. |
| `clipboard_set` | Puts text on the clipboard, for pasting. |
| `run_command` | Runs a shell command in your home folder. **Always** asks first, showing the exact command, folder and time limit (30 seconds unless Claude asks for up to 300). The command and everything it started in its process group are stopped at the limit. |

## Point things out

| tool | what it does |
|---|---|
| `annotate` | Draws a circle, box, highlight, arrow or label on screen without clicking, to show you where something is. |
| `clear_annotations` | Removes them. They also go away on their own when the turn ends. |

## How steps are approved

Every tool that changes something takes a `consequential` flag. Claude sets it, with an exact description, when a step sends, posts, deletes, buys or submits. With **Ask before: Important steps**, those steps wait for you. fazai can't recognize a “Send” button on its own, so this relies on Claude marking the step honestly; pick **Every change** if you want every click, key and paste to wait for you. `run_command` asks under every setting.
