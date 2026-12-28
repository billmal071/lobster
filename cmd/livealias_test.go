package cmd

import (
	"context"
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
