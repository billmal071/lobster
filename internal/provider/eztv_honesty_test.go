package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEZTVGapErrorsAreCatalogueVerdicts(t *testing.T) {
	p := eztvServeBody(t, eztvEpisodesBody([2]int{5, 1}, [2]int{5, 3}, [2]int{7, 1}))
	eps, err := p.GetEpisodes("eztv/1", "5")
	var epNums []int
	for _, e := range eps {
		epNums = append(epNums, e.Number)
	}
	if !reflect.DeepEqual(epNums, []int{1, 3}) || !IsCatalogueGap(err) {
		t.Errorf("GetEpisodes = %v, err = %v; want [1 3] with a catalogue-gap error", epNums, err)
	}
	seasons, err := p.GetSeasons("eztv/1")
	var seasonNums []int
	for _, s := range seasons {
		seasonNums = append(seasonNums, s.Number)
	}
	if !reflect.DeepEqual(seasonNums, []int{5, 7}) || !IsCatalogueGap(err) {
		t.Errorf("GetSeasons = %v, err = %v; want [5 7] with a catalogue-gap error", seasonNums, err)
	}
}

func TestEZTVPartialFetchErrorIsNotACatalogueVerdict(t *testing.T) {
	var hits int32
	eztvPagedServer(t, &hits, true, 2, 5)
	_, err := NewEZTV().GetEpisodes("eztv/1", "1")
	if !errors.Is(err, ErrIncompleteEpisodeList) || errors.Is(err, ErrNotCarried) {
		t.Fatalf("err = %v, want incomplete without ErrNotCarried: page 2 never loaded", err)
	}
}

func TestEZTVCarriesEpisodeMakesNoClaimOnAPartiallyFetchedCatalogue(t *testing.T) {
	var hits int32
	eztvPagedServer(t, &hits, true, 2, 5)
	e := NewEZTV()
	err := e.CarriesEpisode("eztv/1", 1, 120)
	if err == nil || errors.Is(err, ErrNotCarried) {
		t.Fatalf("err = %v, want a lookup error: page 2 failed, so S01E120 may be on it", err)
	}
	if _, err := e.GetServers("eztv/1", "1x120"); errors.Is(err, ErrNotCarried) {
		t.Errorf("GetServers err = %v, must not claim ErrNotCarried on a partial catalogue", err)
	}
}

func TestEZTVCarriesEpisodeDoesNotRewalkAfterAPartialFetch(t *testing.T) {
	var hits int32
	eztvPagedServer(t, &hits, true, 2, 5)
	e := NewEZTV()
	_, _ = e.GetServers("eztv/1", "1x120")
	before := atomic.LoadInt32(&hits)
	_ = e.CarriesEpisode("eztv/1", 1, 120)
	if got := atomic.LoadInt32(&hits); got != before {
		t.Fatalf("API calls %d -> %d, want CarriesEpisode to reuse what the failed walk learned", before, got)
	}
}

func TestEZTVCarriesEpisodeMakesNoClaimOnACatalogueCutAtThePageLimit(t *testing.T) {
	var hits int32
	eztvPagedServer(t, &hits, false, 0, eztvMaxPages+5)
	err := NewEZTV().CarriesEpisode("eztv/1", 2, 1)
	if err == nil || errors.Is(err, ErrNotCarried) {
		t.Fatalf("err = %v, want a lookup error: the walk was cut at the page cap", err)
	}
}

func TestEZTVReleaseWithoutAMagnetIsUnknownNotAbsent(t *testing.T) {
	body := `{"torrents_count":1,"limit":100,"page":1,"torrents":[{"id":1,"filename":"S.S01E01.mkv","magnet_url":"","season":"1","episode":"1","seeds":5}]}`
	err := eztvServeBody(t, body).CarriesEpisode("eztv/1", 1, 1)
	if err == nil || errors.Is(err, ErrNotCarried) {
		t.Fatalf("err = %v, want a lookup error: EZTV lists the release, it just has no magnet", err)
	}
}

func TestEZTVDateNumberedSeasonIsNotGapChecked(t *testing.T) {
	p := eztvServeBody(t, eztvEpisodesBody([2]int{2025, 107}, [2]int{2025, 108}))
	if _, err := p.GetEpisodes("eztv/1", "2025"); err != nil {
		t.Fatalf("err = %v, want nil: season 2025 numbers its episodes by date, not from 1", err)
	}
}

const eztvFiveShowsTMDB = `{"results":[
{"id":11,"name":"A","media_type":"tv"},{"id":12,"name":"B","media_type":"tv"},
{"id":13,"name":"C","media_type":"tv"},{"id":14,"name":"D","media_type":"tv"},
{"id":15,"name":"E","media_type":"tv"}]}`

func eztvFiveShowServer(t *testing.T, delay time.Duration, hang bool, inflight, peak *int32) (*EZTV, *sync.Map) {
	return eztvFiveShowServerGated(t, delay, hang, nil, inflight, peak)
}

