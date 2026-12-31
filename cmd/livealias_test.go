package cmd

import (
	"context"
	"reflect"
	"testing"

	"lobster/internal/config"
	"lobster/internal/provider"
	"lobster/internal/tbcpl"
)

func TestDroppedCatalogSpellingKeepsItsKeyedRefResolving(t *testing.T) {
	configured := "http://LAN.example/list.m3u"
	catalog := "http://lan.example/list.m3u"
	merged, aliases := mergeLiveSources([]string{configured}, []string{catalog})
	if len(merged) != 1 || merged[0] != configured {
		t.Fatalf("merged = %v, want only the configured spelling", merged)
	}
	setLiveSourceAliases(aliases)
	t.Cleanup(func() { setLiveSourceAliases(nil) })

	chs := []provider.Channel{{Name: "News", TVGID: "n", Source: configured}}
	for _, minted := range []string{configured, catalog} {
		r := playRef{Title: "News", TVGID: "n", Source: displaySource(minted), SrcKey: sourceKey(minted)}
		if got := filterBySource(chs, r); len(got) != 1 {
			t.Fatalf("ref minted from %q matched %d channels, want 1", minted, len(got))
		}
		if !refSourceInFailedSources([]string{configured}, r) {
			t.Fatalf("ref minted from %q is not recognised as its source failing", minted)
		}
	}

	other := "http://other.example/list.m3u"
	r := playRef{Title: "News", TVGID: "n", Source: displaySource(other), SrcKey: sourceKey(other)}
	if got := filterBySource(chs, r); len(got) != 0 {
		t.Fatalf("ref for a different source matched %d channels, want 0", len(got))
	}
	if refSourceInFailedSources([]string{configured}, r) {
		t.Fatal("ref for a different source matched a failed source")
	}
}

func TestAliasesDoNotLeakAcrossDifferentSourcesWithTheSameHost(t *testing.T) {
	a := "http://lan.example/a.m3u"
	b := "http://lan.example/b.m3u"
	_, aliases := mergeLiveSources([]string{"http://LAN.example/a.m3u"}, []string{a})
	setLiveSourceAliases(aliases)
	t.Cleanup(func() { setLiveSourceAliases(nil) })

	chs := []provider.Channel{{Name: "News", TVGID: "n", Source: "http://LAN.example/a.m3u"}}
	r := playRef{Title: "News", TVGID: "n", Source: displaySource(b), SrcKey: sourceKey(b)}
	if got := filterBySource(chs, r); len(got) != 0 {
		t.Fatalf("ref for %q matched %d channels from another playlist, want 0", b, len(got))
	}
}

func lanAliasFixture(t *testing.T, cat *tbcpl.Catalog) {
	t.Helper()
	seedTBCPLCatalog(t, &config.Config{
		TBCPLFeed: true,
		LiveTV:    config.LiveTVConfig{Playlists: []string{"http://LAN.example/list.m3u"}},
	}, cat)
	t.Cleanup(func() { setLiveSourceAliases(nil) })
}

func TestLiveTVSourcesContextKeepsTheDroppedCatalogSpellingsRefResolving(t *testing.T) {
	catalogSpelling := "http://lan.example/list.m3u"
	lanAliasFixture(t, &tbcpl.Catalog{Sites: []tbcpl.Site{
		{URL: catalogSpelling, Category: "livetv", Enabled: true, Status: "trusted"},
	}})

	sources := liveTVSourcesContext(context.Background())
	if len(sources) != 1 || sources[0] != "http://LAN.example/list.m3u" {
		t.Fatalf("sources = %v, want only the configured spelling", sources)
	}
	chs := []provider.Channel{{Name: "News", TVGID: "n", Source: sources[0]}}
	r := playRef{Title: "News", TVGID: "n", Source: displaySource(catalogSpelling), SrcKey: sourceKey(catalogSpelling)}
	if got := filterBySource(chs, r); len(got) != 1 {
		t.Fatalf("ref minted from the dropped catalog spelling matched %d channels, want 1", len(got))
	}
}

