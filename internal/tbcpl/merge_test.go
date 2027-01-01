package tbcpl

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

const oneShows = "https://www.1shows.org/"

const regionDisablesOneShows = `{"categories":[{"id":"movies","name":"M","sites":[
	{"name":"1Shows","url":"https://www.1shows.org/","enabled":false,"status":"trusted"}]}]}`

func serveLists(t *testing.T, global, region string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Region-Links/links.US.json":
			w.Write([]byte(region))
		case r.URL.Path == "/links.json" && global != "":
			w.Write([]byte(global))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	useBases(t, srv.URL)
}

func eligible(cat *Catalog, url string) bool {
	for _, s := range cat.EligibleSites(true) {
		if s.URL == url {
			return true
		}
	}
	return false
}

func TestSnapshotListsOneShowsAsEligible(t *testing.T) {
	cat, err := Parse(snapshotJSON)
	if err != nil {
		t.Fatal(err)
	}
	if !eligible(cat, oneShows) {
		t.Fatalf("the snapshot no longer lists %s as enabled; the merge tests below need an enabled snapshot site", oneShows)
	}
}

func TestLoadMergedRegionDisableBeatsTheSnapshotAfterAnOverAgeCache(t *testing.T) {
	serveLists(t, "", regionDisablesOneShows)
	cache := writeAgedCache(t, altJSON, 31*24*time.Hour)
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if cat.DroppedCache == nil {
		t.Fatal("global list did not come from the snapshot")
	}
	if eligible(cat, oneShows) {
		t.Fatalf("%s stays eligible though the region list disables it", oneShows)
	}
}

func TestLoadMergedRegionDisableBeatsTheSnapshotWithNoCache(t *testing.T) {
	serveLists(t, "", regionDisablesOneShows)
	cache := filepath.Join(t.TempDir(), "none.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if eligible(cat, oneShows) {
		t.Fatalf("%s stays eligible though the region list disables it", oneShows)
	}
}

func TestLoadMergedRegionDisableBeatsAFetchedGlobalList(t *testing.T) {
	serveLists(t, sampleJSON, regionDisablesOneShows)
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if eligible(cat, oneShows) {
		t.Fatalf("%s stays eligible though the region list disables it", oneShows)
	}
	if !eligible(cat, "https://meowtv.ru/") {
		t.Fatal("a site the region list does not name lost its eligibility")
	}
}

func TestLoadMergedRegionDisableCoversEveryCategoryOfTheURL(t *testing.T) {
	global := `{"categories":[
		{"id":"movies","name":"M","sites":[{"name":"A","url":"https://www.1shows.org/","enabled":true,"status":"trusted"}]},
		{"id":"anime","name":"A","sites":[{"name":"A","url":"https://www.1shows.org/","enabled":true,"status":"trusted"}]}]}`
	serveLists(t, global, regionDisablesOneShows)
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if eligible(cat, oneShows) {
		t.Fatalf("%s stays eligible in a second category: %+v", oneShows, cat.Sites)
	}
	if len(cat.Sites) != 2 {
		t.Fatalf("merge changed the entry count: %+v", cat.Sites)
	}
}

func TestLoadMergedGlobalDisableBeatsARegionEnable(t *testing.T) {
	region := `{"categories":[{"id":"livetv","name":"L","sites":[
		{"name":"Disabled","url":"https://nope.example/","enabled":true,"status":"trusted"}]}]}`
	serveLists(t, sampleJSON, region)
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if eligible(cat, "https://nope.example/") {
		t.Fatal("a region record re-enabled a site the global list disables")
	}
}

