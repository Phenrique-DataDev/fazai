//go:build !windows

package ipc

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A path the kernel would cut or refuse is reported with what to do about it.
func TestListenRefusesALongPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), strings.Repeat("x", maxUnixSocketPath), "fazai.sock")
	var s Server
	if err := s.Listen(path); err == nil || !strings.Contains(err.Error(), "FAZAI_SOCKET") {
		t.Fatalf("got %v, want advice to set FAZAI_SOCKET", err)
	}
}

// Phase 2 semantics: the directory is forced to 0700 and the socket to 0600.
func TestListenModesUnix(t *testing.T) {
	path := shortSock(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var s Server
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dir.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v, want 0700", dir.Mode())
	}
	sock, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if sock.Mode().Perm() != 0o600 || sock.Mode().Type() != os.ModeSocket {
		t.Fatalf("socket mode %v, want a 0600 socket", sock.Mode())
	}
}

// The real peer credential check, on an in-process connection, in both directions.
func TestSamePeerUnix(t *testing.T) {
	path := shortSock(t)
	var s Server
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := s.ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if !samePeer(server.(*net.UnixConn)) || !samePeer(client.(*net.UnixConn)) {
		t.Fatal("same-uid peer refused")
	}
	// A closed connection has no credentials to read: refused, not trusted.
	_ = server.Close()
	if samePeer(server.(*net.UnixConn)) {
		t.Fatal("closed connection accepted")
	}
	if _, err := dialPath(path); err != nil {
		t.Fatal(err)
	}
	if err := dialErr(filepath.Join(filepath.Dir(path), "none")); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("got %v", err)
	}
}
