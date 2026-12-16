package cmd

import (
	"fmt"

	"lobster/internal/catalog"
	"lobster/internal/media"
	"lobster/internal/provider"
)

func identifyCatalogueRow(p provider.Provider, r media.SearchResult) (media.SearchResult, error) {
	if !r.FromCatalogue {
		return r, nil
	}
	if r.Year == "" || (r.CallID() == "" && !r.Unresolved) {
		w, dated, err := datedCatalogueRow(p, r)
		if err != nil {
			return dated, err
		}
		dated.ProviderID = ""
		r = w.ResolveRow(dated)
	}
	return creditMintedID(p, r), nil
}

func creditMintedID(p provider.Provider, r media.SearchResult) media.SearchResult {
	if w, ok := p.(*catalog.Provider); ok {
		p = w.Unwrap()
	}
	if r.Provider == "" && r.ProviderID == r.ID && provider.MintsTMDBShapedIDs(p) {
		r.Provider = searchProviderBase(p)
	}
	return r
}

func identifyRefRow(p provider.Provider, r playRef, sel media.SearchResult) (playRef, media.SearchResult, error) {
	if !sel.FromCatalogue {
		return r, sel, nil
	}
	identified, err := identifyCatalogueRow(p, sel)
	if err != nil {
		return r, sel, err
	}
	r.Year = identified.Year
	return r, identified, nil
}

func datedCatalogueRow(p provider.Provider, r media.SearchResult) (*catalog.Provider, media.SearchResult, error) {
	outer, wrapped := p.(*catalog.Provider)
	if wrapped {
		p = outer.Unwrap()
	}
	w := catalog.Wrap(p, configuredCatalogClient(), catalog.General)
	if !r.FromCatalogue || r.Year != "" {
		return w, r, nil
	}
	if provider.MintsTMDBShapedIDs(p) {
		return w, w.Dated(r), nil
	}
	if wrapped {
		r = outer.Dated(r)
	}
	if r.Year == "" {
		r = w.Dated(r)
	}
	if r.Year == "" {
		return w, r, fmt.Errorf("cannot tell which %q to play: the TMDB catalogue gives no release year for %s", r.Title, r.ID)
	}
	return w, r, nil
}

func configuredCatalogClient() *catalog.Client {
	if cfg == nil {
		return nil
	}
	return newCatalogClient(cfg.TMDBAPIKey)
}
