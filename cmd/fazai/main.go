// fazai is a voice computer-use assistant for Wayland: say what you want (dictated with Hex),
// Claude (your own Claude Code subscription) sees the screen and does it.
//
//	fazai                 run the daemon (HUD, overlay, agent); same as `fazai daemon`
//	fazai ctl <cmd>       control the running daemon (for compositor keybinds)
//	fazai mcp             MCP stdio server that Claude Code talks to (started by fazai itself)
//	fazai doctor          check the setup
//	fazai version
package main

import (
	"fmt"
	"os"
	"runtime"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func init() {
	// GTK must run on the process's main thread.
	runtime.LockOSThread()
}

func main() {
	cmd, args := splitCommand(os.Args[1:])
	var err error
	switch cmd {
	case "daemon":
		err = runDaemon(args)
	case "ctl":
		err = runCtl(args)
	case "mcp":
		err = runMCP(args)
	case "doctor":
		err = runDoctor(args)
	case "browser":
		err = runBrowser(args)
	case "browser-host":
		err = runBrowserHost(args)
	case "version", "--version":
		fmt.Println("fazai", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fazai:", err)
		os.Exit(1)
	}
}

// splitCommand picks the subcommand and its arguments: the first argument unless it is a flag,
// else the daemon. A browser launch on Windows (the extension origin first) is browser-host, with
// the origin kept in its arguments for the host to check.
func splitCommand(args []string) (string, []string) {
	switch {
	case isBrowserHostLaunch(args):
		return "browser-host", args
	case len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-':
		return args[0], args[1:]
	}
	return "daemon", args
}

const usage = `usage: fazai [command]

` + platformDaemonUsage + `  ctl talk          start listening, or stop and send if listening (bind to a key)
  ctl talk start|stop|cancel
  ctl ask <text>    send a typed request
  ctl cancel        stop the current turn
  ctl approve|deny  answer the pending approval
  ctl new           start a new conversation
  ctl show [hud|window]
  ctl yolo on|off|toggle  toggle approvals between yolo (ask for nothing) and the default
  ctl notes         list your notes by app
  ctl notes add <app> <text> | remove <app> [number]
  ctl routine       list your saved routines
  ctl routine save|run|show|remove <name>
  ctl status        print the current state as JSON
  mcp               MCP stdio server for the selected agent (fazai starts it)
` + platformCommandsUsage + `  version
`
