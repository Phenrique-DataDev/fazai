package tools

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

const maxURLLen = 2048

// validateURL accepts only plain http and https URLs: no other scheme (file:, javascript:,
// custom handlers that run programs), no embedded credentials, no whitespace or control
// characters, and a bounded length.
func validateURL(raw string) (string, *url.URL, error) {
	s := strings.TrimSpace(raw)
	switch {
	case s == "":
		return "", nil, errors.New("tools: open_url: \"url\" must not be empty")
	case len(s) > maxURLLen:
		return "", nil, fmt.Errorf("tools: open_url: URL is longer than %d bytes", maxURLLen)
	}
	for _, c := range s {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return "", nil, errors.New("tools: open_url: URL must not contain spaces or control characters")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", nil, fmt.Errorf("tools: open_url: invalid URL: %w", err)
	}
	if sc := strings.ToLower(u.Scheme); sc != "http" && sc != "https" {
		return "", nil, errors.New("tools: open_url: only http and https URLs can be opened")
	}
	if u.Hostname() == "" {
		return "", nil, errors.New("tools: open_url: URL has no host")
	}
	if u.User != nil {
		return "", nil, errors.New("tools: open_url: URLs with embedded credentials are not allowed")
	}
	return s, u, nil
}
