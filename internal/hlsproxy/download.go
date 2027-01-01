package hlsproxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"lobster/internal/httputil"
	"lobster/internal/media"
)

var (
	ErrCut         = errors.New("the source stopped before the end of the video")
	ErrUnavailable = errors.New("the video could not be fetched")
	ErrHole        = errors.New("the download is missing part of the video")
)

var (
	errEmpty    = errors.New("the server sent nothing")
	errMessage  = errors.New("the server sent a message instead of video")
	errBadKey   = errors.New("the decryption key is not 16 bytes long")
	errStalled  = errors.New("the server stopped sending")
	errCutShort = errors.New("the connection ended early")
	errNotList  = errors.New("the server sent something other than a playlist")
	errShort    = errors.New("the server sent less than was asked for")
)

const (
	keyBytes     = 16
	sniffBytes   = 1024
	stallTimeout = 30 * time.Second
)

var (
	webPageRe      = regexp.MustCompile(`(?i)^(?:\xef\xbb\xbf)?\s*<(?:!doctype html|html)\b`)
	dashRe         = regexp.MustCompile(`^(?:\xef\xbb\xbf)?\s*(?:<\?xml[^>]*>\s*)?(?:<!--(?s:.*?)-->\s*)*<MPD\b`)
	extensionRe    = regexp.MustCompile(`^\.[A-Za-z0-9]{1,8}$`)
	contentRangeRe = regexp.MustCompile(`^bytes (\d+)-(\d+)/(\d+|\*)$`)
	sequenceRe     = regexp.MustCompile(`(?m)^#EXT-X-MEDIA-SEQUENCE:(\d{1,18})\s*$`)
	endListRe      = regexp.MustCompile(`(?m)^#EXT-X-ENDLIST\s*$`)
	byteRangeRe    = regexp.MustCompile(`^bytes=(\d+)-(\d*)$`)
)

// Download relays the input of one ffmpeg run and records what did not arrive
// whole. ffmpeg itself exits 0 when its input is cut and when it skips a segment.
type Download struct {
	proxy       *Proxy
	deobfuscate bool
	stall       time.Duration

	mu        sync.Mutex
	opened    bool
	size      int64
	cut       error
	readOn    bool // ffmpeg asked for more of the file after the cut
	unread    map[string]error
	playlists []*playlist
}

type playlist struct {
	source   string
	growing  bool
	last     string
	finished bool
	reload   error
	lost     map[string]error
	parts    map[string]error
}

// ForDownload starts a relay for stream and returns the stream to give to
// ffmpeg. A stream that is not fetched over HTTP, or is a DASH manifest, is
// returned as is with a nil Download, which reports nothing missing.
func ForDownload(stream *media.Stream, opts ...Option) (*media.Stream, *Download, error) {
	u, err := parseURL(stream.URL)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing the stream URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || strings.EqualFold(path.Ext(u.Path), ".mpd") {
		return stream, nil, nil
	}
	client := httputil.NewClient()
	if stream.Deobfuscate {
		client = httputil.NewPublicClient()
	}
	d := &Download{deobfuscate: stream.Deobfuscate, stall: stallTimeout, unread: map[string]error{}}
	d.proxy, err = listen(stream.Referer, stream.UserAgent, client, opts)
	if err != nil {
		return nil, nil, err
	}
	d.proxy.origin = stream.Origin
	unlimited := *d.proxy.client
	unlimited.Timeout = 0
	unlimited.Jar, _ = cookiejar.New(nil)
	d.proxy.client = &unlimited
	d.proxy.serve(d.handle)
	local := *stream
	local.URL = d.proxy.PlaylistURL(stream.URL)
	return &local, d, nil
}

func (d *Download) Close() {
	if d != nil {
		_ = d.proxy.Close()
	}
}

