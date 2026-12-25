package tbcpl

import (
	"context"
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
