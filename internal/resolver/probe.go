package resolver

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"lobster/internal/extract"
	"lobster/internal/media"
	"lobster/internal/provider"
	"lobster/internal/titlekey"
)

// probeResult is the outcome of a single probe call.
type probeResult struct {
	Stream   *media.Stream
	Provider string
	Stage    string
	Err      error
	Latency  time.Duration
}

// probe runs resolveWithProvider for provider p, retrying once on a transient
// error, optionally validating the stream, and recording health.
func (r *Resolver) probe(p provider.Provider, req Request) probeResult {
	name := ProviderName(p)
	start := time.Now()
	var (
		stream *media.Stream
		stage  string
		err    error
	)
	// Up to one retry on a transient failure — covering both resolution AND the
	// validation hop, since validation is itself a network call that can fail
	// transiently and discard an otherwise-good stream.
	for attempt := 0; attempt < 2; attempt++ {
		stream, stage, err = resolveWithProvider(p, req, r.log)
		if err == nil && stream == nil {
			err, stage = fmt.Errorf("empty stream"), "validate"
		}
		if stage == StageAccept {
			return probeResult{Provider: name, Stage: StageAccept, Err: err, Latency: time.Since(start)}
		}
		if err == nil && r.validate {
			if verr := validateStream(r.client, stream); verr != nil {
				err, stage = verr, "validate"
				stream = nil
			}
		}
		if err == nil || !isTransient(err) || attempt == 1 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	latency := time.Since(start)
	// Health is recorded by Resolve on the receive side, not here: an abandoned
	// probe that finishes after its batch deadline must NOT self-report a late
	// success (which would keep a chronically-slow provider ranked first forever).
	return probeResult{Stream: stream, Provider: name, Stage: stage, Err: err, Latency: latency}
}

// MaxCandidates is the maximum number of search candidates to try per provider.
const MaxCandidates = 5

// maxCandidates is the package-internal alias.
const maxCandidates = MaxCandidates

// ErrSeasonEpisodeRequired is returned by Resolve for a TV request with neither
// season nor episode. Providers read an empty episode ID as a film ("movie/<id>"
// on TBCPL), so such a request would ask for a movie under a TV id. It names no
// CLI flag because the callers differ (search, history, queue, TUI); each adds
// its own hint.
var ErrSeasonEpisodeRequired = errors.New("season and episode are required")

// Request parameterizes a single stream-resolution attempt.
//
// ID and Year identify the exact work the user picked. Each provider still
// re-searches by Title in its own catalog (IDs are not portable across all of
// them), so without those two fields the provider's own relevance ordering
// decides — and for a franchise that means whatever sequel is in cinemas right
// now, not the film that was selected.
type Request struct {
	ID        string
	Title     string
	Year      string
	MediaType media.MediaType
	Season    int
	Episode   int
	Quality   string
	// Accept, when set, vets each stream a provider yields, candidate by
	// candidate and server by server; a refused one is skipped in favour of the
	// provider's next server or, once a stream has been refused, its next
	// candidate that is a confident match for the request. A provider that
	// yields no accepted stream after any refusal fails at StageAccept within
	// this race (the next provider is tried) without being recorded in the
	// health store, whatever else went wrong for it.
	Accept func(*media.Stream) error
	// Owner is the provider ID belongs to. It is asked for ID directly instead
	// of searching by Title.
	Owner provider.Provider
	// YearRequired marks a request whose Year is the work's own and must be
	// compared: with no Year that parses, SameWork admits only the same ID,
	// never a title match whose year cannot be checked.
	YearRequired bool
}

// resolveWithProvider tries to resolve a stream using the given provider and
// request parameters. It returns the stream, the stage reached ("search",
// "match", "resolve", or StageAccept when every stream it found was refused by
// req.Accept), and any error. The log function receives debug
// messages in the same format as fmt.Sprintf.
func resolveWithProvider(p provider.Provider, req Request, log func(string, ...any)) (*media.Stream, string, error) {
	results, err := searchUnlessOwner(p, req)
	if err != nil {
		log("search failed on %s: %v", ProviderName(p), err)
		return nil, "search", fmt.Errorf("search failed: %w", err)
	}

	candidates := truncateCandidates(rankedCandidates(admittedCandidates(results, req, log), req))
	if len(candidates) == 0 {
		return nil, "match", fmt.Errorf("no matching result for %q", req.Title)
	}

	quality := req.Quality
	if quality == "" {
		quality = "1080"
	}

	var lastErr, refusal error
	for i := range candidates {
		match := &candidates[i]
		if refusal != nil && !SameWork(*match, req) {
			log("fallback candidate %s skipped: not a confident match after a refused stream", match.Title)
			continue
		}
		log("fallback candidate: %s (ID: %s)", match.Title, match.ID)

		var stream *media.Stream
		if sp, ok := p.(provider.StreamProvider); ok {
			stream, err = tryStreamProviderFallback(sp, match, req.MediaType, SequelSeason(req.Title, match.ID, req.Season), req.Episode, quality, req.Accept, log)
		} else {
			stream, err = tryEmbedProviderFallback(p, match, req.MediaType, req.Season, req.Episode, quality, req.Accept, log)
		}
		if err == nil && stream == nil && refusal != nil {
			err = fmt.Errorf("empty stream")
		}
		if err == nil && stream != nil && req.Accept != nil {
			if aerr := req.Accept(stream); aerr != nil {
				err = &acceptRefusal{aerr}
			}
		}
		if err == nil {
			return stream, "resolve", nil
		}
		var refused *acceptRefusal
		if errors.As(err, &refused) && refusal == nil {
			refusal = refused
		}
		lastErr = err
		log("fallback candidate %s failed: %v", match.Title, err)
	}

	if refusal != nil {
		return nil, StageAccept, fmt.Errorf("stream refused: %w", refusal)
	}
	return nil, "resolve", fmt.Errorf("all %d candidates failed: %w", len(candidates), lastErr)
}

// searchUnlessOwner returns req's own work as the only result when p owns
// req.ID, and p's search results for req.Title otherwise.
func searchUnlessOwner(p provider.Provider, req Request) ([]media.SearchResult, error) {
	if req.Owner != nil && req.ID != "" && reflect.TypeOf(p).Comparable() && p == req.Owner {
		return []media.SearchResult{{ID: req.ID, Title: req.Title, Year: req.Year, Type: req.MediaType}}, nil
	}
	return p.Search(req.Title)
}

// admittedCandidates keeps the candidates that are the work req identifies,
// of either media type. A provider's search is relevance-ranked, not exact, so
// without this gate its best-scoring unrelated row would be streamed under the
// requested title. A Nyaa sequel row's own year is never compared.
func admittedCandidates(candidates []media.SearchResult, req Request, log func(string, ...any)) []media.SearchResult {
	out := make([]media.SearchResult, 0, len(candidates))
	for _, c := range candidates {
		anyType := req
		anyType.MediaType = c.Type
		if Admits(c, anyType) {
			out = append(out, c)
			continue
		}
		log("fallback candidate %q (%s, ID: %s) refused: not the requested %q (%s)", c.Title, c.Year, c.ID, req.Title, req.Year)
	}
	return out
}

// Admits reports whether c may stand for the work req identifies: SameWork, or
// a Nyaa season entry of it, whose year is the season's rather than the work's.
// With req.YearRequired and no req.Year that parses, only SameWork admits.
func Admits(c media.SearchResult, req Request) bool {
	if SameWork(c, req) {
		return true
	}
	if yearUncheckable(req) {
		return false
	}
	return SequelSeason(req.Title, c.ID, 1) != 1 || isNyaaSequelOf(c, req)
}

// SameWork reports whether c is the work req identifies: the same ID, or a
// title Matches accepts whose release year is not known to be more than one
// from req's. A year that is empty or not a number is unknown, and with
// req.YearRequired an unknown req.Year admits only the same ID.
func SameWork(c media.SearchResult, req Request) bool {
	if req.ID != "" && c.ID == req.ID {
		return true
	}
	if yearUncheckable(req) {
		return false
	}
	return Matches(c, req) && !yearsConflict(c.Year, req.Year)
}

func yearUncheckable(req Request) bool {
	_, err := strconv.Atoi(req.Year)
	return req.YearRequired && err != nil
}

func yearsConflict(a, b string) bool {
	d := yearDiff(a, b)
	return d != yearUnknown && d > 1
}

// acceptRefusal marks a candidate that failed only because Request.Accept refused its stream.
type acceptRefusal struct{ err error }

func (e *acceptRefusal) Error() string { return e.err.Error() }
func (e *acceptRefusal) Unwrap() error { return e.err }

// FallbackCandidates filters and deduplicates search results, preferring
// results of the requested media type, limited to MaxCandidates.
func FallbackCandidates(results []media.SearchResult, mediaType media.MediaType) []media.SearchResult {
	return fallbackCandidates(results, mediaType)
}

// Candidates ranks results against the work req identifies, best first, capped
// at MaxCandidates. Unlike FallbackCandidates it uses ID, Title and Year rather
// than the provider's own relevance order — the same ranking resolveWithProvider
// applies, exported for callers outside the resolver that re-search a foreign
// catalog by title (cmd.seasonSource).
//
// Ranking is not filtering. Every candidate of the right media type is
// returned, including ones that match nothing about req. resolveWithProvider
// filters them itself (admittedCandidates) before asking for a stream; a caller
// that only reads metadata off the candidate must gate on Admits first.
func Candidates(results []media.SearchResult, req Request) []media.SearchResult {
	return candidatesFor(results, req)
}

// Matches reports whether r can plausibly be the work req identifies, judged
// by ID, media type and title alone. Release years are SameWork's to compare.
//
// The test is the identity of the work, not the strength of the ranking:
// candidateScore awards points for a year within one of req's, so a score
// above zero is reachable by an unrelated show that happens to share a
// release year. Admission needs an identical ID — conclusive, the provider
// indexes the same catalog — or titles that reduce to the same normalized key.
//
// The rule is equality of keys, never a prefix. A prefix test admits a
// *different* work whose title merely starts with the ref's: "Lost" would take
// "Lost in Space", "Star Trek" would take "Star Trek: Discovery", and the
// envelope would print the ref's own title over the impostor's seasons with
// nothing for the caller to detect. normalize is what absorbs the harmless
// disagreements instead — case, accents, "&" against "and", hyphens, dots and
// apostrophes — so "Rick & Morty", "Spider-Man" and "Pokémon" still meet
// "Rick and Morty", "Spider Man" and "Pokemon".
//
// One controlled inequality survives: a *qualifier* one side carries and the
// other does not — a trailing parenthetical ("The Office (US)") or a
// season/part subtitle ("Attack on Titan: Final Season"). stripQualifier is
// applied to one side at a time and only where it removes something, so the
// side being compared against keeps its own qualifier intact. That is what
// keeps siblings apart: "The Office (US)" against "The Office (UK)" compares
// "the office" to "the office uk" and "the office us" to "the office", and
// fails both ways. An arbitrary subtitle is not a qualifier, so
// "Star Trek: Discovery" is never reduced to "Star Trek" in either direction.
//
// This is deliberately stricter than candidateScore, which still awards a
// point for a bare prefix. Ranking may prefer a near miss; admission may not
// accept one.
//
// # Media type
//
// A candidate of the wrong media type is not the work req identifies, however
// well its title reads. "Spider-Man" is the 2002 film and the 1994 animated
// series under one title, so no title rule can separate them. Nor does ranking
// remove the film: candidatesFor delegates to dedupeByType, which returns the
// *other* type when the requested one is absent, so a provider holding only
// the film offers the film. Without this check cmd.probeSeasons went on to call
// GetSeasons on a movie ID and printed whatever came back as the show's
// seasons, under the ref's own title, exit 0.
//
// Two things about where the check sits and what it assumes:
//
// The check is BELOW the identical-ID return, so an ID match still wins. IDs
// here carry their own type — "tv/1396", "movie/557",
// "series/watch-breaking-bad-39516" — so a candidate that shares a ref's ID
// while disagreeing about its type has contradicted itself, and the ID is the
// half that came from the catalogue rather than from a scraper inferring a type
// out of a URL path. Above the ID return, one mislabelled row would throw away
// the only conclusive evidence of identity there is.
//
// Request.MediaType has no "unspecified": media.Movie is the zero value of
// media.MediaType, so a Request that never sets it asks for a film and this
// gate refuses every TV candidate. Callers must set it. The production sites
// do — cmd/episodes.go's seasonSource passes media.TV outright, and
// cmd/fallback.go's tryFallbackStream copies Type off the search result the
// user picked — except admittedCandidates, which sets it to the candidate's own
// type so that only the title is judged. TestMatchesTreatsAnUnsetRequestMediaTypeAsMovie pins the
// consequence so a third caller finds out from a test rather than from an
// empty season list. Adding a sentinel to media.MediaType was the alternative;
// it renumbers an iota compared across the codebase to fix a hazard with no
// instances, which is the worse trade.
func Matches(r media.SearchResult, req Request) bool {
	if req.ID != "" && r.ID == req.ID {
		return true
	}
	if r.Type != req.MediaType {
		return false
	}
	title, want := titleKey(r.Title), titleKey(req.Title)
	if title == "" || want == "" {
		return false
	}
	if title == want {
		return true
	}
	// Qualifier stripped from one side only, never both at once.
	if base, ok := stripQualifier(r.Title); ok && canonSeason(base) == want {
		return true
	}
	if base, ok := stripQualifier(req.Title); ok && canonSeason(base) == title {
		return true
	}
	return false
}

// stripQualifier returns the normalized key of s with an edition qualifier
// removed, and whether one was actually there. A qualifier is a trailing
// parenthesised or bracketed group ("The Office (US)", "Doctor Who (2005)"),
// or a subtitle after a colon or a spaced dash that names a season, part or
// cour rather than a distinct work ("Attack on Titan: Final Season").
//
// Subtitles that are not season designators are left alone precisely so that
// "Star Trek: Discovery" cannot be reduced to "Star Trek".
func stripQualifier(s string) (string, bool) {
	t := strings.TrimSpace(s)
	full := normalize(t)

	for {
		trimmed := trimTrailingGroup(t)
		if trimmed == t {
			break
		}
		t = trimmed
	}

	if head, tail, ok := splitSubtitle(t); ok && isSeasonQualifier(tail) {
		t = head
	}

	key := normalize(t)
	if key == "" || key == full {
		return "", false
	}
	return key, true
}

// trimTrailingGroup removes one trailing "(...)" or "[...]" group from s.
func trimTrailingGroup(s string) string {
	s = strings.TrimSpace(s)
	var open byte
	switch {
	case strings.HasSuffix(s, ")"):
		open = '('
	case strings.HasSuffix(s, "]"):
		open = '['
	default:
		return s
	}
	i := strings.LastIndexByte(s[:len(s)-1], open)
	if i <= 0 {
		return s
	}
	return strings.TrimSpace(s[:i])
}

// splitSubtitle splits s at the first colon or spaced dash separator. The
// dash must be spaced so that "Spider-Man" is one title, not two.
func splitSubtitle(s string) (head, tail string, ok bool) {
	if i := strings.IndexByte(s, ':'); i > 0 {
		return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
	}
	for _, sep := range []string{" - ", " – ", " — "} {
		if i := strings.Index(s, sep); i > 0 {
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+len(sep):]), true
		}
	}
	return s, "", false
}

