package hexapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeDiscoveryFile(t *testing.T, dir string, content string) string {
	t.Helper()
	path := filepath.Join(dir, "local-api.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write discovery file: %v", err)
	}
	return path
}

func TestDefaultDiscoveryPath(t *testing.T) {
	posixOnly(t)
	t.Setenv("XDG_DATA_HOME", "/tmp/custom-xdg-data")
	got, err := DefaultDiscoveryPath()
	if err != nil {
		t.Fatalf("DefaultDiscoveryPath with XDG_DATA_HOME: %v", err)
	}
	want := filepath.Join("/tmp/custom-xdg-data", "hex", "local-api.json")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("HOME", "/tmp/fake-home")
	got, err = DefaultDiscoveryPath()
	if err != nil {
		t.Fatalf("DefaultDiscoveryPath fallback: %v", err)
	}
	want = filepath.Join("/tmp/fake-home", ".local", "share", "hex", "local-api.json")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	for _, rel := range []string{"relative/share", "./local-share", "../share"} {
		t.Setenv("XDG_DATA_HOME", rel)
		got, err = DefaultDiscoveryPath()
		if err != nil {
			t.Fatalf("DefaultDiscoveryPath relative %q: %v", rel, err)
		}
		if got != want {
			t.Fatalf("relative XDG_DATA_HOME %q was not ignored: got %q, want %q", rel, got, want)
		}
	}
}

func TestDiscoverValidAndMalformed(t *testing.T) {
	ctx := context.Background()

	t.Run("valid numeric apiVersion", func(t *testing.T) {
		dir := t.TempDir()
		secret := "super-secret-bearer-token-123"
		path := writeDiscoveryFile(t, dir, fmt.Sprintf(`{"port":18080,"token":%q,"apiVersion":1}`, secret))
		c := New(Options{DiscoveryPath: path, DisableAutoStart: true})

		info, err := c.Discover(ctx)
		if err != nil {
			t.Fatalf("Discover failed: %v", err)
		}
		if info.Port != 18080 || info.APIVersion != "1" {
			t.Fatalf("unexpected info: %+v", info)
		}
		if strings.Contains(fmt.Sprintf("%+v", info), secret) {
			t.Fatalf("Info leaked bearer token: %+v", info)
		}
	})

	t.Run("valid string apiVersion", func(t *testing.T) {
		dir := t.TempDir()
		path := writeDiscoveryFile(t, dir, `{"port":18081,"token":"tok","apiVersion":"3.5.0"}`)
		c := New(Options{DiscoveryPath: path, DisableAutoStart: true})

		info, err := c.Discover(ctx)
		if err != nil {
			t.Fatalf("Discover failed: %v", err)
		}
		if info.Port != 18081 || info.APIVersion != "3.5.0" {
			t.Fatalf("unexpected info: %+v", info)
		}
	})

	t.Run("missing file classifies as not running", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "does-not-exist.json")
		c := New(Options{DiscoveryPath: path, DisableAutoStart: true})

		_, err := c.Discover(ctx)
		if !errors.Is(err, ErrNotRunning) || !IsNotRunning(err) {
			t.Fatalf("expected ErrNotRunning, got %v", err)
		}
	})

	secret := "leak-check-secret-999"
	malformed := []struct {
		name    string
		content string
	}{
		{"invalid json", `{"port":1234,"token":"` + secret + `",`},
		{"zero port", `{"port":0,"token":"` + secret + `","apiVersion":1}`},
		{"port too high", `{"port":70000,"token":"` + secret + `","apiVersion":1}`},
		{"empty token", `{"port":1234,"token":"   ","apiVersion":1}`},
		{"newline in token", `{"port":1234,"token":"abc\ndef","apiVersion":1}`},
		{"missing apiVersion", `{"port":1234,"token":"` + secret + `"}`},
		{"null apiVersion", `{"port":1234,"token":"` + secret + `","apiVersion":null}`},
		{"zero apiVersion", `{"port":1234,"token":"` + secret + `","apiVersion":0}`},
		{"bool apiVersion", `{"port":1234,"token":"` + secret + `","apiVersion":true}`},
		{"oversized file", strings.Repeat(" ", maxDiscoveryBytes+10)},
	}

	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			path := writeDiscoveryFile(t, t.TempDir(), tc.content)
			c := New(Options{DiscoveryPath: path, DisableAutoStart: true})

			_, err := c.Discover(ctx)
			if !errors.Is(err, ErrInvalidDiscovery) {
				t.Fatalf("expected ErrInvalidDiscovery, got %v", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("discovery error leaked token: %v", err)
			}
		})
	}

	t.Run("directory path rejected", func(t *testing.T) {
		c := New(Options{DiscoveryPath: t.TempDir(), DisableAutoStart: true})
		_, err := c.Discover(ctx)
		if !errors.Is(err, ErrInvalidDiscovery) {
			t.Fatalf("expected ErrInvalidDiscovery for directory, got %v", err)
		}
	})

	t.Run("FIFO path rejected without blocking", func(t *testing.T) {
		fifoPath := filepath.Join(t.TempDir(), "local-api.json")
		mkfifo(t, fifoPath)
		c := New(Options{DiscoveryPath: fifoPath, DisableAutoStart: true})

		errCh := make(chan error, 1)
		go func() {
			_, err := c.Discover(ctx)
			errCh <- err
		}()

		select {
		case err := <-errCh:
			if !errors.Is(err, ErrInvalidDiscovery) {
				t.Fatalf("expected ErrInvalidDiscovery for FIFO, got %v", err)
			}
		case <-time.After(time.Second):
			t.Fatalf("Discover blocked on FIFO")
		}
	})

	t.Run("symlink to regular file accepted", func(t *testing.T) {
		dir := t.TempDir()
		target := writeDiscoveryFile(t, dir, `{"port":18082,"token":"sym-tok","apiVersion":1}`)
		link := filepath.Join(dir, "link-api.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		c := New(Options{DiscoveryPath: link, DisableAutoStart: true})
		info, err := c.Discover(ctx)
		if err != nil {
			t.Fatalf("Discover symlink failed: %v", err)
		}
		if info.Port != 18082 || info.APIVersion != "1" {
			t.Fatalf("unexpected info from symlink: %+v", info)
		}
	})
}

