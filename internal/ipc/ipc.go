// Package ipc is the daemon's local socket: newline-delimited JSON requests and replies over a
// Unix socket in $XDG_RUNTIME_DIR/fazai (directory 0700), and only peers with the daemon's own uid
// (SO_PEERCRED) are served. `fazai ctl` and `fazai mcp` are its clients.
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Request is one call.
type Request struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response answers a Request with the same ID.
type Response struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Handler serves one method. Returning an error sends it as Response.Error.
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

// ErrNotRunning means no daemon is listening.
var ErrNotRunning = errors.New("fazai is not running (start it with `fazai` or `systemctl --user start fazai`)")

// SocketPath returns $XDG_RUNTIME_DIR/fazai/fazai.sock (or FAZAI_SOCKET when set).
func SocketPath() string {
	if p := os.Getenv("FAZAI_SOCKET"); p != "" {
		return p
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fallbackRuntimeDir()
	}
	return filepath.Join(dir, "fazai", "fazai.sock")
}

// Server dispatches requests to handlers.
type Server struct {
	mu       sync.RWMutex
	handlers map[string]Handler
	ln       net.Listener
	wg       sync.WaitGroup
}

// Handle registers a method. Registering a name twice panics (wiring bug).
func (s *Server) Handle(method string, h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handlers == nil {
		s.handlers = map[string]Handler{}
	}
	if _, dup := s.handlers[method]; dup {
		panic("ipc: duplicate handler " + method)
	}
	s.handlers[method] = h
}

// Listen binds the socket at path, replacing a stale one. It fails if another daemon answers.
func (s *Server) Listen(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if c, err := net.DialTimeout("unix", path, 300*time.Millisecond); err == nil {
		_ = c.Close()
		return fmt.Errorf("ipc: another fazai is already running (%s)", path)
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600)
	s.ln = ln
	return nil
}

// Serve accepts connections until ctx ends.
func (s *Server) Serve(ctx context.Context) error {
	if s.ln == nil {
		return errors.New("ipc: Serve before Listen")
	}
	go func() {
		<-ctx.Done()
		_ = s.ln.Close()
	}()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.wg.Wait()
				return nil
			}
			return err
		}
		uc, ok := c.(*net.UnixConn)
		if !ok || !samePeer(uc) {
			_ = c.Close()
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serveConn(ctx, uc)
		}()
	}
}

func (s *Server) serveConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	go func() {
		<-ctx.Done()
		_ = c.Close()
	}()
	r := bufio.NewReaderSize(c, 64<<10)
	var wmu sync.Mutex
	enc := json.NewEncoder(c)
	var calls sync.WaitGroup
	defer calls.Wait()
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var req Request
			if jerr := json.Unmarshal(line, &req); jerr != nil {
				wmu.Lock()
				_ = enc.Encode(Response{Error: "ipc: bad request: " + jerr.Error()})
				wmu.Unlock()
			} else {
				calls.Add(1)
				go func() {
					defer calls.Done()
					resp := s.dispatch(ctx, req)
					wmu.Lock()
					_ = enc.Encode(resp)
					wmu.Unlock()
				}()
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *Server) dispatch(ctx context.Context, req Request) (resp Response) {
	resp.ID = req.ID
	s.mu.RLock()
	h := s.handlers[req.Method]
	s.mu.RUnlock()
	if h == nil {
		resp.Error = "ipc: unknown method " + req.Method
		return resp
	}
	defer func() {
		if p := recover(); p != nil {
			resp.Error = fmt.Sprintf("ipc: %s panicked: %v", req.Method, p)
		}
	}()
	out, err := h(ctx, req.Params)
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	if out != nil {
		b, err := json.Marshal(out)
		if err != nil {
			resp.Error = "ipc: encode result: " + err.Error()
			return resp
		}
		resp.Result = b
	}
	return resp
}

// Client calls the daemon. It is safe for concurrent use; calls on one connection are multiplexed.
type Client struct {
	conn    net.Conn
	enc     *json.Encoder
	wmu     sync.Mutex
	mu      sync.Mutex
	next    uint64
	pending map[uint64]chan Response
	err     error
}

// Dial connects to the daemon at path (SocketPath() when "").
func Dial(ctx context.Context, path string) (*Client, error) {
	if path == "" {
		path = SocketPath()
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotRunning, err)
	}
	cl := &Client{conn: c, enc: json.NewEncoder(c), pending: map[uint64]chan Response{}}
	go cl.readLoop()
	return cl, nil
}

func (c *Client) readLoop() {
	r := bufio.NewReaderSize(c.conn, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var resp Response
			if json.Unmarshal(line, &resp) == nil {
				c.mu.Lock()
				ch := c.pending[resp.ID]
				delete(c.pending, resp.ID)
				c.mu.Unlock()
				if ch != nil {
					ch <- resp
				}
			}
		}
		if err != nil {
			c.mu.Lock()
			c.err = fmt.Errorf("ipc: connection closed: %w", err)
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
			c.mu.Unlock()
			return
		}
	}
}

// Call invokes method with params and decodes the result into out (which may be nil).
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	ch := make(chan Response, 1)
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return c.err
	}
	c.next++
	id := c.next
	c.pending[id] = ch
	c.mu.Unlock()
	c.wmu.Lock()
	err := c.enc.Encode(Request{ID: id, Method: method, Params: raw})
	c.wmu.Unlock()
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.err
		}
		if resp.Error != "" {
			return errors.New(resp.Error)
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	}
}

// Close closes the connection.
func (c *Client) Close() error { return c.conn.Close() }
