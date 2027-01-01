package tbcpl

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed snapshot.json
var snapshotJSON []byte

var bases = []string{"https://tbcpl.lol"}

const (
	globalPath    = "/links.json"
	regionPathFmt = "/Region-Links/links.%s.json"
	maxListBytes  = 1 << 20
	maxCacheAge   = 30 * 24 * time.Hour

	cacheRenameAttempts = 3
	cacheRenameBackoff  = 50 * time.Millisecond
)

var (
	regionCode   = regexp.MustCompile(`^[A-Z]{1,32}$`)
	errBadRegion = errors.New("not a region code (A-Z, at most 32 letters)")
)

// Client loads the TBCPL catalog with a disk cache and embedded fallback.
type Client struct {
	cachePath string
	openCache func(string) (fs.File, error)
	rename    func(oldpath, newpath string) error
	sleep     func(time.Duration)

	warnCacheOnce sync.Once
	ttl           time.Duration
	http          *http.Client
	log           func(string, ...any)
	warn          func(string, ...any)
}

// NewClient builds a catalog client. log and warn may be nil.
func NewClient(cachePath string, ttl time.Duration, log, warn func(string, ...any)) *Client {
	if log == nil {
		log = func(string, ...any) {}
	}
	if warn == nil {
		warn = func(string, ...any) {}
	}
	return &Client{
		cachePath: cachePath,
		openCache: func(name string) (fs.File, error) { return os.Open(name) },
		rename:    os.Rename,
		sleep:     time.Sleep,
		ttl:       ttl,
		http:      &http.Client{Timeout: 8 * time.Second},
		log:       log,
		warn:      warn,
	}
}

// Load returns a non-nil catalog, preferring fresh cache, then network,
// then a stale cache up to maxCacheAge old, then the embedded snapshot. It
// never returns nil. A cache older than maxCacheAge, or one that names no
// sites, is passed over for the snapshot with one warning, and recorded in the
// snapshot's DroppedCache. So is a refreshed list that names no sites when no
// readable cache exists.
//
// The disk cache holds the global catalog only: cl.cachePath is a single file,
// so caching a region-specific list there would let a later Load of a different
// region serve the wrong catalog. Region loads therefore bypass the cache
// entirely (network → embedded snapshot). Region overlays are normally obtained
// via LoadMerged, which fetches them fresh.
func (cl *Client) Load(ctx context.Context, region string) *Catalog {
	useCache := region == ""

	if useCache {
		if data, ok := cl.readCacheIfFresh(); ok {
			if c, err := parseList(data); err == nil {
				return c
			}
		}
	}
	data, c, err := cl.fetch(ctx, region)
	if err == nil {
		if useCache {
			cl.writeCache(data)
		}
		return c
	}
	cl.log("tbcpl: fetch failed, falling back: %v", err)
	var dropped *DroppedCache
	if useCache {
		if c, age, ok := cl.readStaleCache(); ok {
			if len(c.Sites) > 0 && age <= maxCacheAge {
				cl.log("tbcpl: using stale cache")
				return c
			}
			dropped = &DroppedCache{AgeDays: int(age / (24 * time.Hour)), NoSites: len(c.Sites) == 0, Err: err.Error()}
			if dropped.NoSites {
				cl.warn("TBCPL cache names no sites; refresh failed: %v; using the built-in list", err)
			} else {
				cl.warn("TBCPL list is %d days old; refresh failed: %v; using the built-in list", dropped.AgeDays, err)
			}
		} else if errors.Is(err, errNoSites) {
			dropped = &DroppedCache{NoSites: true, Err: err.Error()}
			cl.warn("TBCPL refresh failed: %v; no cached list, using the built-in list", err)
		}
	}
	cl.log("tbcpl: using embedded snapshot")
	c, _ = Parse(snapshotJSON)
	if c == nil {
		c = &Catalog{}
	}
	c.DroppedCache = dropped
	return c
}

// LoadMerged loads the global catalog and, if region is non-empty, overlays the
// region file (union by exact URL). A region disable turns off every entry
// siteKey treats as the same site; a global disable turns off the region
// entries it matches that way, and leaves other global entries as listed.
// Always returns a non-nil catalog.
func (cl *Client) LoadMerged(ctx context.Context, region string) *Catalog {
	global := cl.Load(ctx, "")
	if region == "" {
		return global
	}
	_, regionCat, err := cl.fetch(ctx, region)
	if errors.Is(err, errBadRegion) {
		cl.warn("tbcpl_region %q is %v; using the global list", region, err)
		return global
	}
	if err != nil {
		cl.log("tbcpl: region %q fetch failed: %v", region, err)
		return global
	}
	disabled := map[string]bool{}
	for _, s := range regionCat.Sites {
		if !s.Enabled {
			disabled[siteKey(s.URL)] = true
		}
	}
	seen := make(map[string]bool, len(global.Sites))
	merged := &Catalog{
		Sites:        make([]Site, 0, len(global.Sites)+len(regionCat.Sites)),
		DroppedCache: global.DroppedCache,
	}
	globalDisabled := map[string]bool{}
	for _, s := range global.Sites {
		seen[s.URL] = true
		if !s.Enabled {
			globalDisabled[siteKey(s.URL)] = true
		}
		s.Enabled = s.Enabled && !disabled[siteKey(s.URL)]
		merged.Sites = append(merged.Sites, s)
	}
	for _, s := range regionCat.Sites {
		if !seen[s.URL] {
			key := siteKey(s.URL)
			s.Enabled = s.Enabled && !disabled[key] && !globalDisabled[key]
			merged.Sites = append(merged.Sites, s)
			seen[s.URL] = true
		}
	}
	return merged
}