type chunkedReader struct {
	data      []byte
	chunkSize int
	pos       int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.pos >= len(c.data) {
		return 0, io.EOF
	}
	n := c.chunkSize
	if n > len(p) {
		n = len(p)
	}
	if c.pos+n > len(c.data) {
		n = len(c.data) - c.pos
	}
	copy(p, c.data[c.pos:c.pos+n])
	c.pos += n
	return n, nil
}

func TestSSEPureFragmentationAndUnexpectedEOF(t *testing.T) {
	t.Run("1-byte chunks with BOM, CRLF, bare CR, multiline data, comments, clean EOF", func(t *testing.T) {
		raw := "\xEF\xBB\xBF" +
			": initial comment\r\n" +
			"id: 1\r\n" +
			"retry: 1000\r\n" +
			"data: {\"stable\":\"a\",\r\n" +
			"data: \"tentative\":\"b\"}\r\n\r\n" +
			"event: partial\r" +
			"data:{\"stable\":\"c\",\"tentative\":\"\"}\r\r"

		reader := newSSEReader(&chunkedReader{data: []byte(raw), chunkSize: 1})

		ev1, err := reader.Next()
		if err != nil {
			t.Fatalf("ev1: %v", err)
		}
		if ev1.Type != "" || ev1.Data != "{\"stable\":\"a\",\n\"tentative\":\"b\"}" {
			t.Fatalf("unexpected ev1: %+v", ev1)
		}
		var p1 Partial
		if err := json.Unmarshal([]byte(ev1.Data), &p1); err != nil || p1.Stable != "a" || p1.Tentative != "b" {
			t.Fatalf("decode ev1: %+v err=%v", p1, err)
		}

		ev2, err := reader.Next()
		if err != nil {
			t.Fatalf("ev2: %v", err)
		}
		if ev2.Type != "partial" || ev2.Data != `{"stable":"c","tentative":""}` {
			t.Fatalf("unexpected ev2: %+v", ev2)
		}

		_, err = reader.Next()
		if !errors.Is(err, io.EOF) {
			t.Fatalf("expected clean io.EOF at event boundary, got %v", err)
		}
	})

	t.Run("truncated mid-line returns io.ErrUnexpectedEOF", func(t *testing.T) {
		raw := "data: {\"stable\":\"trunc"
		reader := newSSEReader(&chunkedReader{data: []byte(raw), chunkSize: 3})
		_, err := reader.Next()
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF, got %v", err)
		}
	})

	t.Run("unterminated event without blank line returns io.ErrUnexpectedEOF", func(t *testing.T) {
		raw := "data: {\"stable\":\"no-blank-line\"}\n"
		reader := newSSEReader(&chunkedReader{data: []byte(raw), chunkSize: 5})
		_, err := reader.Next()
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF, got %v", err)
		}
	})
}

