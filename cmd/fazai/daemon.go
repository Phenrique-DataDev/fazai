package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/ipc"
)

// daemonOptions are the daemon's flags, shared by both parts.
type daemonOptions struct {
	Demo     bool
	Headless bool
}

// uiPart is the GTK face (daemon_ui.go). Run owns the main thread until ctx ends or the user quits.
type uiPart interface {
	Overlay() core.Overlay
	Show(what string) // "hud" or "window"
	Run(ctx context.Context, ctl core.Controller) error
}

// corePart is the brain (daemon_core.go).
type corePart interface {
	Controller() core.Controller
	// Register adds the core's own socket methods (tools for `fazai mcp`, …).
	Register(srv *ipc.Server)
	// Run runs background work (takeover watcher, health checks) until ctx ends.
	Run(ctx context.Context) error
	Close() error
}

type demoCore struct{ c *fake.Controller }

func (d demoCore) Controller() core.Controller   { return d.c }
func (d demoCore) Register(*ipc.Server)          {}
func (d demoCore) Run(ctx context.Context) error { <-ctx.Done(); return nil }
func (d demoCore) Close() error                  { return nil }

func runDaemon(args []string) (retErr error) {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	var opts daemonOptions
	fs.BoolVar(&opts.Demo, "demo", false, "scripted demo controller")
	fs.BoolVar(&opts.Headless, "headless", false, "no GTK UI")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkSession(opts, os.Getenv); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var ui uiPart
	if opts.Headless {
		ui = &headlessUI{}
	} else {
		ui = newUI(opts)
	}
	var c corePart
	if opts.Demo {
		c = demoCore{fake.New()}
	} else {
		var err error
		if c, err = newCore(ctx, ui.Overlay(), opts); err != nil {
			return err
		}
	}
	defer func() { retErr = errors.Join(retErr, c.Close()) }()

	srv := &ipc.Server{}
	registerCtl(srv, c.Controller(), ui)
	c.Register(srv)
	if err := srv.Listen(ipc.SocketPath()); err != nil {
		return err
	}
	go func() {
		if err := srv.Serve(ctx); err != nil {
			slog.Error("socket", "err", err)
		}
	}()
	startTrace(ctx, c.Controller())
	go func() {
		if err := c.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("core", "err", err)
		}
	}()
	return ui.Run(ctx, c.Controller())
}

// registerCtl exposes the Controller to `fazai ctl`.
func registerCtl(srv *ipc.Server, ctl core.Controller, ui uiPart) {
	simple := func(name string, fn func()) {
		srv.Handle(name, func(context.Context, json.RawMessage) (any, error) { fn(); return nil, nil })
	}
	srv.Handle("ctl.talk", func(_ context.Context, p json.RawMessage) (any, error) {
		var a struct{ Action string }
		_ = json.Unmarshal(p, &a)
		st := ctl.Status().State
		switch a.Action {
		case "", "toggle":
			if st == core.StateListening {
				ctl.StopListening()
			} else {
				ctl.Listen()
			}
		case "start":
			ctl.Listen()
		case "stop":
			ctl.StopListening()
		case "cancel":
			ctl.CancelListening()
		default:
			return nil, fmt.Errorf("talk: unknown action %q", a.Action)
		}
		return nil, nil
	})
	srv.Handle("ctl.ask", func(_ context.Context, p json.RawMessage) (any, error) {
		var a struct{ Text string }
		if err := json.Unmarshal(p, &a); err != nil || a.Text == "" {
			return nil, errors.New("ask: empty text")
		}
		ctl.Submit(a.Text)
		return nil, nil
	})
	simple("ctl.cancel", ctl.Cancel)
	simple("ctl.resume", ctl.Resume)
	simple("ctl.new", ctl.NewConversation)
	answer := func(allow bool) ipc.Handler {
		return func(context.Context, json.RawMessage) (any, error) {
			if p := ctl.Status().Pending; p != nil {
				ctl.Answer(p.ID, allow)
				return nil, nil
			}
			return nil, errors.New("nothing is waiting for approval")
		}
	}
	srv.Handle("ctl.approve", answer(true))
	srv.Handle("ctl.deny", answer(false))
	srv.Handle("ctl.show", func(_ context.Context, p json.RawMessage) (any, error) {
		var a struct{ What string }
		_ = json.Unmarshal(p, &a)
		if a.What == "" {
			a.What = "window"
		}
		ui.Show(a.What)
		return nil, nil
	})
	srv.Handle("ctl.status", func(context.Context, json.RawMessage) (any, error) {
		st := ctl.Status()
		return map[string]any{"state": st.State, "conversation": st.Conversation.ID, "turns": len(st.Conversation.Messages), "pending": st.Pending, "health": st.Health}, nil
	})
}

// headlessUI logs events instead of drawing them (tests, servers, --headless).
type headlessUI struct{}

func (*headlessUI) Overlay() core.Overlay { return core.NopOverlay{} }
func (*headlessUI) Show(string)           {}
func (*headlessUI) Run(ctx context.Context, ctl core.Controller) error {
	ch, stop := ctl.Subscribe()
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			if core.Droppable(ev.Kind) {
				continue
			}
			b, err := json.Marshal(ev)
			if err != nil {
				b, _ = json.Marshal(map[string]string{"Kind": "log_error", "Event": string(ev.Kind), "Error": err.Error()})
			}
			fmt.Fprintln(os.Stderr, string(b))
		}
	}
}
