// Package hlsproxy runs a localhost HTTP proxy that fronts an obfuscated HLS
// stream for a media player. It injects the CDN's required Referer/User-Agent
// on every hop and de-obfuscates segments that are wrapped in a fake-PNG
// header (as megaplay/ibyteimg serves them), which mpv/ffmpeg cannot demux
// directly. Playlists are rewritten so every child URI is fetched back
// through the proxy.
package hlsproxy

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"lobster/internal/httputil"
	"lobster/internal/media"
)

// Proxy is a running localhost HLS de-obfuscating proxy.
type Proxy struct {
	referer   string
	userAgent string
	origin    string
	base      string // http://127.0.0.1:PORT/p
	srv       *http.Server
	ln        net.Listener
	client    *http.Client
}

// maxBodyBytes caps how much of an upstream response is buffered. Segments and
// playlists are far smaller; anything past this is rejected rather than served
// truncated.
const maxBodyBytes = 64 << 20

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// uriAttrRe matches a URI="..." attribute in playlist tag lines
// (EXT-X-KEY, EXT-X-MEDIA, EXT-X-I-FRAME-STREAM-INF, EXT-X-MAP).
var uriAttrRe = regexp.MustCompile(`URI="([^"]*)"`)

type Option func(*Proxy)

func WithClient(c *http.Client) Option {
	return func(p *Proxy) {
		if c != nil {
			p.client = c
		}
	}
}

// New starts a proxy listening on a random loopback port. Referer and
// userAgent (either may be empty) are sent on every upstream request.
func New(referer, userAgent string, opts ...Option) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{
		referer:   referer,
		userAgent: userAgent,
		base:      fmt.Sprintf("http://%s/p", ln.Addr().String()),
		ln:        ln,
		client:    httputil.NewPublicClient(),
	}
	for _, opt := range opts {
		opt(p)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/p", p.handle)
	mux.HandleFunc("/p.ts", p.handle)
	p.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go p.srv.Serve(ln)
	return p, nil
}

// Wrap routes a fake-PNG-obfuscated HLS stream through a new proxy that sends
// the stream's Referer, User-Agent and Origin upstream, so a player or ffmpeg
// receives clean MPEG-TS. Any other stream is returned as is. The cleanup func
// shuts the proxy down and is always safe to call.
func Wrap(stream *media.Stream, opts ...Option) (*media.Stream, func(), error) {
	if stream == nil || !stream.Deobfuscate {
		return stream, func() {}, nil
	}
	p, err := forStream(stream, opts...)
	if err != nil {
		return stream, func() {}, err
	}
	clone := *stream
	clone.URL = p.PlaylistURL(stream.URL)
	return &clone, func() { _ = p.Close() }, nil
}

func forStream(s *media.Stream, opts ...Option) (*Proxy, error) {
	p, err := New(s.Referer, s.UserAgent, opts...)
	if err != nil {
		return nil, err
	}
	p.origin = s.Origin
	return p, nil
}

// PlaylistURL returns the loopback URL a player should open to reach upstream
// through this proxy.
func (p *Proxy) PlaylistURL(upstream string) string {
	return p.base + "?u=" + base64.RawURLEncoding.EncodeToString([]byte(upstream))
}

// segmentURL is PlaylistURL on a .ts path: ffmpeg 7.1+ refuses an HLS segment
// whose URL lacks an allowed_segment_extensions extension.
func (p *Proxy) segmentURL(upstream string) string {
	return p.base + ".ts?u=" + base64.RawURLEncoding.EncodeToString([]byte(upstream))
}

// Close shuts the proxy down.
func (p *Proxy) Close() error {
	if p.srv == nil {
		return nil
	}
	return p.srv.Close()
}