func TestErrorClassificationAndTokenRedaction(t *testing.T) {
	const apiToken = "secret-bearer-token"
	const ownerToken = "secret-owner-token"

	err := classifyHTTPError("start dictation", http.StatusConflict, []byte(`{"error":"dictation-busy","message":"active for `+apiToken+` / `+ownerToken+`"}`), apiToken, ownerToken)
	if !errors.Is(err, ErrBusy) || !IsBusy(err) {
		t.Fatalf("expected ErrBusy, got %v", err)
	}
	if strings.Contains(err.Error(), apiToken) || strings.Contains(err.Error(), ownerToken) {
		t.Fatalf("error leaked secret token: %v", err)
	}

	err401 := classifyHTTPError("start dictation", http.StatusUnauthorized, []byte(`{"error":"unauthorized"}`), apiToken)
	if !errors.Is(err401, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err401)
	}

	err404 := classifyHTTPError("dictation heartbeat", http.StatusNotFound, []byte(`{"error":"lease-expired"}`), apiToken, ownerToken)
	if !errors.Is(err404, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err404)
	}
}

func TestTransportDefaults(t *testing.T) {
	c := New(Options{RequestTimeout: 750 * time.Millisecond})
	if c.httpClient.Timeout != 0 {
		t.Fatalf("expected default http.Client.Timeout == 0 so SSE streams stay open, got %v", c.httpClient.Timeout)
	}
	tr, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", c.httpClient.Transport)
	}
	if tr.Proxy != nil {
		t.Fatalf("expected Proxy == nil on loopback transport")
	}
	if tr.ResponseHeaderTimeout != 750*time.Millisecond {
		t.Fatalf("expected ResponseHeaderTimeout == 750ms, got %v", tr.ResponseHeaderTimeout)
	}
	if c.httpClient.CheckRedirect == nil {
		t.Fatalf("expected CheckRedirect configured to refuse redirects")
	}
	if err := c.httpClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("expected http.ErrUseLastResponse from CheckRedirect, got %v", err)
	}
}

func TestStartMetadataValidationHelpers(t *testing.T) {
	if sr, ok := parseSampleRate(json.RawMessage(`16000`)); !ok || sr != 16000 {
		t.Fatalf("expected valid 16000, got (%d, %v)", sr, ok)
	}
	for _, raw := range []string{``, `null`, `0`, `-16000`, `"16000"`, `16000.5`, `{"hz":16000}`, `true`} {
		if sr, ok := parseSampleRate(json.RawMessage(raw)); ok {
			t.Fatalf("expected invalid sampleRate for %s, got %d", raw, sr)
		}
	}
	if !isValidLeaseIdentity("d-1", "tok-1") {
		t.Fatalf("expected valid lease identity")
	}
	if isValidLeaseIdentity("", "tok-1") || isValidLeaseIdentity("d-1", " ") || isValidLeaseIdentity("d-1", "tok\n1") {
		t.Fatalf("expected invalid lease identity rejected")
	}
}