// isSeasonQualifier reports whether a subtitle names a slice of the same work
// ("Final Season", "Part 2", "Cour 1") rather than a separate one.
func isSeasonQualifier(tail string) bool {
	for _, w := range strings.Fields(normalize(tail)) {
		switch w {
		case "season", "seasons", "part", "parts", "cour":
			return true
		}
	}
	return false
}

func fallbackCandidates(results []media.SearchResult, mediaType media.MediaType) []media.SearchResult {
	return truncateCandidates(dedupeByType(results, mediaType))
}

// truncateCandidates caps a candidate list at MaxCandidates.
func truncateCandidates(candidates []media.SearchResult) []media.SearchResult {
	if len(candidates) > maxCandidates {
		return candidates[:maxCandidates]
	}
	return candidates
}

// dedupeByType keeps the results matching mediaType (falling back to the others
// when none do), deduplicated, in provider order.
func dedupeByType(results []media.SearchResult, mediaType media.MediaType) []media.SearchResult {
	var sameType []media.SearchResult
	var otherType []media.SearchResult
	seen := make(map[string]bool)

	appendUnique := func(dst []media.SearchResult, r media.SearchResult) []media.SearchResult {
		key := r.ID
		if key == "" {
			key = r.Title + r.URL
		}
		if seen[key] {
			return dst
		}
		seen[key] = true
		return append(dst, r)
	}

	for _, r := range results {
		if r.Type == mediaType {
			sameType = appendUnique(sameType, r)
		} else {
			otherType = appendUnique(otherType, r)
		}
	}

	if len(sameType) > 0 {
		return sameType
	}
	return otherType
}