// Missing returns ErrUnavailable, ErrCut or ErrHole when the video lacks something. ffmpeg
// reads the start of every variant and then only those it saves to the end, so
// once it has finished, losses in a playlist it left early do not count.
func (d *Download) Missing(finished bool) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.cut != nil && !d.opened:
		return fmt.Errorf("%w: %w", ErrUnavailable, d.cut)
	case d.cut != nil && d.readOn:
		return fmt.Errorf("%w: %w: %w", ErrHole, ErrCut, d.cut)
	case d.cut != nil:
		return fmt.Errorf("%w: %w", ErrCut, d.cut)
	}
	anyFinished := false
	for _, p := range d.playlists {
		anyFinished = anyFinished || p.finished
	}
	if !finished || !anyFinished {
		for _, err := range d.unread {
			return fmt.Errorf("%w: %w", ErrHole, err)
		}
	}
	for _, p := range d.playlists {
		for _, err := range p.parts {
			return fmt.Errorf("%w: %w", ErrHole, err)
		}
		if finished && anyFinished && !p.finished {
			continue
		}
		if p.reload != nil && p.growing {
			return fmt.Errorf("%w: reloading the playlist: %w", ErrHole, p.reload)
		}
		for _, err := range p.lost {
			return fmt.Errorf("%w: %w", ErrHole, err)
		}
	}
	return nil
}

type piece struct {
	playlist *playlist
	kind     linkKind
	child    bool
	key      string
}

func (d *Download) piece(q url.Values) piece {
	d.mu.Lock()
	defer d.mu.Unlock()
	if q.Has("c") {
		return piece{child: true, key: q.Get("u")}
	}
	n, err := strconv.Atoi(q.Get("l"))
	if err != nil || n < 0 || n >= len(d.playlists) {
		return piece{}
	}
	p := piece{playlist: d.playlists[n], key: q.Get("i")}
	switch {
	case p.key != "":
		p.kind = segmentLink
		p.playlist.finished = p.playlist.finished || p.key == p.playlist.last
	case q.Has("k"):
		p.kind, p.key = keyLink, q.Get("u")
	default:
		p.kind, p.key = initLink, q.Get("u")
	}
	return p
}

func (d *Download) lose(p piece, err error) {
	var failed *url.Error
	if errors.As(err, &failed) {
		err = failed.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.isFile(p) {
		d.cut = err
		return
	}
	if p.playlist == nil {
		for _, known := range d.playlists {
			if known.source == p.key {
				known.reload = err
				return
			}
		}
	}
	if lost := d.losses(p); !errors.Is(lost[p.key], errCutShort) {
		lost[p.key] = err
	}
}

func (d *Download) isFile(p piece) bool {
	return p.playlist == nil && !p.child && len(d.playlists) == 0
}

func (d *Download) losses(p piece) map[string]error {
	switch {
	case p.playlist == nil:
		return d.unread
	case p.kind != segmentLink:
		return p.playlist.parts
	default:
		return p.playlist.lost
	}
}

// delivered forgets an earlier refusal of p. A cut stays, and so does a bad key or initialization
// section: ffmpeg has already gone on without it.
func (d *Download) delivered(p piece) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p.kind == initLink {
		return
	}
	if lost := d.losses(p); !errors.Is(lost[p.key], errCutShort) {
		delete(lost, p.key)
	}
}

func (d *Download) isPastTheEnd(p piece, asked string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	from := int64(0)
	if m := byteRangeRe.FindStringSubmatch(asked); m != nil {
		from, _ = strconv.ParseInt(m[1], 10, 64)
	}
	return d.opened && d.isFile(p) && from >= d.size
}

func (d *Download) isList(p piece) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return p.playlist == nil && !d.isFile(p)
}

func (d *Download) reading(p piece, size int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.isFile(p) {
		d.opened = true
		d.size = max(d.size, size)
		d.readOn = d.readOn || d.cut != nil
	}
}

