package hlsproxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"lobster/internal/media"
)

var (
	ErrCut     = errors.New("the source stopped before the end of the video")
	ErrSegment = errors.New("the download is missing a segment of the video")
)

var (
	errEmpty   = errors.New("the segment is empty")
	errWebPage = errors.New("the segment is a web page")
	errStalled = errors.New("the server stopped sending")
	errShort   = errors.New("the server sent less than was asked for")
)

const (
	sniffBytes   = 1024
	stallTimeout = 30 * time.Second
)

var (
	webPageRe      = regexp.MustCompile(`(?i)^(?:\xef\xbb\xbf)?\s*<(?:!doctype html|html)\b`)
	dashRe         = regexp.MustCompile(`^(?:\xef\xbb\xbf)?\s*(?:<\?xml[^>]*>\s*)?(?:<!--(?s:.*?)-->\s*)*<MPD\b`)
	extensionRe    = regexp.MustCompile(`^\.[A-Za-z0-9]{1,8}$`)
	contentRangeRe = regexp.MustCompile(`^bytes (\d+)-(\d+)/(\d+|\*)$`)
	sequenceRe     = regexp.MustCompile(`(?m)^#EXT-X-MEDIA-SEQUENCE:(\d{1,18})\s*$`)
	byteRangeRe    = regexp.MustCompile(`^bytes=(\d+)-(\d*)$`)
)

// Download relays the input of one ffmpeg run and records what did not arrive
// whole. ffmpeg itself exits 0 when its input is cut and when it skips a segment.
type Download struct {
	proxy       *Proxy
	deobfuscate bool
	stall       time.Duration

	mu        sync.Mutex
	cuts      map[int64]error
	unread    map[string]error // playlists that a master playlist names
	playlists []*playlist
}

type playlist struct {
	url      string
	last     string
	finished bool
	lost     map[string]error
	parts    map[string]error
}

// ForDownload starts a relay for stream and returns the stream to give to
// ffmpeg. A stream that is not fetched over HTTP, or is a DASH manifest, is
// returned as is with a nil Download, which reports nothing missing.
func ForDownload(stream *media.Stream) (*media.Stream, *Download, error) {
	u, err := parseURL(stream.URL)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing the stream URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || strings.EqualFold(path.Ext(u.Path), ".mpd") {
		return stream, nil, nil
	}
	d := &Download{deobfuscate: stream.Deobfuscate, stall: stallTimeout, cuts: map[int64]error{}, unread: map[string]error{}}
	d.proxy, err = listen(stream.Referer, stream.UserAgent)
	if err != nil {
		return nil, nil, err
	}
	d.proxy.origin = stream.Origin
	d.proxy.client.Timeout = 0
	d.proxy.client.Jar, _ = cookiejar.New(nil)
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

// Missing returns ErrCut or ErrSegment when the video lacks something. ffmpeg
// reads the start of every variant and then only those it saves to the end, so
// once it has finished, losses in a playlist it left early do not count.
func (d *Download) Missing(finished bool) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, err := range d.cuts {
		return fmt.Errorf("%w: %w", ErrCut, err)
	}
	anyFinished := false
	for _, p := range d.playlists {
		anyFinished = anyFinished || p.finished
	}
	if !finished || !anyFinished {
		for _, err := range d.unread {
			return fmt.Errorf("%w: %w", ErrSegment, err)
		}
	}
	for _, p := range d.playlists {
		for _, err := range p.parts {
			return fmt.Errorf("%w: %w", ErrSegment, err)
		}
		if finished && anyFinished && !p.finished {
			continue
		}
		for _, err := range p.lost {
			return fmt.Errorf("%w: %w", ErrSegment, err)
		}
	}
	return nil
}

type piece struct {
	playlist *playlist
	part     bool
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
	if p.part = p.key == ""; p.part {
		p.key = q.Get("u")
	} else if p.key == p.playlist.last {
		p.playlist.finished = true
	}
	return p
}

func (d *Download) lose(p piece, at int64, err error) {
	var failed *url.Error
	if errors.As(err, &failed) {
		err = failed.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case p.child:
		d.unread[p.key] = err
	case p.playlist == nil:
		d.cuts[at] = err
	case p.part:
		p.playlist.parts[p.key] = err
	default:
		p.playlist.lost[p.key] = err
	}
}

