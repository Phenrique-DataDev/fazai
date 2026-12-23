---
layout: home
title: fazai
hero:
  name: fazai
  gloss: faz aí, “go on, do it”
  text: |-
    Say what you want.
    fazai does it on your desktop.
  tagline: Press a key and speak. Your coding agent looks at the screen, then clicks and types for you.
install:
  - name: With your agent
    prompt: true
    note: Paste it into Claude Code, Codex or OpenCode. It asks before anything that needs sudo.
    link: { text: Read what it will do, link: /agent-install }
  - name: Arch Linux
    command: |-
      git clone https://github.com/nathabonfim59/fazai
      cd fazai/packaging && makepkg -si
    note: Builds the latest main.
    link: { text: Or download a package, link: https://github.com/nathabonfim59/fazai/releases }
  - name: Other Linux
    command: |-
      git clone https://github.com/nathabonfim59/fazai
      cd fazai && make build
    note: Needs Go 1.27, GTK 4 and gtk4-layer-shell.
    link: { text: Full steps, link: /get-started }
  - name: Windows
    download: { text: Download the .exe from Releases, link: https://github.com/nathabonfim59/fazai/releases }
    note: Early preview. You bind the talk key yourself.
    link: { text: Windows guide, link: /windows }
  - name: macOS
    command: |-
      git clone https://github.com/nathabonfim59/fazai
      cd fazai && scripts/macos/build.sh
    note: Beta. Voice needs Apple silicon and macOS 15.
    link: { text: macOS guide, link: /macos }
steps:
  - title: Listens
    state: listening
    scenes: [0, 1]
    details: Hex turns your voice into text on your machine. You can type instead.
  - title: Looks
    state: thinking
    scenes: [2]
    details: The agent reads the screen, and finds buttons by name where apps allow it.
  - title: Acts
    state: acting
    scenes: [3, 4]
    details: Real clicks and keys. A ring shows where each click will land.
  - title: Asks
    state: waiting
    scenes: [5]
    details: Sending, buying, deleting and shell commands wait for your OK.
  - title: Finishes
    state: done
    scenes: [6]
    details: You get a short answer. Ask a follow-up and it keeps the context.
control:
  title: Touch your mouse and it stops.
  text: fazai watches for your real mouse and keyboard. The moment you use either one, it pauses. Resume when you’re ready, or press Esc to cancel.
  link: { text: Safety and privacy, link: /safety }
  facts:
    - title: Your voice stays on your machine
      details: Only the transcribed text goes to the agent.
    - title: Screenshots go to your agent’s provider
      details: That’s Anthropic, OpenAI or the provider you chose. fazai has no server and no telemetry.
    - title: No screenshots or audio on disk
      details: History keeps text only, and you can delete it.
examples:
  title: Things to ask
  items:
    - Reply to Ana’s last message saying I’ll be there at eight.
    - Find the tab with the invoice and download the PDF.
    - Turn on dark mode in the settings app.
    - What does this error mean?
  link: { text: Everything the agent can do, link: /tools }
start:
  title: From install to first request
  text: About ten minutes on Linux.
  link: { text: Follow the full guide, link: /get-started }
  needs:
    - title: Desktop
      details: niri first. sway, Hyprland, river and other wlroots compositors work too. GNOME and KDE don’t yet.
    - title: Dictation
      details: Hex, which runs locally. fazai starts it for you.
    - title: Agent
      details: Claude Code on your Claude subscription by default, or Codex or OpenCode with your own login.
  steps:
    - title: Log in to your agent
      command: claude auth login
    - title: Let fazai notice when you take over, then log out and back in
      command: sudo usermod -aG input "$USER"
    - title: Start it, or run bin/fazai if you built with make
      command: systemctl --user enable --now fazai
    - title: Check the setup
      command: fazai doctor
    - title: Bind this to a key, then press it and speak
      command: fazai ctl talk
---
