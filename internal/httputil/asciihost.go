package httputil

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

func ASCIIHost(host string) (string, error) {
	for i := 0; i < len(host); i++ {
		if host[i] >= utf8.RuneSelf {
			return idna.Lookup.ToASCII(host)
		}
	}
	return host, nil
}

// WithASCIIHost maps the host itself because net/http sends a proxy the Punycode of the unmapped host, which can name another host.
func WithASCIIHost(req *http.Request) (*http.Request, error) {
	host, err := ASCIIHost(req.URL.Hostname())
	if err != nil {
		return nil, err
	}
	if host == req.URL.Hostname() {
		return req, nil
	}
	if port := req.URL.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	req = req.Clone(req.Context())
	req.URL.Host = host
	req.Host = host
	return req, nil
}

// MalformedIPv4 reports a host such as 0177.0.0.1, 127.1 or 127.0.0.1., which resolvers disagree about.
func MalformedIPv4(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	last := host[strings.LastIndexByte(host, '.')+1:]
	if hex, ok := strings.CutPrefix(last, "0x"); ok {
		return strings.Trim(hex, "0123456789abcdef") == ""
	}
	return last != "" && strings.Trim(last, "0123456789") == ""
}