func (cl *Client) readCacheIfFresh() ([]byte, bool) {
	data, modTime, ok := cl.readCache()
	if !ok || time.Since(modTime) > cl.ttl {
		return nil, false
	}
	return data, true
}

func (cl *Client) readStaleCache() (*Catalog, time.Duration, bool) {
	data, modTime, ok := cl.readCache()
	if !ok {
		return nil, 0, false
	}
	c, err := Parse(data)
	if err != nil {
		return nil, 0, false
	}
	return c, time.Since(modTime), true
}

func (cl *Client) readCache() ([]byte, time.Time, bool) {
	for range 2 {
		data, modTime, consistent, err := cl.readCacheOnce()
		if err != nil {
			return nil, time.Time{}, false
		}
		if consistent {
			return data, modTime, true
		}
	}
	return nil, time.Time{}, false
}

func (cl *Client) readCacheOnce() (data []byte, modTime time.Time, consistent bool, err error) {
	f, err := cl.openCache(cl.cachePath)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, false, err
	}
	data, err = io.ReadAll(f)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, false, err
	}
	consistent = before.ModTime().Equal(after.ModTime()) && before.Size() == after.Size()
	return data, after.ModTime(), consistent, nil
}

// writeCache replaces the cache file with data through a temporary file and a rename, creating the directory and keeping an existing cache file's mode plus owner read and write (a new one is 0600); a failure is logged and leaves any old cache in place, and a rename that still fails after its retries is warned about once.
func (cl *Client) writeCache(data []byte) {
	dir := filepath.Dir(cl.cachePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		cl.log("tbcpl: cache dir: %v", err)
		return
	}
	if err := cl.replaceCache(dir, data); err != nil {
		cl.log("tbcpl: cache write failed: %v", err)
	}
}

func (cl *Client) replaceCache(dir string, data []byte) error {
	tmp, err := os.CreateTemp(dir, filepath.Base(cl.cachePath)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	mode := os.FileMode(0o600)
	if existing, lerr := os.Lstat(cl.cachePath); lerr == nil && existing.Mode().IsRegular() {
		mode |= existing.Mode().Perm()
	}
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		err = cl.rename(tmp.Name(), cl.cachePath)
		if err == nil || attempt == cacheRenameAttempts {
			break
		}
		cl.sleep(cacheRenameBackoff)
	}
	if err != nil {
		cl.warnCacheOnce.Do(func() { cl.warn("TBCPL cache could not be updated: %v", err) })
	}
	return err
}

func (cl *Client) fetch(ctx context.Context, region string) ([]byte, *Catalog, error) {
	path := globalPath
	if region != "" {
		if !regionCode.MatchString(region) {
			return nil, nil, errBadRegion
		}
		path = fmt.Sprintf(regionPathFmt, region)
	}
	ctx, cancel := context.WithTimeout(ctx, cl.http.Timeout)
	defer cancel()
	var failures []string
	emptyList := false
	for _, base := range bases {
		url := base + path
		data, err := cl.get(ctx, url)
		if err == nil {
			c, perr := parseList(data)
			if perr == nil {
				return data, c, nil
			}
			err = fmt.Errorf("%s: %w", url, perr)
		}
		failures = append(failures, err.Error())
		emptyList = emptyList || errors.Is(err, errNoSites)
	}
	err := errors.New(strings.Join(failures, "; "))
	if emptyList {
		return nil, nil, noSitesError{err}
	}
	return nil, nil, err
}

func (cl *Client) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := cl.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: http %d", url, resp.StatusCode)
	}
	if isHTMLContentType(resp.Header.Get("Content-Type")) {
		return nil, fmt.Errorf("%s: got an HTML page, not a JSON list", url)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxListBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	if len(data) > maxListBytes {
		return nil, fmt.Errorf("%s: list is larger than %d bytes", url, maxListBytes)
	}
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("<")) {
		return nil, fmt.Errorf("%s: got an HTML page, not a JSON list", url)
	}
	return data, nil
}

func isHTMLContentType(header string) bool {
	mediaType, _, _ := strings.Cut(header, ";")
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "text/html", "application/xhtml+xml":
		return true
	}
	return false
}

var errNoSites = errors.New("list names no sites")

type noSitesError struct{ error }

func (noSitesError) Is(target error) bool { return target == errNoSites }

func parseList(data []byte) (*Catalog, error) {
	c, err := Parse(data)
	if err != nil {
		return nil, err
	}
	if len(c.Sites) == 0 {
		return nil, errNoSites
	}
	return c, nil
}