// candidatesFor filters results to the requested media type, then orders them
// by how well they match the work the user actually picked, best first. The
// provider's own relevance ordering is only the tiebreaker.
func candidatesFor(results []media.SearchResult, req Request) []media.SearchResult {
	return truncateCandidates(rankedCandidates(results, req))
}

// rankedCandidates is candidatesFor before the MaxCandidates cap. Rank before
// capping: the right match is often outside a provider's own top five for a
// franchise title.
func rankedCandidates(results []media.SearchResult, req Request) []media.SearchResult {
	candidates := dedupeByType(results, req.MediaType)

	scored := make([]struct {
		result media.SearchResult
		score  int
	}, len(candidates))
	for i, c := range candidates {
		scored[i].result = c
		scored[i].score = candidateScore(c, req)
	}
	sort.SliceStable(scored, func(a, b int) bool { return scored[a].score > scored[b].score })

	ranked := make([]media.SearchResult, len(scored))
	for i, s := range scored {
		ranked[i] = s.result
	}
	return ranked
}

// candidateScore rates how confidently a search result is the requested work.
func candidateScore(r media.SearchResult, req Request) int {
	score := 0

	// An identical ID is conclusive — the provider indexes the same catalog
	// (TMDB IDs, in practice) the selection came from.
	if req.ID != "" && r.ID == req.ID {
		score += 8
	}

	if normalize(r.Title) == normalize(req.Title) {
		score += 4
	} else if strings.HasPrefix(normalize(r.Title), normalize(req.Title)) {
		score++
	}

	// Catalogs disagree by a year on release dates often enough that an exact
	// match is worth more than a near one, but a near one still beats nothing.
	if req.Year != "" && r.Year != "" {
		switch diff := yearDiff(r.Year, req.Year); {
		case diff == 0:
			score += 4
		case diff <= 1:
			score += 2
		}
	}

	return score
}

