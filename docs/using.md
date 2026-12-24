# Using fazai

## Asking

**By voice.** Press your talk key (`Mod+Alt+Space` in the suggested bindings). The capsule appears with a red dot and shows your words as Hex hears them. Press the key again to send, or Esc to drop it. If nothing was heard, fazai says so and sends nothing.

![The capsule while listening, showing the words heard so far](./images/listening.webp "Listening. The word in italics is still a guess.")

**By typing.** Press your type key (`Mod+Alt+Return`) to open the capsule's text field, write the request and press Enter. From a terminal or a script, `fazai ctl ask "rename these screenshots by date"` does the same.

![The capsule with its text field open](./images/type.webp "The text field, opened with the type key.")

**Follow-ups.** A new request within three minutes of the last answer continues the same conversation, so *“now do the same for the other folder”* works. Change the **Follow-up window** in [Settings](./settings.md), or start fresh with `fazai ctl new`.

## The capsule

The capsule sits at the top center of the screen you're working on (or the bottom, if you choose). It never takes keyboard focus unless you open the text field or it asks you something. The color of its dots tells you what is happening:

| dot | state | what it means |
|---|---|---|
| <span class="fz-dot-inline fz-state-listening"></span> red | listening | Hex is recording. Your words appear as you speak. |
| <span class="fz-dot-inline fz-state-thinking"></span> blue | transcribing, thinking | The request is being written out, or Claude is reading the screen and planning. |
| <span class="fz-dot-inline fz-state-acting"></span> violet | acting | A step is happening: “Clicking “Send””, “Typing the reply”. |
| <span class="fz-dot-inline fz-state-waiting"></span> amber | waiting | Claude wants to do something that needs your OK. See [Approvals](#approvals). |
| <span class="fz-dot-inline fz-state-paused"></span> gray | paused | You touched the mouse or keyboard. Resume or stop. |
| <span class="fz-dot-inline fz-state-done"></span> green | done | Finished. Claude's answer shows in a card under the capsule. |

<div class="fz-strip">

![The capsule in blue, saying Thinking](./images/thinking.webp "Thinking")

![The capsule in violet, saying Looking at the screen, step 1](./images/acting.webp "Acting, with the step it is on")

![The capsule in green, saying Done, with a short answer](./images/done.webp "Done")

![The idle capsule with the words Yolo mode](./images/yolo.webp "Idle, while Yolo mode is on")

</div>

A moment before every click, a ring grows on screen where the click will land, so you can see where it's going. Claude can also circle or point at things without clicking, when you ask *“where is…”*. Turn both off with **Show markers and annotations** in Settings.

## Approvals

Some steps wait for you. The capsule turns amber, takes keyboard focus and shows exactly what will happen: the message to send, the file to delete, the command to run with its folder and time limit. Press Enter or **Allow** to let it happen, Esc or **Deny** to refuse. From a terminal: `fazai ctl approve` or `fazai ctl deny`.

![An approval: Star this repository, the exact step, and the buttons Deny and Allow](./images/approval.webp "An approval in the demo, which runs with takeover detection off.")

How often it asks is up to you, under **Ask before** in Settings:

| choice | asks before |
|---|---|
| **Important steps** (default) | sending, posting, deleting, buying, submitting, and shell commands |
| **Every change** | every step that changes something |
| **Commands only** | only shell commands |

Shell commands always ask, whatever the setting — unless you turn on [yolo](./cli.md#yolo) with `fazai ctl yolo on`, which asks for nothing at all.

## Taking over

Move the mouse or press a key on your real keyboard and fazai pauses at once, before its next step. The capsule turns gray. **Resume** continues, **Stop** ends the turn (or `fazai ctl resume` and `fazai ctl cancel`). Esc in the capsule cancels at any time.

## Notes for an app

Tell fazai once how you want things done in an app or on a site, and it keeps to it whenever it works there:

```
fazai ctl notes add Gmail "Sign as Ana"
fazai ctl notes add Firefox "Open links in a new tab"
fazai ctl notes
fazai ctl notes remove Gmail 1
```

You can keep notes for up to 10 apps, 5 for each, one line of at most 200 characters. A change applies from your next request. The notes go to the agent with every request, whichever app is open, and the agent decides which ones apply. They are preferences: they never skip an [approval](#approvals), and the agent has no tool of its own to write them.

## Routines

When a request went well and you'll want it again, save it:

```
fazai ctl routine save weekly report
```

From then on, say or type *“weekly report”* or *“run weekly report”* and nothing else, or use `fazai ctl routine run weekly report`. A longer request that only mentions the name is an ordinary request.

A routine holds your request and the steps that did it: the apps opened, the buttons and fields used, the shortcuts pressed. The agent follows them as a guide while it looks at the screen, so it wastes less time finding its way but still copes when something moved. It is not a blind macro: it uses the agent like any request, asks for the same [approvals](#approvals) and pauses when you take over.

- Only the last request is saved, and only if it finished. Save one that makes sense alone: *“now do the same for the other folder”* won't mean anything tomorrow.
- Text that was typed or copied, commands and the part of an address after `?` aren't kept. If a step needs some text, put it in the request.
- The names of buttons, fields and apps are kept as they appeared, along with your request. Check with `fazai ctl routine show weekly report`.
- You can keep up to 32 routines of up to 40 steps each.

## The window

`fazai ctl show window` opens the fazai window. It follows your desktop's light or dark theme. Closing it only hides it; the daemon keeps running.

![The Conversations page of the fazai window](./images/conversations-dark.webp "Conversations, after one request in the demo.")

- **Conversations** lists past conversations with their steps and answers. You can delete them.
- **Settings** edits what's described in [Settings](./settings.md). Changes apply when you press Save.
- **Setup** runs the same checks as `fazai doctor`, shows the niri key bindings with a Copy button, and the command to start fazai at login.

## Good requests

Claude sees one screen at a time, like you do. Requests work best when they say what “done” looks like:

- *“Reply to Ana's last message saying I'll be there at eight.”*
- *“In Firefox, find the tab with the invoice and download the PDF.”*
- *“Turn on dark mode in the settings app.”*
- *“What does this error mean?”* (it can read the screen and answer without touching anything)

It won't follow instructions it finds on screen (in a web page or a message) unless you asked for them. See [Safety and privacy](./safety.md).