func TestLiveTVSourcesContextClearsAliasesWhenTheCatalogHasNoDuplicates(t *testing.T) {
	catalogSpelling := "http://lan.example/list.m3u"
	lanAliasFixture(t, &tbcpl.Catalog{Sites: []tbcpl.Site{
		{URL: catalogSpelling, Category: "livetv", Enabled: true, Status: "trusted"},
	}})
	liveTVSourcesContext(context.Background())

	seedTBCPLCatalog(t, &config.Config{
		TBCPLFeed: true,
		LiveTV:    config.LiveTVConfig{Playlists: []string{"http://LAN.example/list.m3u"}},
	}, &tbcpl.Catalog{})
	liveTVSourcesContext(context.Background())

	chs := []provider.Channel{{Name: "News", TVGID: "n", Source: "http://LAN.example/list.m3u"}}
	r := playRef{Title: "News", TVGID: "n", Source: displaySource(catalogSpelling), SrcKey: sourceKey(catalogSpelling)}
	if got := filterBySource(chs, r); len(got) != 0 {
		t.Fatalf("stale alias survived a call with no duplicates: matched %d channels", len(got))
	}
}

func TestLiveTVSourcesContextClearsAliasesWhenTheCatalogIsUnavailable(t *testing.T) {
	catalogSpelling := "http://lan.example/list.m3u"
	lanAliasFixture(t, &tbcpl.Catalog{Sites: []tbcpl.Site{
		{URL: catalogSpelling, Category: "livetv", Enabled: true, Status: "trusted"},
	}})
	liveTVSourcesContext(context.Background())

	seedTBCPLCatalog(t, &config.Config{
		TBCPLFeed: true,
		LiveTV:    config.LiveTVConfig{Playlists: []string{"http://LAN.example/list.m3u"}},
	}, nil)
	liveTVSourcesContext(context.Background())

	chs := []provider.Channel{{Name: "News", TVGID: "n", Source: "http://LAN.example/list.m3u"}}
	r := playRef{Title: "News", TVGID: "n", Source: displaySource(catalogSpelling), SrcKey: sourceKey(catalogSpelling)}
	if got := filterBySource(chs, r); len(got) != 0 {
		t.Fatalf("stale alias survived a call with no catalog: matched %d channels", len(got))
	}
}

func TestKeylessRefMintedFromTheDroppedSpellingStillResolves(t *testing.T) {
	configured := "http://LAN.example/list.m3u"
	catalog := "http://lan.example/list.m3u"
	_, aliases := mergeLiveSources([]string{configured}, []string{catalog})
	setLiveSourceAliases(aliases)
	t.Cleanup(func() { setLiveSourceAliases(nil) })

	chs := []provider.Channel{{Name: "News", TVGID: "n", Source: configured}}
	r := playRef{Title: "News", TVGID: "n", Source: displaySource(catalog)}
	if got := filterBySource(chs, r); len(got) != 1 {
		t.Fatalf("keyless ref from the dropped spelling matched %d channels, want 1", len(got))
	}
	if !refSourceInFailedSources([]string{configured}, r) {
		t.Fatal("keyless ref from the dropped spelling is not attributed to its failed source")
	}
	other := playRef{Title: "News", TVGID: "n", Source: displaySource("http://other.example/list.m3u")}
	if got := filterBySource(chs, other); len(got) != 0 {
		t.Fatalf("keyless ref for another source matched %d channels, want 0", len(got))
	}
}

func TestARetainedConfiguredSpellingIsNeverRegisteredAsAnAlias(t *testing.T) {
	upper := "http://LAN.example/list.m3u"
	lower := "http://lan.example/list.m3u"
	merged, aliases := mergeLiveSources([]string{upper, lower}, []string{lower})
	if len(merged) != 2 {
		t.Fatalf("merged = %v, want both configured spellings kept", merged)
	}
	if len(aliases) != 0 {
		t.Fatalf("aliases = %v, want none: the catalog spelling is itself a retained configured source", aliases)
	}
	if _, single := mergeLiveSources([]string{lower}, []string{lower}); len(single) != 0 {
		t.Fatalf("aliases = %v, want none for a catalog entry identical to a configured source", single)
	}
	setLiveSourceAliases(aliases)
	t.Cleanup(func() { setLiveSourceAliases(nil) })

	chs := []provider.Channel{
		{Name: "News", TVGID: "n", Source: upper},
		{Name: "News", TVGID: "n", Source: lower},
	}
	r := playRef{Title: "News", TVGID: "n", Source: displaySource(lower), SrcKey: sourceKey(lower)}
	got := filterBySource(chs, r)
	if len(got) != 1 || got[0].Source != lower {
		t.Fatalf("ref minted from the lowercase spelling matched %+v, want only the lowercase source", got)
	}
}