func (d *Download) delivered(p piece, start, end int64, whole bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p.child {
		delete(d.unread, p.key)
	} else if p.playlist == nil {
		for at := range d.cuts {
			if start <= at && at < end {
				delete(d.cuts, at)
			}
		}
	} else if whole {
		delete(p.playlist.parts, p.key)
		if !p.part {
			delete(p.playlist.lost, p.key)
		}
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
	asked := requestedFrom(req.Header.Get("Range"))
	fail := func(status int, err error) {
		if r.Context().Err() == nil {
			d.lose(p, asked, err)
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
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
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
		servePlaylist(w, r, d.rewrite(body, resp.Request.URL))
		d.delivered(p, 0, 0, true)
	case p.playlist == nil && dashRe.Match(head):
		http.Redirect(w, r, resp.Request.URL.String(), http.StatusTemporaryRedirect)
	case p.playlist != nil && !p.part && len(head) == 0:
		fail(http.StatusBadGateway, errEmpty)
	case p.playlist != nil && !p.part && webPageRe.Match(head):
		fail(http.StatusBadGateway, errWebPage)
	case p.playlist != nil && d.deobfuscate:
		body, err := readBody(src)
		if err != nil {
			fail(http.StatusBadGateway, err)
			return
		}
		serveSegment(w, r, body)
		d.delivered(p, 0, 0, true)
	default:
		d.stream(w, r, p, src)
	}
}

func (d *Download) stream(w http.ResponseWriter, r *http.Request, p piece, src *source) {
	copyHeader(w, src.resp, "Content-Type")
	if !src.unpacked {
		copyHeader(w, src.resp, "Content-Range", "Accept-Ranges", "Content-Length")
	}
	w.WriteHeader(src.status())
	at := src.start
	buf := make([]byte, 64<<10)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			_ = http.NewResponseController(w).Flush()
			at += int64(n)
		}
		if readErr == io.EOF && at < src.end {
			readErr = errShort
		}
		switch {
		case readErr == nil:
			continue
		case readErr == io.EOF:
			if !src.bounded {
				at = math.MaxInt64
			}
			d.delivered(p, src.start, at, true)
			return
		case r.Context().Err() != nil:
			d.delivered(p, src.start, at, false)
			return
		}
		d.delivered(p, src.start, at, false)
		d.lose(p, at, readErr)
		panic(http.ErrAbortHandler)
	}
}

func (d *Download) rewrite(body []byte, from *url.URL) []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	id, list := len(d.playlists), &playlist{url: from.String(), lost: map[string]error{}, parts: map[string]error{}}
	for i, known := range d.playlists {
		if known.url == list.url {
			id, list = i, known
		}
	}
	if id == len(d.playlists) {
		d.playlists = append(d.playlists, list)
	}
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
		case partLink:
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
	bounded    bool
	unpacked   bool
}

func newSource(resp *http.Response, body io.Reader, asked string) *source {
	s := &source{Reader: body, resp: resp}
	if m := contentRangeRe.FindStringSubmatch(resp.Header.Get("Content-Range")); m != nil && resp.StatusCode == http.StatusPartialContent {
		s.start, _ = strconv.ParseInt(m[1], 10, 64)
		s.end, _ = strconv.ParseInt(m[3], 10, 64)
		if want := byteRangeRe.FindStringSubmatch(asked); want != nil && want[2] != "" {
			if last, err := strconv.ParseInt(want[2], 10, 64); err == nil {
				s.end, s.bounded = min(s.end, last+1), true
			}
		}
	}
	if resp.ContentLength < 0 && len(resp.TransferEncoding) == 0 && resp.ProtoMajor == 1 {
		s.Reader = untilClose{s.Reader}
	}
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") && s.start == 0 {
		s.Reader, s.unpacked, s.end = &gunzip{from: s.Reader}, true, 0
	}
	return s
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
	return len(text) == 0 || text[0] == '#' || text[0] == '<'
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

// untilClose reads a body that only the end of the connection ends. Many TLS
// servers close without the alert that would tell the end from a cut.
type untilClose struct{ from io.Reader }

func (u untilClose) Read(p []byte) (int, error) {
	n, err := u.from.Read(p)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = io.EOF
	}
	return n, err
}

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

func requestedFrom(rng string) int64 {
	m := byteRangeRe.FindStringSubmatch(rng)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return n
}

func copyHeader(w http.ResponseWriter, resp *http.Response, names ...string) {
	for _, name := range names {
		if v := resp.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
}
