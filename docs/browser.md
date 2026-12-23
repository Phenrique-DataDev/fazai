# Browser extension

The fazai browser extension lets your selected agent (Claude Code, Codex or OpenCode) see and act in the active tab of a Chromium-based browser (Chrome, Chromium, Helium or Brave). Instead of reading a page from screenshots, it gets a tree of elements with stable refs and acts on them directly, which is faster and more reliable on long pages. This page is also published at https://nathabonfim59.github.io/fazai/browser.

Without the extension, or while it is not connected, the browser tools answer “Browser extension is not connected” and fazai works in the page with the desktop tools as usual.

## What you need

- A Chromium-based browser on Linux or macOS: Chrome, Chromium, Helium or Brave. [fazai on Windows](./windows.md#browser-extension) lists the browsers there.
- fazai installed, with the `fazai` daemon available.
- The extension files, either from the installed package at `/usr/share/fazai/extension`, from the [macOS app](./macos.md#browser-extension) or from `extension/` in a source checkout.

The runtime files are exactly `manifest.json`, `worker.js`, `worker-transport.js`, `commands.js`, `snapshot.js` and `content.js`. There is no build step.

## Install

### 1. Register the native host

```bash
fazai browser install
```

This writes per-user files under your config directory. It needs no root, does not edit browser profiles, and does not start a browser or the daemon. To install for one browser, pass `--browser`; the default is all of them:

```bash
fazai browser install --browser helium
```

The command prints each manifest path it wrote, including paths written before a later browser fails. On Linux the paths use `~/.config`; when `$XDG_CONFIG_HOME` is set, that directory is used instead.

| browser | `--browser` | host manifest |
|---|---|---|
| Chrome | `chrome` | `~/.config/google-chrome/NativeMessagingHosts/com.fazai.browser.json` |
| Chromium | `chromium` | `~/.config/chromium/NativeMessagingHosts/com.fazai.browser.json` |
| Helium | `helium` | `~/.config/net.imput.helium/NativeMessagingHosts/com.fazai.browser.json` |
| Brave | `brave` | `~/.config/BraveSoftware/Brave-Browser/NativeMessagingHosts/com.fazai.browser.json` |

On macOS they are in `~/Library/Application Support`, whatever `$XDG_CONFIG_HOME` says.

| browser | `--browser` | host manifest in `~/Library/Application Support` |
|---|---|---|
| Chrome | `chrome` | `Google/Chrome/NativeMessagingHosts/com.fazai.browser.json` |
| Chromium | `chromium` | `Chromium/NativeMessagingHosts/com.fazai.browser.json` |
| Helium | `helium` | `net.imput.helium/NativeMessagingHosts/com.fazai.browser.json` |
| Brave | `brave` | `Google/Chrome/NativeMessagingHosts/com.fazai.browser.json`, since Brave looks in Chrome's folder |

These macOS locations come from the browsers' documentation and source, and haven't been tried with each browser yet.

It also writes the wrapper `~/.config/fazai/browser-host`, or `~/Library/Application Support/fazai/browser-host` on macOS. The manifests point to that wrapper, which runs the resolved absolute path of the `fazai` binary with `browser-host` and forwards the browser's arguments. Re-running the command is safe: it replaces the files atomically. If you move or reinstall `fazai`, run `fazai browser install` again so the wrapper points at the new path.

If you start Chrome or Chromium with a custom `--user-data-dir`, it may look for native messaging hosts under that profile directory instead of the per-user config directory above. In that case, copy the installed `com.fazai.browser.json` manifest into `<user-data-dir>/NativeMessagingHosts/` and keep its `path` pointing at the installed absolute wrapper path. fazai never edits a browser profile; copy the manifest yourself.

Each host manifest uses the name `com.fazai.browser`, type `stdio`, the wrapper path, and the extension origin `chrome-extension://ffjknmdagadmjdipnkiijkgplmoianch/`. That ID comes from the public `key` in `manifest.json`, so an unpacked extension keeps the same ID wherever its folder is loaded from. You do not run `fazai browser-host` yourself; the browser starts it through the wrapper.

### 2. Load the extension

Load the extension folder as an unpacked extension:

- installed package: `/usr/share/fazai/extension`
- macOS app: a copy of `Fazai.app/Contents/Resources/extension`, as shown in [fazai on macOS](./macos.md#browser-extension)
- source checkout: `extension/` inside the repository

Test files (`*.test.js`) sit next to the runtime files in a checkout, are ignored by the browser and are not installed by the package.

Open the extensions page (`chrome://extensions` in Chrome, Chromium and Helium; `brave://extensions` in Brave), turn on **Developer mode**, press **Load unpacked** and choose the folder above. Select the folder itself, not a file or its parent.

`http` or `https` tabs that were already open before the extension was loaded do not have to be reloaded. When a read-only page request (a snapshot, text read or selector wait) finds no content-script receiver, the extension injects its own `snapshot.js` followed by `content.js` into the top frame and retries that read-only request once. For a click, fill, select, key press or scroll, the extension does not inject scripts or retry after a missing receiver; the error asks for a fresh snapshot. Take that snapshot and use its new refs before trying the effect again.

### 3. Start and check the connection

Start fazai (`fazai` or `systemctl --user start fazai`, or the app on macOS) and browse normally. The extension's service worker starts the native host, which connects to the running daemon over its local socket (`$XDG_RUNTIME_DIR/fazai/fazai.sock`, `~/Library/Application Support/fazai/run/fazai.sock` on macOS, or `FAZAI_SOCKET`). Neither the daemon nor the extension installer starts a browser.

The daemon reports the connection in its optional setup health: `fazai ctl status` shows it in `health.Browser` in its JSON output (and the Setup page shows the same checks). It is empty while an extension is connected and otherwise gives the reason, such as `Browser extension is not connected`. The check never starts a browser. When you ask fazai something in a web page, its prompt reflects whether the extension is connected; disconnected browser calls fail immediately without doing anything.

Only one browser profile is connected at a time: the first healthy connection wins. If another browser or profile also has the extension, it waits and retries with a capped backoff until the current one disconnects; commands and tab lists apply only to the connected profile.

## Reconnect

The extension reconnects by itself:

- If the browser is open before the daemon starts, the extension keeps retrying with a capped delay and connects once the daemon answers.
- If the daemon restarts or the connection drops mid-conversation, the tools report that the extension is not connected and fazai falls back to desktop tools for that turn. When the extension reconnects, the browser tools work again in the same conversation.
- If you reload the extension or load an updated copy, it reconnects; open `http` and `https` tabs still do not require a mandatory reload.
- To switch which profile is connected, close the connected browser or disable the extension there; a waiting profile connects after the old session ends.

Commands are not retried across a lost connection: a cancelled or disconnected action is never sent twice. Once a changing action has been delivered, cancellation, a deadline or a lost connection can leave its effect unknown. If it cannot be confirmed, the tools report the distinct failure “Browser action outcome unknown”; check the current browser or page state before retrying.

## Permissions and limits

The extension requests:

- `tabs` and `nativeMessaging` to list and control tabs and talk to the native host.
- `scripting` to inject the extension's own `snapshot.js` followed by `content.js` on demand when an existing `http` or `https` page has no content-script receiver.
- `<all_urls>` host permission. Chrome only allows `captureVisibleTab` (the tab screenshot used by `browser_screenshot`) with `<all_urls>` or a user gesture's `activeTab`; fazai takes screenshots on its own, so it needs `<all_urls>`. The host permission also covers the extension's own content scripts.
- Content scripts (`snapshot.js`, then `content.js`) declared for `http://*/*` and `https://*/*` only, in the top frame (`all_frames: false`) and isolated from the page's own scripts. On-demand injection uses those same two files, in the same order and top frame only.

A tab screenshot shows whatever is visible in the active tab, just as you see it; the extension does not read password field values, cookies, site storage APIs, history or private browser internals.

`browser_tabs` lists only tabs in normal browser windows whose current URL is `http` or `https`. Each listed URL omits the query string, fragment and embedded credentials. `browser_activate`, `browser_close` and `browser_navigate` refuse a target tab whose current (source) URL is not `http` or `https`; `browser_navigate` also requires an `http` or `https` destination. `browser_open` accepts either an `http` or an `https` URL. Browser-internal pages such as the new tab page therefore do not appear in the tab inventory and cannot be activated, closed or navigated through these tools.

Page content operations (snapshots, text, clicks, filling, selecting, key presses, scrolling, selector waits and screenshots) run only on ordinary `http` and `https` top-frame pages; privileged and browser-internal pages (such as `chrome://`, extension pages, `view-source:` and local file URLs) are refused. There is no arbitrary script execution or network fetching, and no page-supplied code is evaluated. The native host only accepts the exact extension origin `chrome-extension://ffjknmdagadmjdipnkiijkgplmoianch/` and forwards protocol messages between the daemon and the extension.

For anchor (`<a>`) and area (`<area>`) elements, a snapshot adds `href="<url>"` with the element's effective href: the full resolved URL after applying the document base URL, including any query or fragment. Hrefs over 240 code points are truncated with “…”, and a `download` attribute is marked as `[download]`. For an anchor or area with an `href` attribute, `browser_click` and `browser_press` refuse it when its effective href is not `http` or `https` or when it has a `download` attribute. The same refusal applies to a focusable descendant inside an anchor whose effective href is not `http` or `https` or that has a `download` attribute.

Page limits to know:

- Only the top frame's ordinary light DOM is supported. Content inside any iframe (same-origin or cross-origin) or inside shadow DOM is not supported; use desktop tools for those.
- Keyboard actions dispatch synthetic events. Control keys are supported, and Enter and Space trigger their native behavior on applicable controls. Tab and printable-character editing defaults are not emulated: use `browser_fill` for text, and fall back to desktop input for browser shortcuts, Tab focus changes or sites that require trusted user events.
- A snapshot's refs are valid only for that snapshot of that document. After navigation or page changes, take a new snapshot; stale, detached or invisible refs are rejected rather than re-found by text or selector.
- `browser_screenshot` captures the active tab, not a monitor, and its image has no desktop coordinates. Images are passed to the model in memory and never written to disk; history stores text and step summaries only, and audio is never saved. See [Safety and privacy](./safety.md).
- Approvals, takeover pause and Esc work as for desktop actions. Changing actions such as clicking, typing, selecting, pressing keys, scrolling, navigating, opening and closing tabs carry the same consequential metadata and follow your [Approvals](./using.md#approvals) setting. `run_command` always asks except with yolo on, which skips approval prompts for every action, including `run_command`; Esc and physical takeover still apply. See [What Claude can do](./tools.md).

## Uninstall

There is no uninstall command; the installer only writes files you own.

1. Remove the extension from the browser's extensions page, or delete the unpacked folder if you no longer want it.
2. Delete the host manifests it installed and the wrapper. With the default `~/.config`:

```bash
rm -f ~/.config/google-chrome/NativeMessagingHosts/com.fazai.browser.json \
      ~/.config/chromium/NativeMessagingHosts/com.fazai.browser.json \
      ~/.config/net.imput.helium/NativeMessagingHosts/com.fazai.browser.json \
      ~/.config/BraveSoftware/Brave-Browser/NativeMessagingHosts/com.fazai.browser.json \
      ~/.config/fazai/browser-host
```

On macOS:

```bash
cd ~/Library/"Application Support" &&
rm -f Google/Chrome/NativeMessagingHosts/com.fazai.browser.json \
      Chromium/NativeMessagingHosts/com.fazai.browser.json \
      net.imput.helium/NativeMessagingHosts/com.fazai.browser.json \
      fazai/browser-host
```

On Linux, when `$XDG_CONFIG_HOME` is set, use that directory instead of `~/.config`. If you installed for one browser only, remove only its manifest. Remove only `browser-host` from the `fazai` folder, which also holds `settings.json`. Empty `NativeMessagingHosts` folders can be left or removed.