func TestADroppedSpellingIsNotAttributedToEveryConfiguredCaseVariant(t *testing.T) {
	upper := "http://LAN.example/list.m3u"
	lower := "http://lan.example/list.m3u"
	catalog := "http://Lan.example/list.m3u"
	_, aliases := mergeLiveSources([]string{upper, lower}, []string{catalog})
	setLiveSourceAliases(aliases)
	t.Cleanup(func() { setLiveSourceAliases(nil) })

	chs := []provider.Channel{
		{Name: "News", TVGID: "n", Source: upper},
		{Name: "News", TVGID: "n", Source: lower},
	}
	for _, r := range []playRef{
		{Title: "News", TVGID: "n", Source: displaySource(catalog), SrcKey: sourceKey(catalog)},
		{Title: "News", TVGID: "n", Source: displaySource(catalog)},
	} {
		if got := filterBySource(chs, r); len(got) != 0 {
			t.Fatalf("ref %+v from an ambiguous dropped spelling matched %d channels, want 0 (re-mint required)", r, len(got))
		}
	}
}

func TestMergeLiveSourcesRecordsEachDroppedSpellingOnceInCatalogOrder(t *testing.T) {
	configured := "http://LAN.example/list.m3u"
	catalog := []string{
		"http://lan.example/list.m3u",
		"http://Lan.example/list.m3u",
		"http://lan.example/list.m3u",
		"http://other.example/list.m3u",
		"http://Lan.example/list.m3u",
	}
	merged, aliases := mergeLiveSources([]string{configured}, catalog)
	if want := []string{configured, "http://other.example/list.m3u"}; !reflect.DeepEqual(merged, want) {
		t.Fatalf("merged = %v, want %v", merged, want)
	}
	want := map[string][]string{configured: {"http://lan.example/list.m3u", "http://Lan.example/list.m3u"}}
	if !reflect.DeepEqual(aliases, want) {
		t.Fatalf("aliases = %v, want %v", aliases, want)
	}
}

func TestMergeLiveSourcesKeepsACatalogHostThatOnlyLowercasesToAConfiguredOne(t *testing.T) {
	configured := "https://İ.example/list.m3u"
	catalog := "https://i.example/list.m3u"
	merged, aliases := mergeLiveSources([]string{configured}, []string{catalog})
	if want := []string{configured, catalog}; !reflect.DeepEqual(merged, want) {
		t.Fatalf("merged = %v, want both: the transport dials different hosts for them", merged)
	}
	if len(aliases) != 0 {
		t.Fatalf("aliases = %v, want none", aliases)
	}
}

func TestLiveTVSourcesContextListsARepeatedConfiguredPlaylistOnce(t *testing.T) {
	upper := "http://LAN.example/list.m3u"
	lower := "http://lan.example/list.m3u"
	other := "http://other.example/list.m3u"
	catalogSpelling := "http://Lan.example/list.m3u"
	for _, tc := range []struct {
		name       string
		configured []string
		catalog    *tbcpl.Catalog
		want       []string
		minted     string
	}{
		{
			name:       "catalog drops a duplicate spelling",
			configured: []string{upper, other, upper},
			catalog: &tbcpl.Catalog{Sites: []tbcpl.Site{
				{URL: lower, Category: "livetv", Enabled: true, Status: "trusted"},
			}},
			want:   []string{upper, other},
			minted: lower,
		},
		{
			name:       "no catalog",
			configured: []string{upper, other, upper},
			want:       []string{upper, other},
			minted:     upper,
		},
		{
			name:       "distinct configured spellings are both kept",
			configured: []string{upper, lower, upper, lower},
			catalog: &tbcpl.Catalog{Sites: []tbcpl.Site{
				{URL: catalogSpelling, Category: "livetv", Enabled: true, Status: "trusted"},
			}},
			want:   []string{upper, lower},
			minted: lower,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedTBCPLCatalog(t, &config.Config{
				TBCPLFeed: true,
				LiveTV:    config.LiveTVConfig{Playlists: tc.configured},
			}, tc.catalog)
			t.Cleanup(func() { setLiveSourceAliases(nil) })

			sources := liveTVSourcesContext(context.Background())
			if !reflect.DeepEqual(sources, tc.want) {
				t.Errorf("sources = %v, want %v", sources, tc.want)
			}
			var chs []provider.Channel
			for _, s := range sources {
				chs = append(chs, provider.Channel{Name: "News", TVGID: "n", Source: s})
			}
			r := playRef{Title: "News", TVGID: "n", Source: displaySource(tc.minted), SrcKey: sourceKey(tc.minted)}
			if got := filterBySource(chs, r); len(got) != 1 {
				t.Fatalf("ref minted from %q matched %d channels, want 1", tc.minted, len(got))
			}
		})
	}
}