func (p *Proxy) handle(w http.ResponseWriter, r *http.Request) {
	raw, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("u"))
	if err != nil {
		http.Error(w, "bad upstream", http.StatusBadRequest)
		return
	}
	upstream := string(raw)

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream, nil)
	if err != nil {
		http.Error(w, "bad upstream", http.StatusBadRequest)
		return
	}
	if p.referer != "" {
		req.Header.Set("Referer", p.referer)
	}
	if p.userAgent != "" {
		req.Header.Set("User-Agent", p.userAgent)
	}
	if p.origin != "" {
		req.Header.Set("Origin", p.origin)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		http.Error(w, "upstream fetch failed", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		http.Error(w, fmt.Sprintf("upstream status %d", resp.StatusCode), http.StatusBadGateway)
		return
	}
	// Read one byte past the cap: io.ReadAll over a LimitReader stops at the
	// limit with a nil error, so an oversized body would otherwise be served as
	// a complete-looking but truncated segment.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		http.Error(w, "upstream read failed", http.StatusBadGateway)
		return
	}
	if int64(len(body)) > maxBodyBytes {
		http.Error(w, "upstream response too large", http.StatusBadGateway)
		return
	}

	// Serve through ServeContent so a player can seek: it handles Range,
	// 206/Content-Range and 416 for us. The range must be applied to the bytes
	// the client actually sees — stripPNG removes a wrapper and so shifts every
	// offset, which is why the client's Range is never forwarded upstream.
	payload := stripPNG(body)
	contentType := "video/mp2t"
	if isPlaylist(body) {
		playlistURL := upstream
		if resp.Request != nil && resp.Request.URL != nil {
			playlistURL = resp.Request.URL.String()
		}
		payload = p.rewritePlaylist(body, playlistURL)
		contentType = "application/vnd.apple.mpegurl"
	}
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(payload))
}

// isPlaylist reports whether body is an m3u8 playlist.
func isPlaylist(body []byte) bool {
	return bytes.HasPrefix(bytes.TrimSpace(body), []byte("#EXTM3U"))
}

// stripPNG removes a fake-PNG wrapper so the real MPEG-TS payload underneath
// is served: either the bytes after IEND<crc> (megaplay/ibyteimg) or, when
// nothing follows IEND, the concatenated tsDa chunks (vercetti.org). Clean
// payloads and wrappers it cannot parse pass through untouched.
func stripPNG(body []byte) []byte {
	if !bytes.HasPrefix(body, pngSig) {
		return body
	}
	if payload, ok := pngPayload(body[len(pngSig):]); ok {
		return payload
	}
	if i := bytes.Index(body, []byte("IEND")); i >= 0 && i+8 < len(body) {
		return body[i+8:]
	}
	return body
}

func pngPayload(chunks []byte) ([]byte, bool) {
	var data []byte
	for len(chunks) >= 12 {
		n := uint64(binary.BigEndian.Uint32(chunks))
		if 12+n > uint64(len(chunks)) {
			return nil, false
		}
		typ, body := string(chunks[4:8]), chunks[8:8+n]
		chunks = chunks[12+n:]
		switch typ {
		case "tsDa":
			data = append(data, body...)
		case "IEND":
			if len(chunks) > 0 {
				return chunks, true
			}
			return data, len(data) > 0
		}
	}
	return nil, false
}

// rewritePlaylist resolves every child URI against the URL that served the
// playlist, after redirects, and points it back at the proxy, so segments and
// sub-playlists are fetched (and de-obfuscated) through this proxy too.
func (p *Proxy) rewritePlaylist(body []byte, playlistURL string) []byte {
	base, err := url.Parse(playlistURL)
	if err != nil {
		return body
	}
	resolve := func(ref string, proxied func(string) string) string {
		u, err := url.Parse(strings.TrimSpace(ref))
		if err != nil {
			return ref
		}
		return proxied(base.ResolveReference(u).String())
	}

	var out strings.Builder
	nextIsVariant := false
	for _, line := range strings.Split(string(body), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			out.WriteString(line)
		case strings.HasPrefix(trimmed, "#"):
			// Rewrite any URI="..." attribute (keys, media, maps).
			out.WriteString(uriAttrRe.ReplaceAllStringFunc(line, func(m string) string {
				inner := uriAttrRe.FindStringSubmatch(m)[1]
				return `URI="` + resolve(inner, p.PlaylistURL) + `"`
			}))
			if strings.HasPrefix(trimmed, "#EXT-X-STREAM-INF") {
				nextIsVariant = true
			}
		case nextIsVariant:
			out.WriteString(resolve(line, p.PlaylistURL))
			nextIsVariant = false
		default:
			out.WriteString(resolve(line, p.segmentURL))
		}
		out.WriteByte('\n')
	}
	return []byte(out.String())
}
