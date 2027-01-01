package cmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"lobster/internal/config"
	"lobster/internal/media"
	"lobster/internal/provider"
)

// playRef is everything needed to replay a selection the user confirmed.
//
// An ID alone is not enough. media.SearchResult.ID is provider-specific
// (internal/media/types.go), and the resolver re-searches by title on every
// fallback provider — resolveWithProvider calls p.Search(req.Title), and its
// doc comment states that IDs are not portable across providers. Without Title
// and Year the provider is asked to Search("") and ranking collapses, which
// does not fail loudly: it plays the wrong film.
//
// Base names the provider that supplied the ID, as the base token that selects
// it (cmd/providerbase.go), or is empty when no base value selects that
// provider at all. It is carried because the primary provider is
// flag/config-selected and IDs are not portable between providers — an ID
// found on YTS is meaningless to MovieBox — so replaying the source that
// produced the ID is a far better starting point than whatever happens to be
// configured later.
//
// It is per-row, not per-run. find searches the primary provider *and* the
// fallback chain (gatherSearchResults, cmd/multisearch.go), so one response
// can carry rows from several providers; each row is stamped with its own
// producer (refBaseFor, cmd/find.go). Merged rows are attributed to whichever
// entry's ID survived deduplication, because it is the ID that Base explains:
// deduplicateResults pins the first arrival's ID and pins its attribution
// alongside it.
//
// IDFromBase records that Base names the provider that issued ID. find and
// the season/episode prompt set it whenever they stamp a Base. Refs minted
// before it existed lack it, and their Base may be the configured base rather
// than the ID's producer, so searchResult treats only a ref that carries it as
// evidence of who issued the ID.
//
// An empty Base is the honest answer for a provider no base value reaches
// (AniPub, TBCPLEmbed, Consumet), and applyRefBase (cmd/play.go) treats it as
// "leave the configuration alone". config.BaseAuto is never stamped in its
// place: "auto" names no provider and instead licenses routing movies to YTS
// and opening a magnet (cmd/typeroute.go, cmd/root.go).
//
// A ref without IDFromBase has no recorded issuer, and its Base may be the
// configured base rather than the ID's producer (a fallback row can carry it).
// legacyIssuer accepts it only when the ID's shape cannot be a fallback's
// alone: a strict TMDB-shaped ID ("tv/<n>", "movie/<n>", matching Type) that
// the primary, named by Base, mints itself and accepts as it is.
//
// Base mostly decides only where resolution *starts*. The one exception is a
// ref with IDFromBase set: when its base's provider cannot list the show,
// play asks that provider for the episode by ID (tryOwnerThenFallbackStream,
// cmd/fallback.go). Otherwise play re-searches by title through the
// whole chain (resolveAndPlay, cmd/search.go) and episodes does the same via
// resolveSeason (cmd/episodes.go) when the base's provider cannot enumerate the
// ID. Refs minted by older versions carry the configured base instead, and are
// decoded and applied exactly as before, apart from the TMDB-shaped case
// legacyIssuer accepts.
//
// A live ref's identity story is different in kind, not degree. It is never
// re-searched by title: play re-matches it against freshly loaded playlists
// on every play, by TVGID when present; if that tvg-id is shared by more than
// one channel (real playlists are not always disciplined about tvg-id
// uniqueness), the result is narrowed further by exact folded Title; when no
// tvg-id is present at all, matching falls back to exact folded Title
// directly. Source narrows the match throughout. It fails closed if the
// result is zero or still more than one channel, rather than falling through
// to a search. Base is meaningless here (there is no provider chain to start
// a search on) and is left empty.
//
// Source and SrcKey are two views of one playlist and are not
// interchangeable. Source is sanitized for a human to read and is what error
// messages print; it deliberately discards the whole query string, which is
// where an Xtream source keeps its credentials — so two subscriptions on the
// same server collapse to one Source. SrcKey is the value matching compares:
// a digest of the raw source, so those two subscriptions stay distinct, while
// the digest itself discloses nothing. See sourceKey (cmd/channels.go).
type playRef struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Year          string `json:"year,omitempty"`
	Type          string `json:"type"`
	Base          string `json:"base,omitempty"`
	IDFromBase    bool   `json:"id_from_base,omitempty"`
	Origin        string `json:"origin,omitempty"`
	TVGID         string `json:"tvg_id,omitempty"`         // live only: stable upstream id, "" when the playlist omits it
	Source        string `json:"source,omitempty"`         // live only: the playlist the channel was loaded from, sanitized for display
	SrcKey        string `json:"src_key,omitempty"`        // live only: collision-safe digest of the raw playlist source; the value matching compares
	BrowserBacked bool   `json:"browser_backed,omitempty"` // live only: the channel resolves to a browser-backed player page
}

// liveRefType is the playRef.Type of a live channel. Lowercase and exact:
// a ref is machine-produced and opaque, so any other spelling is corruption.
const liveRefType = "live"