// normalize is the shared title comparison key; see titlekey.Normalize.
func normalize(s string) string { return titlekey.Normalize(s) }

func sameTitle(a, b string) bool {
	key := normalize(a)
	return key != "" && key == normalize(b)
}

const yearUnknown = 1 << 30

// yearDiff returns the absolute difference between two year strings, or
// yearUnknown if either does not parse.
func yearDiff(a, b string) int {
	ai, err1 := strconv.Atoi(a)
	bi, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil {
		return yearUnknown
	}
	if d := ai - bi; d < 0 {
		return -d
	} else {
		return d
	}
}

var (
	titleSeasonRe  = regexp.MustCompile(`(?i)\s*[(\[]?\s*\b(?:(\d{1,2})(?:st|nd|rd|th)\s+Season|Season\s+(\d{1,2}|one|two|three|four|five|six|seven|eight|nine|ten))\s*[)\]]?\s*$`)
	nyaaSeasonIDRe = regexp.MustCompile(`^nyaa/([^?]*)\?(?:.*&)?s=(\d+)(?:&|$)`)
)

var seasonWords = map[string]int{"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10}

// SequelSeason maps season 1 to N when a request titled "<Show> Season N",
// "(Season N)", "<Show> 3rd Season" or "<Show> Season Three" (words one to ten)
// matched a Nyaa series of the same show marked "?s=N": the primary lists that
// sequel as a season-1 entry of its own, but Nyaa numbers it N. "Season 2 Part
// 2" is not recognised and stays season 1.
func SequelSeason(title, candidateID string, season int) int {
	if season != 1 {
		return season
	}
	t, id := titleSeasonRe.FindStringSubmatchIndex(title), nyaaSeasonIDRe.FindStringSubmatch(candidateID)
	if t == nil || id == nil {
		return season
	}
	want := titleSeasonNumber(title, t)
	got, _ := strconv.Atoi(id[2])
	base, err := url.QueryUnescape(id[1])
	if err != nil || want != got || !sameTitle(base, title[:t[0]]) {
		return season
	}
	return want
}

// titleSeasonNumber reads the season number out of a titleSeasonRe match: the
// ordinal group, else the digits or number word after "Season".
func titleSeasonNumber(title string, m []int) int {
	for _, g := range []int{1, 2} {
		if m[2*g] < 0 {
			continue
		}
		word := strings.ToLower(title[m[2*g]:m[2*g+1]])
		if n, err := strconv.Atoi(word); err == nil {
			return n
		}
		return seasonWords[word]
	}
	return 0
}

type acceptingStreamProvider interface {
	provider.StreamProvider
	WatchAccepting(mediaID, episodeID, server, quality string, accept func(*media.Stream) error) (*media.Stream, error)
}

// tryStreamProviderFallback resolves a stream via StreamProvider.Watch, or via
// WatchAccepting when the provider has it and accept is set.
func tryStreamProviderFallback(sp provider.StreamProvider, match *media.SearchResult, mediaType media.MediaType, season, episode int, quality string, accept func(*media.Stream) error, log func(string, ...any)) (*media.Stream, error) {
	watch := sp.Watch
	if ap, ok := sp.(acceptingStreamProvider); ok && accept != nil {
		watch = func(mediaID, episodeID, server, quality string) (*media.Stream, error) {
			return ap.WatchAccepting(mediaID, episodeID, server, quality, accept)
		}
	}
	if mediaType == media.Movie {
		return watch(match.ID, "", "Default", quality)
	}
	episodeID := NumberedEpisodeID(match.ID, season, episode)
	log("fallback episode ID: %s", episodeID)
	return watch(match.ID, episodeID, "Default", quality)
}

// NumberedEpisodeID is the episode ID a StreamProvider's Watch is asked by
// number with: "<id>:<season>:<episode>", the ID's "tv/" or "movie/" prefix
// dropped.
func NumberedEpisodeID(id string, season, episode int) string {
	if idx := len("tv/"); len(id) > idx && id[:idx] == "tv/" {
		id = id[idx:]
	} else if idx := len("movie/"); len(id) > idx && id[:idx] == "movie/" {
		id = id[idx:]
	}
	return fmt.Sprintf("%s:%d:%d", id, season, episode)
}

// tryEmbedProviderFallback resolves a stream via GetServers + GetEmbedURL + Extract.
// A stream accept refuses is skipped and the next server tried; when no server
// yields an accepted stream and at least one stream was refused, the error is
// an *acceptRefusal, even if other servers failed to give an embed URL or a stream.
func tryEmbedProviderFallback(fb provider.Provider, match *media.SearchResult, mediaType media.MediaType, season, episode int, quality string, accept func(*media.Stream) error, log func(string, ...any)) (*media.Stream, error) {
	var episodeID string

	if mediaType != media.Movie && (season > 0 || episode > 0) {
		// TV: get seasons and episodes to find the right episode ID
		seasons, err := fb.GetSeasons(match.ID)
		if err != nil {
			return nil, fmt.Errorf("getting seasons: %w", err)
		}

		var seasonID string
		for _, s := range seasons {
			if s.Number == season {
				seasonID = s.ID
				break
			}
		}
		if seasonID == "" {
			return nil, fmt.Errorf("season %d not found", season)
		}

		episodes, err := fb.GetEpisodes(match.ID, seasonID)
		if err != nil {
			return nil, fmt.Errorf("getting episodes: %w", err)
		}

		for _, ep := range episodes {
			if ep.Number == episode {
				episodeID = ep.ID
				break
			}
		}
		if episodeID == "" {
			return nil, fmt.Errorf("episode %d not found in season %d", episode, season)
		}
	}

	servers, err := fb.GetServers(match.ID, episodeID)
	if err != nil {
		return nil, fmt.Errorf("getting servers: %w", err)
	}
	if len(servers) == 0 {
		return nil, fmt.Errorf("no servers found")
	}

	var refused error
	for _, srv := range servers {
		log("fallback trying server: %s (ID: %s)", srv.Name, srv.ID)

		embedURL, err := fb.GetEmbedURL(srv.ID)
		if err != nil {
			log("fallback server %s embed failed: %v", srv.Name, err)
			continue
		}

		stream, err := extractEmbed(embedURL, providerReferer(fb), quality)
		if err != nil {
			log("fallback server %s extract failed: %v", srv.Name, err)
			continue
		}

		if stream == nil && refused != nil {
			log("fallback server %s returned no stream", srv.Name)
			continue
		}
		if accept != nil && stream != nil {
			if aerr := accept(stream); aerr != nil {
				log("fallback server %s refused: %v", srv.Name, aerr)
				refused = aerr
				continue
			}
		}

		log("fallback stream resolved (server: %s)", srv.Name)
		return stream, nil
	}

	if refused != nil {
		return nil, &acceptRefusal{refused}
	}
	return nil, fmt.Errorf("all fallback servers failed")
}

// extractEmbed turns an embed URL into a stream; a variable so tests can stand in for the network extractors.
var extractEmbed = func(embedURL, referer, quality string) (*media.Stream, error) {
	ext, resolvedURL := extract.ResolveForURL(embedURL, referer)
	return ext.Extract(resolvedURL, quality)
}

// providerReferer returns the Referer URL for a provider's embed requests.
// This ensures extractors send the correct origin domain instead of a hardcoded one.
func providerReferer(p provider.Provider) string {
	switch v := p.(type) {
	case *provider.FlixHQWS:
		return v.BaseURL() + "/"
	default:
		return ""
	}
}