func (d *Download) handle(w http.ResponseWriter, r *http.Request) {
	req, err := d.proxy.request(r)
	if err != nil {
		http.Error(w, "bad upstream", http.StatusBadRequest)
		return
	}
	p := d.piece(r.URL.Query())
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	req = req.WithContext(ctx)
	req.Header.Set("Accept-Encoding", "identity")
	for _, name := range []string{"Accept", "User-Agent", "Range"} {
		if v := r.Header.Get(name); v != "" && req.Header.Get(name) == "" {
			req.Header.Set(name, v)
		}
	}
	if d.deobfuscate {
		req.Header.Del("Range")
	}
	fail := func(status int, err error) {
		if r.Context().Err() == nil {
			d.lose(p, err)
		}
		http.Error(w, err.Error(), status)
	}

	silence := time.AfterFunc(d.stall, cancel)
	resp, err := d.proxy.client.Do(req)
	if !silence.Stop() {
		err = errStalled
	}
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		fail(http.StatusBadGateway, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && d.isPastTheEnd(p, req.Header.Get("Range")) {
		copyHeader(w, resp, "Content-Range")
		w.WriteHeader(resp.StatusCode)
		return
	}
	if resp.StatusCode/100 != 2 {
		fail(max(resp.StatusCode, http.StatusBadRequest), fmt.Errorf("the server answered %s", resp.Status))
		return
	}

	src := newSource(resp, watched{resp.Body, silence, d.stall}, req.Header.Get("Range"))
	head, err := src.sniff()
	if err != nil && len(head) == 0 {
		fail(http.StatusBadGateway, err)
		return
	}
	switch {
	case p.playlist == nil && isPlaylist(head):
		body, err := readBody(src)
		if err != nil {
			fail(http.StatusBadGateway, err)
			return
		}
		playlist := d.rewrite(p, body, servedFrom(resp, req))
		d.delivered(p)
		servePlaylist(w, r, playlist)
	case d.isList(p):
		fail(http.StatusBadGateway, errNotList)
	case p.playlist == nil && dashRe.Match(head):
		http.Redirect(w, r, servedFrom(resp, req).String(), http.StatusTemporaryRedirect)
	case p.kind == keyLink:
		var key []byte
		if d.deobfuscate {
			key, err = readBody(src)
			key = stripPNG(key)
		} else {
			key, err = io.ReadAll(io.LimitReader(src, keyBytes+1))
		}
		if err == nil && len(key) != keyBytes {
			err = errBadKey
		}
		if err != nil {
			fail(http.StatusBadGateway, err)
			return
		}
		_, _ = w.Write(key)
	case p.playlist != nil && len(head) == 0:
		fail(http.StatusBadGateway, errEmpty)
	case p.playlist != nil && isMessage(head):
		fail(http.StatusBadGateway, errMessage)
	case p.playlist != nil && d.deobfuscate:
		body, err := readBody(src)
		if err != nil {
			fail(http.StatusBadGateway, err)
			return
		}
		d.delivered(p)
		serveSegment(w, r, body)
	default:
		if len(head) > 0 {
			d.reading(p, max(src.end, src.lastByte()))
		}
		d.stream(w, r, p, src)
	}
}

func (d *Download) stream(w http.ResponseWriter, r *http.Request, p piece, src *source) {
	copyHeader(w, src.resp, "Content-Type")
	if !src.unpacked {
		copyHeader(w, src.resp, "Content-Range", "Accept-Ranges", "Content-Length")
	}
	w.WriteHeader(src.status())
	settle := func(at int64, err error) bool {
		if err == io.EOF && at >= src.end {
			d.delivered(p)
			return true
		}
		if err == io.EOF {
			err = errShort
		}
		if r.Context().Err() == nil {
			d.lose(p, fmt.Errorf("%w: %w", errCutShort, err))
		}
		return false
	}
	at := src.start
	buf := make([]byte, 64<<10)
	for {
		n, readErr := src.Read(buf)
		at += int64(n)
		if at == src.lastByte() {
			readErr = io.EOF
		}
		// The client can be done, and ffmpeg gone, as soon as it has the last byte.
		whole := readErr == nil || settle(at, readErr)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			_ = http.NewResponseController(w).Flush()
		}
		if !whole {
			panic(http.ErrAbortHandler)
		}
		if readErr != nil {
			return
		}
	}
}

func (d *Download) rewrite(p piece, body []byte, from *url.URL) []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	id, list := len(d.playlists), &playlist{source: p.key, lost: map[string]error{}, parts: map[string]error{}}
	for i, known := range d.playlists {
		if known.source == list.source {
			id, list = i, known
		}
	}
	if id == len(d.playlists) {
		d.playlists = append(d.playlists, list)
	}
	list.reload, list.growing = nil, !endListRe.Match(body)
	n := int64(0)
	if m := sequenceRe.FindSubmatch(body); m != nil {
		n, _ = strconv.ParseInt(string(m[1]), 10, 64)
	}
	last := list.last
	defer func() { list.finished = list.finished && list.last == last }()
	return rewritePlaylist(body, from, func(kind linkKind, upstream string) string {
		switch kind {
		case segmentLink:
			link := d.proxy.PlaylistURL(upstream) + fmt.Sprintf("&l=%d&i=%d", id, n)
			list.last = strconv.FormatInt(n, 10)
			n++
			return strings.Replace(link, "?", d.extension(upstream)+"?", 1)
		case keyLink:
			return d.proxy.PlaylistURL(upstream) + fmt.Sprintf("&l=%d&k=", id)
		case initLink:
			return d.proxy.PlaylistURL(upstream) + fmt.Sprintf("&l=%d", id)
		default:
			return d.proxy.PlaylistURL(upstream) + "&c="
		}
	})
}