func eztvFiveShowServerGated(t *testing.T, delay time.Duration, hang bool, gate func(), inflight, peak *int32) (*EZTV, *sync.Map) {
	t.Helper()
	perID := &sync.Map{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search/multi":
			fmt.Fprint(w, eztvFiveShowsTMDB)
		case strings.HasPrefix(r.URL.Path, "/tv/"):
			fmt.Fprintf(w, `imdb.com/title/tt10000%s`, strings.TrimPrefix(r.URL.Path, "/tv/"))
		case r.URL.Path == "/api/get-torrents":
			id := r.URL.Query().Get("imdb_id")
			c, _ := perID.LoadOrStore(id, new(int32))
			atomic.AddInt32(c.(*int32), 1)
			n := atomic.AddInt32(inflight, 1)
			for {
				old := atomic.LoadInt32(peak)
				if n <= old || atomic.CompareAndSwapInt32(peak, old, n) {
					break
				}
			}
			defer atomic.AddInt32(inflight, -1)
			if hang {
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
				}
				return
			}
			if gate != nil {
				gate()
			} else {
				time.Sleep(delay)
			}
			fmt.Fprint(w, eztvEpisodesBody([2]int{1, 1}))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	p := NewEZTV().AsPrimary()
	p.SetBaseURLs(srv.URL, srv.URL)
	return p, perID
}

func eztvHitsFor(perID *sync.Map, id string) int32 {
	c, ok := perID.Load(id)
	if !ok {
		return 0
	}
	return atomic.LoadInt32(c.(*int32))
}

func TestEZTVProbeRunsAtMostThreeAtATime(t *testing.T) {
	var inflight, peak int32
	entered := make(chan struct{}, 5)
	release := make(chan struct{})
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }
	gate := func() {
		entered <- struct{}{}
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}
	p, _ := eztvFiveShowServerGated(t, 0, false, gate, &inflight, &peak)
	t.Cleanup(releaseAll)
	type outcome struct {
		n   int
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := p.Search("show")
		done <- outcome{len(res), err}
	}()
	for i := 0; i < 3; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatalf("only %d probes in flight at once, want 3", i)
		}
	}
	select {
	case <-entered:
		t.Fatal("a fourth probe started while three were in flight")
	case <-time.After(100 * time.Millisecond):
	}
	releaseAll()
	select {
	case o := <-done:
		if o.err != nil || o.n != 5 {
			t.Fatalf("results = %d, err = %v, want all 5", o.n, o.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("search did not finish after the probes were released")
	}
	if got := atomic.LoadInt32(&peak); got != 3 {
		t.Fatalf("peak concurrent probes = %d, want 3", got)
	}
}

func TestEZTVProbeCacheExpires(t *testing.T) {
	var inflight, peak int32
	p, perID := eztvFiveShowServer(t, 0, false, &inflight, &peak)
	now := time.Now()
	p.now = func() time.Time { return now }
	eztvResultIDs(t, p)
	eztvResultIDs(t, p)
	if got := eztvHitsFor(perID, "1000011"); got != 1 {
		t.Fatalf("probes for a fresh entry = %d, want 1", got)
	}
	now = now.Add(eztvCacheTTL + time.Second)
	eztvResultIDs(t, p)
	if got := eztvHitsFor(perID, "1000011"); got != 2 {
		t.Fatalf("probes after the TTL = %d, want 2: the cache must expire", got)
	}
}

func TestEZTVProbeUsesAnAlreadyFetchedCatalogue(t *testing.T) {
	var inflight, peak int32
	p, perID := eztvFiveShowServer(t, 0, false, &inflight, &peak)
	if _, err := p.GetSeasons("eztv/1000012"); err != nil {
		t.Fatal(err)
	}
	before := eztvHitsFor(perID, "1000012")
	eztvResultIDs(t, p)
	if got := eztvHitsFor(perID, "1000012"); got != before {
		t.Fatalf("API calls for a show whose catalogue is cached went %d -> %d, want no probe", before, got)
	}
}

func TestEZTVProbeTimesOutAndFailsOpen(t *testing.T) {
	old := eztvProbeTimeout
	eztvProbeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { eztvProbeTimeout = old })
	var inflight, peak int32
	p, _ := eztvFiveShowServer(t, 0, true, &inflight, &peak)
	probes := &eztvProbeCounter{rt: p.client.Transport}
	p.client.Transport = probes
	start := time.Now()
	ids := eztvResultIDs(t, p)
	if len(ids) != 5 {
		t.Fatalf("ids = %v, want all 5 kept when every probe times out", ids)
	}
	for _, id := range ids {
		if got := probes.attemptsFor(strings.TrimPrefix(id, "eztv/")); got != 1 {
			t.Fatalf("probes for %s = %d, want 1: each candidate must be probed before it is kept", id, got)
		}
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("search took %s, want it bounded by the probe timeout", took)
	}
}

type eztvProbeCounter struct {
	rt      http.RoundTripper
	mu      sync.Mutex
	perIMDB map[string]int
}

func (c *eztvProbeCounter) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/api/get-torrents" {
		c.mu.Lock()
		if c.perIMDB == nil {
			c.perIMDB = map[string]int{}
		}
		c.perIMDB[r.URL.Query().Get("imdb_id")]++
		c.mu.Unlock()
	}
	return c.rt.RoundTrip(r)
}

