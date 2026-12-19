package tbcpl

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

//go:embed snapshot.json
var snapshotJSON []byte

var bases = []string{"https://tbcpl.lol"}

const (
	globalPath    = "/links.json"
	regionPathFmt = "/Region-Links/links.%s.json"
)

// Client loads the TBCPL catalog with a disk cache and embedded fallback.
type Client struct {
	cachePath string
	openCache func(string) (fs.File, error)
	ttl       time.Duration
	http      *http.Client
	log       func(string, ...any)
	warn      func(string, ...any)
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
		ttl:       ttl,
		http:      &http.Client{Timeout: 8 * time.Second},
		log:       log,
		warn:      warn,
	}
}

// Load returns a non-nil catalog, preferring fresh cache, then network,
// then stale cache, then the embedded snapshot. It never returns nil.
//
// The disk cache holds the global catalog only: cl.cachePath is a single file,
// so caching a region-specific list there would let a later Load of a different
// region serve the wrong catalog. Region loads therefore bypass the cache
// entirely (network → embedded snapshot). Region overlays are normally obtained
// via LoadMerged, which fetches them fresh.
func (cl *Client) Load(ctx context.Context, region string) *Catalog {
	useCache := region == ""

	// 1. Fresh cache (global only).
	if useCache {
		if data, ok := cl.readCacheIfFresh(); ok {
			if c, err := Parse(data); err == nil {
				return c
			}
		}
	}
	// 2. Network.
	if data, err := cl.fetch(ctx, region); err == nil {
		if c, err := Parse(data); err == nil {
			if useCache {
				cl.writeCache(data)
			}
			return c
		}
	} else {
		cl.log("tbcpl: fetch failed, falling back: %v", err)
	}
	// 3. Stale cache (global only).
	if useCache {
		if data, err := os.ReadFile(cl.cachePath); err == nil {
			if c, err := Parse(data); err == nil {
				cl.log("tbcpl: using stale cache")
				return c
			}
		}
	}
	// 4. Embedded snapshot.
	cl.log("tbcpl: using embedded snapshot")
	c, _ := Parse(snapshotJSON)
	if c == nil {
		c = &Catalog{}
	}
	return c
}

// LoadMerged loads the global catalog and, if region is non-empty, overlays the
// region file (union by URL). Always returns a non-nil catalog.
func (cl *Client) LoadMerged(ctx context.Context, region string) *Catalog {
	global := cl.Load(ctx, "")
	if region == "" {
		return global
	}
	data, err := cl.fetch(ctx, region)
	if err != nil {
		cl.log("tbcpl: region %q fetch failed: %v", region, err)
		return global
	}
	regionCat, err := Parse(data)
	if err != nil {
		cl.log("tbcpl: region %q parse failed: %v", region, err)
		return global
	}
	seen := make(map[string]bool, len(global.Sites))
	for _, s := range global.Sites {
		seen[s.URL] = true
	}
	merged := &Catalog{Sites: global.Sites}
	for _, s := range regionCat.Sites {
		if !seen[s.URL] {
			merged.Sites = append(merged.Sites, s)
			seen[s.URL] = true
		}
	}
	return merged
}

func (cl *Client) readCacheIfFresh() ([]byte, bool) {
	fi, err := os.Stat(cl.cachePath)
	if err != nil || time.Since(fi.ModTime()) > cl.ttl {
		return nil, false
	}
	data, err := os.ReadFile(cl.cachePath)
	if err != nil {
		return nil, false
	}
	return data, true
}

// writeCache stores data at the cache path, creating its directory; a failure is logged and otherwise ignored.
func (cl *Client) writeCache(data []byte) {
	if err := os.MkdirAll(filepath.Dir(cl.cachePath), 0o755); err != nil {
		cl.log("tbcpl: cache dir: %v", err)
		return
	}
	if err := os.WriteFile(cl.cachePath, data, 0o644); err != nil {
		cl.log("tbcpl: cache write failed: %v", err)
	}
}

func (cl *Client) fetch(ctx context.Context, region string) ([]byte, error) {
	path := globalPath
	if region != "" {
		path = fmt.Sprintf(regionPathFmt, region)
	}
	url := bases[0] + path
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
		return nil, fmt.Errorf("tbcpl: http %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}
