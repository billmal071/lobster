package cmd

import (
	"fmt"

	"lobster/internal/catalog"
	"lobster/internal/media"
	"lobster/internal/provider"
)

// Providers match by title, which cannot tell a work from a same-titled remake without a year.
func identifyCatalogueRow(p provider.Provider, r media.SearchResult) (media.SearchResult, error) {
	if !r.FromCatalogue || r.Year != "" {
		return r, nil
	}
	w, r, err := datedCatalogueRow(p, r)
	if err != nil {
		return r, err
	}
	r.ProviderID = ""
	return w.ResolveRow(r), nil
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
	if catalog.MintsTMDBShapedIDs(p) {
		// The provider's own IDs are the catalogue's, so no title match, and
		// no year to tell remakes apart, is involved.
		// Dating is best effort: the direct ID stands without it, but a
		// year lets fallback recovery tell a remake from the work.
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