func (c *eztvProbeCounter) attemptsFor(imdb string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.perIMDB[imdb]
}

func TestEZTVCarriesEpisodeConfirmsWhatAFailedWalkAlreadySaw(t *testing.T) {
	var hits int32
	eztvPagedServer(t, &hits, true, 2, 5)
	e := NewEZTV()
	_, _ = e.GetServers("eztv/1", "1x120")
	if err := e.CarriesEpisode("eztv/1", 1, 1); err != nil {
		t.Fatalf("seen episode: err = %v, want nil: page 1 listed S01E01 with a magnet", err)
	}
	err := e.CarriesEpisode("eztv/1", 1, 120)
	if err == nil || errors.Is(err, ErrNotCarried) {
		t.Fatalf("unseen episode: err = %v, want a lookup error: page 2 failed", err)
	}
}

func TestEZTVLateFailedWalkDoesNotOverrideACompleteCatalogue(t *testing.T) {
	e := NewEZTV()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			var ts []string
			for i := 0; i < eztvPageSize; i++ {
				ts = append(ts, fmt.Sprintf(`{"id":%d,"filename":"S.S01E01.mkv","magnet_url":"magnet:?xt=urn:btih:x","season":"1","episode":"1","seeds":1}`, i))
			}
			fmt.Fprintf(w, `{"torrents_count":999,"torrents":[%s]}`, strings.Join(ts, ","))
			return
		}
		e.mu.Lock()
		e.shows["1"] = eztvCachedShow{torrents: []eztvTorrent{{Season: 1, Episode: 1, MagnetURL: "magnet:?xt=urn:btih:x"}}, fetched: e.now()}
		e.mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	old := eztvBase
	eztvBase = srv.URL
	t.Cleanup(func() { eztvBase = old })

	_, _ = e.GetServers("eztv/1", "1x1")
	if err := e.CarriesEpisode("eztv/1", 1, 120); !errors.Is(err, ErrNotCarried) {
		t.Fatalf("err = %v, want ErrNotCarried from the complete catalogue another walk stored", err)
	}
}

func TestEZTVAbsenceMessageIsScopedToStandaloneReleases(t *testing.T) {
	p := eztvServeBody(t, eztvEpisodesBody([2]int{5, 1}))
	err := p.CarriesEpisode("eztv/1", 5, 4)
	if !errors.Is(err, ErrNotCarried) {
		t.Fatalf("err = %v, want ErrNotCarried", err)
	}
	if !strings.Contains(err.Error(), "no standalone release") {
		t.Errorf("err = %q, want it to say no standalone release was found: a season pack may hold the episode", err)
	}
}

func TestEZTVAWalkThatNeverFetchedIsNotAbsence(t *testing.T) {
	var hits int32
	eztvPagedServer(t, &hits, true, 0, 0)
	old := eztvBudget
	eztvBudget = -time.Second
	t.Cleanup(func() { eztvBudget = old })
	_, err := NewEZTV().GetSeasons("eztv/1")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNotCarried) {
		t.Fatalf("err = %v, want the context error: no page was fetched, so nothing was learned about the show", err)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("page requests = %d, want 0 once the budget has run out", got)
	}
}

func TestEZTVAnEmptyFetchedCatalogueIsStillNotCarried(t *testing.T) {
	p := eztvServeBody(t, `{"torrents_count":0,"limit":100,"page":1}`)
	if _, err := p.GetSeasons("eztv/1"); !errors.Is(err, ErrNotCarried) {
		t.Fatalf("err = %v, want ErrNotCarried: a response arrived and held nothing", err)
	}
}

func TestEZTVEmptyCatalogueDropsThePrefixAnEarlierFailedWalkFetched(t *testing.T) {
	var emptied atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if emptied.Load() {
			fmt.Fprint(w, `{"torrents_count":0}`)
			return
		}
		if r.URL.Query().Get("page") != "1" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"torrents_count": 999, "torrents": eztvTestTorrents(eztvPageSize)})
	}))
	t.Cleanup(srv.Close)
	old := eztvBase
	eztvBase = srv.URL
	t.Cleanup(func() { eztvBase = old })

	e := NewEZTV()
	if _, err := e.torrents("eztv/1"); err != nil {
		t.Fatalf("first walk: %v, want the page-1 prefix", err)
	}
	emptied.Store(true)
	if _, err := e.torrents("eztv/1"); !errors.Is(err, ErrNotCarried) {
		t.Fatalf("second walk: err = %v, want ErrNotCarried from the empty catalogue", err)
	}
	if err := e.CarriesEpisode("eztv/1", 1, 1); !errors.Is(err, ErrNotCarried) {
		t.Errorf("CarriesEpisode(S01E01) = %v, want ErrNotCarried: the catalogue is now empty", err)
	}
	e.mu.Lock()
	held := e.heldFreshLocked("1")
	e.mu.Unlock()
	if held {
		t.Error("heldFreshLocked = true, want false once the catalogue came back empty")
	}
}
