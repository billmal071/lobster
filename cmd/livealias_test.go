package cmd

import (
	"testing"

	"lobster/internal/provider"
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