// extension keeps a segment's own extension: ffmpeg 7.1+ refuses one that does not fit the content.
func (d *Download) extension(upstream string) string {
	if u, err := url.Parse(upstream); err == nil && !d.deobfuscate {
		if ext := path.Ext(u.Path); extensionRe.MatchString(ext) {
			return ext
		}
	}
	return ".ts"
}

type source struct {
	io.Reader
	resp       *http.Response
	start, end int64 // end is 0 when the server does not say
	unpacked   bool
}

func newSource(resp *http.Response, body io.Reader, asked string) *source {
	s := &source{Reader: body, resp: resp}
	if m := contentRangeRe.FindStringSubmatch(resp.Header.Get("Content-Range")); m != nil && resp.StatusCode == http.StatusPartialContent {
		s.start, _ = strconv.ParseInt(m[1], 10, 64)
		s.end, _ = strconv.ParseInt(m[3], 10, 64)
		if want := byteRangeRe.FindStringSubmatch(asked); want != nil && want[2] != "" {
			if last, err := strconv.ParseInt(want[2], 10, 64); err == nil {
				s.end = min(s.end, last+1)
			}
		}
	}
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") && s.start == 0 {
		s.Reader, s.unpacked, s.end = &gunzip{from: s.Reader}, true, 0
	}
	return s
}

func (s *source) lastByte() int64 {
	if s.unpacked || s.resp.ContentLength < 0 {
		return -1
	}
	return s.start + s.resp.ContentLength
}

func (s *source) status() int {
	if s.unpacked {
		return http.StatusOK
	}
	return s.resp.StatusCode
}

func (s *source) sniff() ([]byte, error) {
	head := make([]byte, 0, sniffBytes)
	rest := s.Reader
	var err error
	for err == nil && len(head) < sniffBytes && mayBeText(head) {
		var n int
		n, err = s.Read(head[len(head):sniffBytes])
		head = head[:len(head)+n]
	}
	if err != nil {
		rest = failing{err}
	}
	s.Reader = io.MultiReader(bytes.NewReader(head), rest)
	if err == io.EOF {
		err = nil
	}
	return head, err
}

func mayBeText(head []byte) bool {
	text := bytes.TrimSpace(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")))
	return len(text) == 0 || strings.IndexByte("#<{[", text[0]) >= 0
}

func isMessage(head []byte) bool {
	text := bytes.TrimSpace(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")))
	if len(text) == 0 || strings.IndexByte("<{[", text[0]) < 0 {
		return false
	}
	if webPageRe.Match(head) {
		return true
	}
	for len(text) > 0 {
		c, n := utf8.DecodeRune(text)
		if c == utf8.RuneError && n == 1 {
			return len(head) == sniffBytes && !utf8.FullRune(text)
		}
		if c != '\t' && c != '\n' && c != '\r' && unicode.IsControl(c) {
			return false
		}
		text = text[n:]
	}
	return true
}

type watched struct {
	from    io.Reader
	silence *time.Timer
	limit   time.Duration
}

func (r watched) Read(p []byte) (int, error) {
	r.silence.Reset(r.limit)
	n, err := r.from.Read(p)
	if !r.silence.Stop() && err != nil && err != io.EOF {
		err = errStalled
	}
	return n, err
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

type gunzip struct {
	from io.Reader
	z    *gzip.Reader
}

func (g *gunzip) Read(p []byte) (int, error) {
	if g.z == nil {
		z, err := gzip.NewReader(g.from)
		if err != nil {
			return 0, err
		}
		g.z = z
	}
	return g.z.Read(p)
}

func copyHeader(w http.ResponseWriter, resp *http.Response, names ...string) {
	for _, name := range names {
		if v := resp.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
}
