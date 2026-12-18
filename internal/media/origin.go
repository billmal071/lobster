package media

import (
	"errors"
	"net/url"
	"strings"
)

const maxOriginLen = 255

var errInvalidOrigin = errors.New("invalid origin")

// NormalizeOrigin reduces an http(s) URL to scheme://host[:port], rejecting any
// value that could inject a header line or an mpv list item.
func NormalizeOrigin(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if len(raw) > maxOriginLen {
		return "", errInvalidOrigin
	}
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c <= ' ' || c >= 0x7f || c == ',' {
			return "", errInvalidOrigin
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" {
		return "", errInvalidOrigin
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errInvalidOrigin
	}
	if u.Hostname() == "" || strings.Contains(u.Host, "%") {
		return "", errInvalidOrigin
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}

// OriginHeader returns the normalised Origin, or "" when it is unset or invalid.
func (s *Stream) OriginHeader() string {
	o, err := NormalizeOrigin(s.Origin)
	if err != nil {
		return ""
	}
	return o
}
