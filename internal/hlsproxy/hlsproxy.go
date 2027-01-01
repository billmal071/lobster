// Package hlsproxy runs a localhost HTTP proxy that fronts an obfuscated HLS
// stream for a media player. It injects the CDN's required Referer/User-Agent
// on every hop and de-obfuscates segments that are wrapped in a fake-PNG
// header (as megaplay/ibyteimg serves them), which mpv/ffmpeg cannot demux
// directly. Playlists are rewritten so every child URI is fetched back
// through the proxy.
package hlsproxy

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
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
	base      string // http://127.0.0.1:PORT/TOKEN/p
	srv       *http.Server
	ln        net.Listener
	client    *http.Client
}

// maxBodyBytes caps how much of an upstream response is buffered. Segments and
// playlists are far smaller; anything past this is rejected rather than served
// truncated.
const maxBodyBytes = 64 << 20

var errTooLarge = errors.New("response too large")

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// uriAttrRe matches a URI="..." attribute in playlist tag lines
// (EXT-X-KEY, EXT-X-MEDIA, EXT-X-I-FRAME-STREAM-INF, EXT-X-MAP).
var uriAttrRe = regexp.MustCompile(`URI="([^"]*)"`)

var percentRe = regexp.MustCompile(`%(?:[0-9a-fA-F]{2})?`)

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
	p, err := listen(referer, userAgent, httputil.NewPublicClient(), opts)
	if err != nil {
		return nil, err
	}
	p.serve(p.handle)
	return p, nil
}

func listen(referer, userAgent string, client *http.Client, opts []Option) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token := make([]byte, 16)
	_, _ = rand.Read(token)
	p := &Proxy{
		referer:   referer,
		userAgent: userAgent,
		base:      fmt.Sprintf("http://%s/%s/p", ln.Addr(), hex.EncodeToString(token)),
		ln:        ln,
		client:    client,
	}
	for _, opt := range opts {
		opt(p)
	}
	redirecting := *p.client
	redirecting.CheckRedirect = p.checkRedirect(p.client.CheckRedirect)
	p.client = &redirecting
	return p, nil
}

func (p *Proxy) checkRedirect(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		// net/http has set the Referer to the previous URL, query included.
		req.Header.Del("Referer")
		if p.referer != "" {
			req.Header.Set("Referer", p.referer)
		}
		if next != nil {
			return next(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
}

func (p *Proxy) serve(handle http.HandlerFunc) {
	path := strings.TrimPrefix(p.base, "http://"+p.ln.Addr().String())
	p.srv = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ext, ok := strings.CutPrefix(r.URL.Path, path)
		if !ok || ext != "" && ext[0] != '.' {
			http.NotFound(w, r)
			return
		}
		handle(w, r)
	})}
	go p.srv.Serve(p.ln)
}

// Wrap routes a fake-PNG-obfuscated HLS stream through a new proxy that sends
// the stream's Referer, User-Agent and Origin upstream, so a player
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
	req, err := p.request(r)
	if err != nil {
		http.Error(w, "bad upstream", http.StatusBadRequest)
		return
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
	body, err := readBody(resp.Body)
	if err != nil {
		http.Error(w, "upstream read failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	if isPlaylist(body) {
		servePlaylist(w, r, rewritePlaylist(body, servedFrom(resp, req), func(k linkKind, upstream string) string {
			if k == segmentLink {
				return p.segmentURL(upstream)
			}
			return p.PlaylistURL(upstream)
		}))
		return
	}
	serveSegment(w, r, body)
}

func servedFrom(resp *http.Response, req *http.Request) *url.URL {
	if resp.Request != nil && resp.Request.URL != nil {
		return resp.Request.URL
	}
	return req.URL
}

func (p *Proxy) request(r *http.Request) (*http.Request, error) {
	upstream, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("u"))
	if err != nil {
		return nil, err
	}
	u, err := parseURL(string(upstream))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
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
	return req, nil
}

// io.ReadAll over a LimitReader stops at the limit with a nil error, which would pass for a complete body.
func readBody(body io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBodyBytes {
		return nil, errTooLarge
	}
	return b, nil
}

func servePlaylist(w http.ResponseWriter, r *http.Request, playlist []byte) {
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(playlist))
}

// serveSegment serves body without its wrapper through ServeContent so a player can seek: it handles
// Range, 206/Content-Range and 416. The range must be applied to the bytes the client actually sees:
// stripPNG shifts every offset, which is why the client's Range is never forwarded upstream.
func serveSegment(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Content-Type", "video/mp2t")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(stripPNG(body)))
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

type linkKind int

const (
	playlistLink linkKind = iota
	segmentLink
	keyLink
	initLink
)

// rewritePlaylist resolves every child URI relative to the playlist's own URL
// and replaces it with what link returns for it. URIs that are not fetched
// over HTTP, such as data: keys, stay as they are.
func rewritePlaylist(body []byte, base *url.URL, link func(linkKind, string) string) []byte {
	resolve := func(ref string, kind linkKind) string {
		u, err := parseURL(strings.TrimSpace(ref))
		if err != nil {
			return ref
		}
		u = base.ResolveReference(u)
		if u.Scheme != "http" && u.Scheme != "https" {
			return ref
		}
		return link(kind, u.String())
	}

	var out strings.Builder
	nextIsVariant := false
	for _, line := range strings.Split(string(body), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			out.WriteString(line)
		case strings.HasPrefix(trimmed, "#"):
			kind := playlistLink
			if strings.HasPrefix(trimmed, "#EXT-X-KEY") {
				kind = keyLink
			} else if strings.HasPrefix(trimmed, "#EXT-X-MAP") {
				kind = initLink
			}
			// Rewrite any URI="..." attribute (keys, media, maps).
			out.WriteString(uriAttrRe.ReplaceAllStringFunc(line, func(m string) string {
				inner := uriAttrRe.FindStringSubmatch(m)[1]
				return `URI="` + resolve(inner, kind) + `"`
			}))
			if strings.HasPrefix(trimmed, "#EXT-X-STREAM-INF") {
				nextIsVariant = true
			}
		case nextIsVariant:
			out.WriteString(resolve(line, playlistLink))
			nextIsVariant = false
		default:
			out.WriteString(resolve(line, segmentLink))
		}
		out.WriteByte('\n')
	}
	return []byte(out.String())
}

// parseURL accepts and encodes what ffmpeg does: spaces, control characters and a % that starts no
// escape, and in the query everything else that a URL cannot hold.
func parseURL(s string) (*url.URL, error) {
	s = percentRe.ReplaceAllStringFunc(s, func(m string) string {
		if m == "%" {
			return "%25"
		}
		return m
	})
	u, err := url.Parse(escape(s, func(c byte) bool { return c <= ' ' || c == 0x7f }))
	if err != nil {
		return nil, err
	}
	u.RawQuery = escape(u.RawQuery, func(c byte) bool { return c > 0x7f || strings.IndexByte("\"<>\\^`{|}", c) >= 0 })
	return u, nil
}

func escape(s string, needed func(byte) bool) string {
	var out strings.Builder
	for i := range len(s) {
		if needed(s[i]) {
			fmt.Fprintf(&out, "%%%02X", s[i])
		} else {
			out.WriteByte(s[i])
		}
	}
	return out.String()
}