const refOriginCatalogue = "catalogue"

func rowRef(r media.SearchResult, base string) playRef {
	ref := playRef{
		ID:         r.ID,
		Title:      r.Title,
		Year:       r.Year,
		Type:       r.Type.String(),
		Base:       base,
		IDFromBase: base != "",
	}
	if r.FromCatalogue {
		ref.Origin = refOriginCatalogue
	}
	return ref
}

// encodeRef renders a ref as a base64url token. Opaque by contract, but plain
// base64 so it can be decoded by hand during support.
func encodeRef(r playRef) (string, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return "", fmt.Errorf("encoding ref: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// decodeRef parses a token produced by encodeRef.
func decodeRef(s string) (playRef, error) {
	if s == "" {
		return playRef{}, fmt.Errorf("empty ref")
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return playRef{}, fmt.Errorf("ref is not valid base64url: %w", err)
	}
	var r playRef
	if err := json.Unmarshal(b, &r); err != nil {
		return playRef{}, fmt.Errorf("ref is not valid JSON: %w", err)
	}
	if r.ID == "" || r.Title == "" {
		return playRef{}, fmt.Errorf("ref is missing id or title")
	}
	// Type decides whether play requires --season/--episode, and searchResult
	// maps everything that is not "tv" or "live" onto media.Movie. So an empty
	// or misspelled type does not fail: a series reads as a film, the
	// season/episode gate in playRun does not fire, and resolveAndPlay is
	// entered with season 0 — the interactive-picker path these commands exist
	// to avoid. Only the two canonical MediaType.String() values and
	// liveRefType are accepted, and exactly as encodeRef writes them: a ref is
	// machine-produced and opaque, so "TV" is a corrupted token, not a human
	// typing.
	if r.Type != media.Movie.String() && r.Type != media.TV.String() && r.Type != liveRefType {
		return playRef{}, fmt.Errorf("ref has unknown type %q (want %q, %q or %q)",
			r.Type, media.Movie.String(), media.TV.String(), liveRefType)
	}
	return r, nil
}

// searchResult converts a ref back into the value the playback path expects.
//
// It refuses a live ref. media.MediaType has no Live, so a live channel could
// only be converted by mislabelling it Movie — and resolveAndPlay re-searches
// by title on every fallback provider, so "BBC One" would be handed to FlixHQ
// as a title query and could play a documentary instead. play's live branch
// runs before this function, but the refusal is what makes that property
// independent of branch ordering.
func (r playRef) searchResult() (media.SearchResult, error) {
	if r.Type == liveRefType {
		return media.SearchResult{}, fmt.Errorf("live ref %q cannot be converted to a search result", r.Title)
	}
	t := media.Movie
	if r.Type == media.TV.String() {
		t = media.TV
	}
	sr := media.SearchResult{ID: r.ID, Title: r.Title, Year: r.Year, Type: t, FromCatalogue: r.Origin == refOriginCatalogue}
	if r.IDFromBase {
		sr.Provider = config.NormalizeBase(r.Base)
	}
	return sr, nil
}

// tmdbShapedID is the whole ID of a TMDB-shaped provider row: kind, slash,
// digits, nothing else. A slug ("movie/free-x-75043"), a path or an
// episode-qualified ID is some other provider's and does not match.
var tmdbShapedID = regexp.MustCompile(`^(tv|movie)/[0-9]+$`)

// legacyIssuer returns the base token to credit with the ID of a ref that
// records no issuer (playRun calls it only when searchResult named none), or
// "" when none can be credited. The token returned is primary's own
// (searchProviderBase), which is what idOwner compares against, so an alias
// such as "1shows.org" for TBCPL is credited as "tbcpl" and a Base that does
// not spell primary's token credits nobody.
//
// Base alone is not proof: older refs stamped the configured base, and a
// fallback row could carry it. A legacy ref is credited only when primary is
// a TMDBShapedIDMinter and the ID is strictly TMDB-shaped and
// agrees with Type. Such an ID means the same title to primary wherever it
// was first listed, so asking primary by it cannot play another title. Any
// other legacy ref goes through title search.
func (r playRef) legacyIssuer(primary provider.Provider) string {
	if r.Base == "" || primary == nil || !provider.MintsTMDBShapedIDs(primary) {
		return ""
	}
	m := tmdbShapedID.FindStringSubmatch(r.ID)
	if m == nil || m[1] != r.Type {
		return ""
	}
	token := searchProviderBase(primary)
	if token == "" {
		return ""
	}
	base := config.NormalizeBase(r.Base)
	// "1shows.org" is a TBCPL base that does not spell "tbcpl"; credit it as
	// the token idOwner compares against.
	if baseSpellsToken(base, token) || (token == "tbcpl" && strings.Contains(base, "1shows")) {
		return token
	}
	return ""
}