func TestLoadMergedDuplicateRegionRecordsDisableInEitherOrder(t *testing.T) {
	const dup = "https://dup.example/"
	on := `{"name":"Dup","url":"https://dup.example/","enabled":true,"status":"trusted"}`
	off := `{"name":"Dup","url":"https://dup.example/","enabled":false,"status":"trusted"}`
	for name, order := range map[string][2]string{"enabled first": {on, off}, "disabled first": {off, on}} {
		t.Run(name, func(t *testing.T) {
			region := `{"categories":[
				{"id":"movies","name":"M","sites":[` + order[0] + `]},
				{"id":"anime","name":"A","sites":[` + order[1] + `]}]}`
			serveLists(t, sampleJSON, region)
			cache := filepath.Join(t.TempDir(), "c.json")
			cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
			if !hasSite(cat, dup) {
				t.Fatalf("region-only site not merged: %+v", cat.Sites)
			}
			if eligible(cat, dup) {
				t.Fatalf("%s is eligible though one region record disables it", dup)
			}
		})
	}
}

func TestLoadMergedKeepsAnEnabledRegionOnlySiteEligible(t *testing.T) {
	serveLists(t, sampleJSON, altJSON)
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if !eligible(cat, "https://alt.example/") {
		t.Fatal("an enabled region-only site is not eligible")
	}
}

func oneSiteList(url string, enabled bool) string {
	b, err := json.Marshal(map[string]any{"categories": []any{map[string]any{"id": "movies", "name": "M", "sites": []any{
		map[string]any{"name": "S", "url": url, "enabled": enabled, "status": "trusted"},
		map[string]any{"name": "Other", "url": "https://other.example/", "enabled": true, "status": "trusted"},
	}}}})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestLoadMergedRegionDisableMatchesOtherSpellingsOfTheSite(t *testing.T) {
	spellings := map[string]string{
		"no trailing slash":    "https://www.1shows.org",
		"http":                 "http://www.1shows.org/",
		"upper-case host":      "https://WWW.1shows.org/",
		"explicit :443":        "https://www.1shows.org:443/",
		"http on explicit :80": "http://www.1shows.org:80",
		"upper-case scheme":    "HTTPS://www.1shows.org/",
		"fragment":             "https://www.1shows.org/#top",
	}
	for name, regionURL := range spellings {
		t.Run(name, func(t *testing.T) {
			serveLists(t, "", oneSiteList(regionURL, false))
			cache := filepath.Join(t.TempDir(), "none.json")
			cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
			if eligible(cat, oneShows) {
				t.Fatalf("%s stays eligible though the region list disables %s", oneShows, regionURL)
			}
		})
	}
}

func TestLoadMergedRegionDisableLeavesADifferentSiteAlone(t *testing.T) {
	cases := map[string][2]string{
		"other host":          {"https://www.1shows.org/", "https://1shows.org/"},
		"host suffix":         {"https://www.1shows.org/", "https://www.1shows.org.example/"},
		"deeper path":         {"https://www.1shows.org/", "https://www.1shows.org/home"},
		"path case":           {"https://site.example/Live", "https://site.example/live"},
		"https port on http":  {"https://h.example/", "http://h.example:443/"},
		"http port on https":  {"http://h.example/", "https://h.example:80/"},
		"other credentials":   {"https://u1:p1@iptv.example/list.m3u", "https://u2:p2@iptv.example/list.m3u"},
		"other password":      {"https://u1:p1@iptv.example/list.m3u", "https://u1:p2@iptv.example/list.m3u"},
		"added credentials":   {"https://www.1shows.org/", "https://user@www.1shows.org/"},
		"dropped credentials": {"https://u1:p1@iptv.example/list.m3u", "https://iptv.example/list.m3u"},
		"empty query added":   {"https://h.example/live", "https://h.example/live?"},
		"empty query dropped": {"https://h.example/live?", "https://h.example/live#x"},
		"other port":          {"https://www.1shows.org/", "https://www.1shows.org:8443/"},
		"other query":         {"https://host.example/get.php?username=a", "https://host.example/get.php?username=b"},
		"empty URL":           {"https://www.1shows.org/", ""},
		"unparseable URL":     {"https://www.1shows.org/", "https://[::1/"},
		"no host":             {"https://www.1shows.org/", "/"},
		"schemeless":          {"https://www.1shows.org/", "www.1shows.org"},
		"empty vs schemeless": {"www.1shows.org", ""},
		"unparseable vs host": {"https://%zz/", "https://www.1shows.org/"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			serveLists(t, oneSiteList(tc[0], true), oneSiteList(tc[1], false))
			cache := filepath.Join(t.TempDir(), "c.json")
			cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
			if !eligible(cat, tc[0]) {
				t.Fatalf("%q lost its eligibility to a region disable of %q", tc[0], tc[1])
			}
			if !eligible(cat, "https://other.example/") {
				t.Fatalf("a region disable of %q disabled an unrelated site", tc[1])
			}
		})
	}
}

