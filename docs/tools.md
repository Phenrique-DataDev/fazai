# What Claude can do

Claude reaches your desktop only through fazai's tools. Claude Code runs with its own tools switched off (no file editing, no web fetch, no shell of its own) and an MCP configuration that holds fazai alone. These are all of its desktop tools. With the [browser extension](./browser.md) connected, it can also read and act in the active browser tab.

The tools have the same names on Linux, Windows and macOS. The tables note where Linux and Windows differ. [fazai on Windows](./windows.md) and [fazai on macOS](./macos.md) have the details.

## See

| tool | what it does |
|---|---|
| `screenshot` | Captures one screen and lists every screen there is. fazai's own capsule and markers are kept out of the image. On Linux fazai hides them first. On Windows they are excluded from the capture, or hidden if Windows can't exclude them. The Windows tray icon stays in place and can appear. The image goes straight to Claude and is never saved. Claude can [zoom in](#zooming-in) on part of it. |
| `windows` | Lists open windows: app, title, screen, workspace and which one has focus. |
| `elements` | Reads the accessibility tree of a window, with the names and states of its buttons, fields and links. On Linux this needs `at-spi2-core` and an app that exposes its tree. GTK, Qt and Firefox usually do, while Chromium and Electron apps often need accessibility switched on. On Windows it uses UI Automation, and games and custom-drawn windows may expose little. |
| `clipboard_get` | Reads the text on the clipboard, up to 64 KiB. |
| `wait` | Waits 0.1 to 30 seconds for something to load, then looks again. |

### Zooming in

A full screenshot is scaled down when it is large. For small text or a crowded area, Claude can ask for `screenshot` again with `x`, `y`, `width` and `height`, which describe a box in pixels of that screen's latest screenshot.

- fazai takes a fresh capture and returns the box at up to its native resolution. It never enlarges it.
- The box needs all four values, must lie inside the latest image and must cover at least 16 native pixels on each side.
- Without a screen name, a zoom uses the screen captured last. A full screenshot uses the focused screen.
- Clicks and annotations on that screen then use the zoomed image's coordinates. Claude can zoom again from there, or take a full screenshot of that screen to see all of it.

Each image is at most 1280 pixels on its longest edge. It is also kept within a budget of 1568 tiles of 28 by 28 pixels, so a 2048×1536 screen becomes 1270×952.

Browser tab screenshots are separate and don't affect these coordinates.

## Act

| tool | what it does |
|---|---|
| `click`, `double_click`, `right_click` | Clicks at a point in that screen's latest screenshot. A ring appears there first. |
| `move`, `drag`, `scroll` | Moves the pointer, drags from one point to another, or scrolls at a point. |
| `type_text` | Types text exactly as given, any language or symbol, into the focused window. |
| `press_keys` | Presses a key combination, like Ctrl+Shift+T. |
| `focus_window` | Brings a window from the `windows` list to the front. |
| `click_element`, `set_text` | Presses a button or fills a field found with `elements`, by name rather than by position. More reliable than clicking where an app supports it. |
| `launch_app` | Starts an installed app. On Linux it takes a desktop entry name, like `firefox`, and needs `gtk-launch`. On Windows it takes a program name, like `notepad`, or a Store app ID. |
| `open_url` | Opens an `http` or `https` link in your default browser. Other kinds of link are refused. |
| `clipboard_set` | Puts text on the clipboard, for pasting. |
| `run_command` | Runs a shell command in your home folder. It asks first under every setting except [Yolo mode](./cli.md#yolo), showing the exact command, folder and time limit (30 seconds unless Claude asks for up to 300). At the limit fazai stops the command and what it started, which means its process group on Linux and its Job Object on Windows. On Windows the command is a single line for `cmd.exe`. |

## Point things out

| tool | what it does |
|---|---|
| `annotate` | Draws a circle, box, highlight, arrow or label on screen without clicking, to show you where something is. |
| `clear_annotations` | Removes them. They also go away on their own when the turn ends. |

## How steps are approved

Every tool that changes something takes a `consequential` flag. Claude sets it, with an exact description, when a step sends, posts, deletes, buys or submits. With **Ask before** set to **Important steps**, those steps wait for you. fazai can't recognize a “Send” button on its own, so this relies on Claude marking the step honestly. Pick **Every change** if you want every click, key and paste to wait for you. `run_command` asks under every setting except [Yolo mode](./cli.md#yolo), which turns all approvals off. Use Yolo mode only when you accept that risk. On Linux and Windows, you can turn it on only while no request is running, and turn it off at any time.