func TestLoadMergedRegionDisableMatchesAnUnparseableURLExactly(t *testing.T) {
	for _, url := range []string{"", "https://[::1/", "www.1shows.org"} {
		t.Run(url, func(t *testing.T) {
			serveLists(t, oneSiteList(url, true), oneSiteList(url, false))
			cache := filepath.Join(t.TempDir(), "c.json")
			cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
			if eligible(cat, url) {
				t.Fatalf("%q stays eligible though the region list disables the same string", url)
			}
		})
	}
}

func TestLoadMergedGlobalDisableBeatsARegionEnableInAnotherSpelling(t *testing.T) {
	const respelled = "http://WWW.1shows.org"
	serveLists(t, oneSiteList(oneShows, false), oneSiteList(respelled, true))
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if eligible(cat, respelled) || eligible(cat, oneShows) {
		t.Fatalf("a respelled region record re-enabled a site the global list disables: %+v", cat.Sites)
	}
}

func TestLoadMergedKeepsARespelledRegionSiteAsItsOwnEntry(t *testing.T) {
	const respelled = "http://www.1shows.org/"
	serveLists(t, oneSiteList(oneShows, true), oneSiteList(respelled, true))
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if !eligible(cat, respelled) || !eligible(cat, oneShows) {
		t.Fatalf("an enabled respelling was dropped from the merge: %+v", cat.Sites)
	}
}

func TestLoadMergedRegionDisableMatchesTheSameCredentialsInAnotherSpelling(t *testing.T) {
	const listed = "https://u1:p1@iptv.example/list.m3u"
	serveLists(t, oneSiteList(listed, true), oneSiteList("HTTP://u1:p1@IPTV.example:80/list.m3u/#x", false))
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if eligible(cat, listed) {
		t.Fatalf("%s stays eligible though the region list disables it with the same credentials", listed)
	}
}

func TestLoadMergedLeavesGlobalEntriesAsTheGlobalListHasThem(t *testing.T) {
	global := `{"categories":[{"id":"movies","name":"M","sites":[
		{"name":"X","url":"https://x.example/","enabled":false,"status":"trusted"},
		{"name":"X","url":"http://x.example","enabled":true,"status":"trusted"}]}]}`
	serveLists(t, global, altJSON)
	cache := filepath.Join(t.TempDir(), "c.json")
	cl := NewClient(cache, time.Hour, nil, nil)
	withRegion := eligible(cl.LoadMerged(context.Background(), "US"), "http://x.example")
	withoutRegion := eligible(cl.LoadMerged(context.Background(), ""), "http://x.example")
	if !withRegion || !withoutRegion {
		t.Fatalf("eligible with a region = %v, without = %v; want the global list's own entry kept in both", withRegion, withoutRegion)
	}
}

func TestLoadMergedRegionDisableMatchesAnEmptyQueryInAnotherSpelling(t *testing.T) {
	const listed = "https://h.example/live?"
	serveLists(t, oneSiteList(listed, true), oneSiteList("HTTP://H.example/live/?#frag", false))
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if eligible(cat, listed) {
		t.Fatalf("%s stays eligible though the region list disables it with the same empty query", listed)
	}
}
