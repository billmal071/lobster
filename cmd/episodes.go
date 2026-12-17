package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"lobster/internal/config"
	"lobster/internal/media"
	"lobster/internal/provider"
	"lobster/internal/resolver"
)

var (
	flagRef     string
	flagSeason  int
	flagEpisode int
)

var episodesCmd = &cobra.Command{
	Use:   "episodes --ref <REF>",
	Short: "List seasons and episodes for a TV ref as JSON (no prompts)",
	Long: `List the episodes of a show without prompting.

Takes a ref emitted by "lobster find". With --season it lists that season's
episodes; without it, the first season's.`,
	Args: cobra.NoArgs,
	RunE: episodesRun,
}

func init() {
	markAgentCommand(episodesCmd)
	episodesCmd.Flags().StringVar(&flagRef, "ref", "", "Ref from lobster find (required)")
	episodesCmd.Flags().IntVar(&flagSeason, "season", 0, "Season number (default: first)")
}

// episodesRun lists the requested season of the --ref show as a JSON envelope: seasons come from the configured provider or, when it cannot enumerate them, the first fallback that can, and the result carries warnings when the list is short or came from a different provider.
func episodesRun(cmd *cobra.Command, args []string) error {
	r, err := decodeRef(flagRef)
	if err != nil {
		return emitErr("bad_ref", 1, "%v", err)
	}
	if r.Type != media.TV.String() {
		return emitErr("not_a_series", 1, "%q is a %s, which has no episodes", r.Title, r.Type)
	}

	applyRefBase(cmd, r)

	row, _ := r.searchResult()
	primary := agentProvider()
	r, row, err = identifyRefRow(primary, r, row)
	if err != nil {
		return emitErr("providers_failed", exitProvidersFailed, "%v", err)
	}
	src := seasonSource(primary, r, row.CallID())
	if len(src.seasons) == 0 {
		if src.err != nil {
			// Name both halves of what happened. seasonSource only ever puts
			// a non-nil err here on its `len(hits) == 0` return, so reaching
			// this line means the primary failed AND the whole fallback chain
			// was re-searched by title and nothing answered. "getting seasons:
			// no seasons found" said neither: it reads as one provider's
			// complaint about one call, which sends the reader to look at
			// --base when eleven providers were asked.
			//
			// The bound is part of the answer, not decoration. The scan is
			// capped at episodesFallbackTimeout (5s) while the play path's
			// resolver gives each provider 30s, so a provider that answers
			// `play` can legitimately miss this scan — and a reader comparing
			// the two commands on one ref needs to know a deadline was in
			// play before concluding the chain does not have the show.
			return emitErr("providers_failed", exitProvidersFailed,
				"no provider could list the seasons of %q: %s reported %v, and no fallback provider answered within %s",
				r.Title, providerLabel(primary), src.err, episodesFallbackTimeout)
		}
		return emitErr("no_results", exitNoResults, "no seasons found for %q", r.Title)
	}

	p, seasons := src.provider, src.seasons
	// --season shares flagSeason with play, whose default is 0 and which
	// requires a positive number, so this command cannot tell "--season 0" from
	// "no --season" and keeps reading both as "the first season". The
	// translation stops there: everything downstream sees the sentinel, so
	// pickSeason's 0 means season zero for the recovery callers, which do pass
	// a concrete number.
	wantSeason := flagSeason
	if wantSeason <= 0 {
		wantSeason = seasonUnspecified
	}
	sel, ok := pickSeasonOf(r.Title, src.id, seasons, wantSeason)
	if !ok {
		// One season list is not the show. VidNest's GetSeasons probes each
		// season for streams and stops at the first one it cannot reach, so
		// whoever answered here can genuinely have fewer seasons than the show
		// does — and `--season 5` was no_results for a show another chain
		// member lists in full. Episodes already ask every hit; seasons did
		// not.
		src, seasons, sel, ok = seasonAcrossHits(primary, seasonRequest(r), src, wantSeason)
		p = src.provider
	}
	if !ok && src.partial {
		return emitErr("providers_failed", exitProvidersFailed,
			"season %d was not in the season list %s could fetch for %q, and that list is incomplete, so it may still exist",
			flagSeason, providerLabel(src.provider), r.Title)
	}
	if !ok {
		return emitErr("no_results", exitNoResults, "season %d not found for %q", flagSeason, r.Title)
	}

	// Whoever answers below, this is who the request named — the configured
	// primary, and not whatever the chain has already put in p. The chain can
	// replace p, and when it does the replacement's list is not comparable to
	// the one the requested source would have given, so the fact of the
	// substitution is itself the finding. See episodeSourceWarnings.
	//
	// It must be captured from primary rather than from p, because by this
	// line p is no longer necessarily the primary: seasonSource replaces it
	// with the first chain hit whenever the primary cannot enumerate seasons,
	// and seasonAcrossHits replaces it again when the primary's season list
	// lacks the requested season. Reading p here made the comparison below
	// "did the chain member that answered differ from the chain member that
	// answered", which is never true — so the warning stayed silent in exactly
	// the case it exists for, a base that could not answer at all, and the
	// base test below asked whether the *chain member's* token named the
	// primary.
	asked := primary
	seasonsPartial := src.partial

	eps, err := listSeasonEpisodes(p, src, sel)
	// An enumeration that stopped short of the end is an answer, not a
	// failure: the list is episodes the provider actually confirmed, and
	// dropping it to ask the chain would trade a measured prefix for a guess
	// from a provider that may invent one (#61). What it must not do is pass
	// for a complete list — that is the same dishonesty one layer up, and the
	// warning below is the whole reason this case is kept rather than
	// rejected.
	shortfall := episodeShortfall{}
	if sf := shortfallFor(err); len(eps) > 0 && sf.code != "" {
		shortfall, err = sf, nil
	}
	if err != nil || len(eps) == 0 {
		// Enumerating seasons and enumerating episodes are different
		// questions, and a provider can answer the first and not the second:
		// MovieBox reports a real season count from cached search data while
		// its episode listing needs authentication, and VidNest measures
		// seasons by probing for streams but has no episode index at all.
		// Both now return an error rather than a generated list, so without
		// this the command would be exit 3 for every show under such a
		// primary.
		//
		// Whoever answered here, the chain is asked next — and every hit in it
		// is asked, not just the first. Selecting a source on "can you
		// enumerate seasons?" and then making one GetEpisodes call meant a
		// single seasons-yes/episodes-no provider ended the search for a show
		// the rest of the chain could list; the real chain leads with two of
		// exactly that shape (VidNest, MovieBox).
		//
		// src.alts is already in hand when the season list came from the
		// chain, so that case costs no extra scan. Only a primary-sourced
		// season list has to run the scan here.
		debugf("episodes: %T enumerated seasons but not episodes (err=%v, episodes=%d); asking the fallback chain", p, err, len(eps))
		alts := src.alts
		if src.fromPrimary {
			alts = fallbackSeasonHits(primary, seasonRequest(r))
		}
		if a := firstEpisodeList(alts, wantSeason); a != nil {
			debugf("episodes: %T listed %d episodes of season %d", a.hit.provider, len(a.episodes), a.season.Number)
			p, seasons, sel, eps, err = a.hit.provider, a.hit.seasons, a.season, a.episodes, nil
			shortfall = a.shortfall
			seasonsPartial = a.hit.partial
		}
	}
	if err != nil {
		return emitErr("providers_failed", exitProvidersFailed, "getting episodes: %v", err)
	}
	// An empty list with no error is not an answer, and emitting it as one is
	// the same failure this command exists to stop — absence dressed as fact.
	// `{"episodes":[]}` with exit 0 tells a caller the season has no episodes;
	// what actually happened is that neither the source nor any chain member
	// could enumerate it.
	//
	// It is reachable rather than defensive: FlixHQ.GetEpisodes and
	// FlixHQWS.GetEpisodes both end in `return parseEpisodes(doc), nil`, so a
	// page whose selector matches nothing yields (empty, nil), and both
	// enumerate seasons for real, so both arrive here. Their siblings guard
	// internally with "no episodes found"; these two do not.
	//
	// no_results rather than providers_failed, because nothing failed in a way
	// anyone reported: the chain was asked and came back empty-handed, which
	// is what no_results already means one line up at the season gate.
	if len(eps) == 0 {
		return emitErr("no_results", exitNoResults,
			"no episodes found for season %d of %q", sel.Number, r.Title)
	}

	season := sel.Number
	seasonNums := make([]int, 0, len(seasons))
	for _, s := range seasons {
		seasonNums = append(seasonNums, s.Number)
	}
	if wantSeason != seasonUnspecified && sel.Number != wantSeason {
		season, seasonNums = wantSeason, []int{wantSeason}
	}
	out := make([]map[string]any, 0, len(eps))
	for _, e := range eps {
		out = append(out, map[string]any{"number": e.Number, "title": e.Title})
	}

	payload := map[string]any{
		"title":    r.Title,
		"seasons":  seasonNums,
		"season":   season,
		"episodes": out,
		"provider": providerLabel(p),
	}
	w := episodeSourceWarnings(asked, p, shortfall, len(out))
	if seasonsPartial {
		w = append(w, map[string]any{
			"code":     "season_list_incomplete",
			"provider": providerLabel(p),
			"message": fmt.Sprintf(
				"%s flagged its season list as incomplete, so the seasons above may be missing some",
				providerLabel(p)),
		})
	}
	if len(w) > 0 {
		payload["warnings"] = w
	}
	return emitJSON(payload)
}

// episodeSourceWarnings builds the additive warnings array for this command:
// absent when there is nothing to say, the same contract find's carries
// (cmd/find.go, baseBroadeningWarnings) and for the same reason — a consumer
// that does not know the key is unaffected, and one that does can tell "this
// season has 10 episodes" from "10 is as far as enumeration got".
//
// # episode_list_incomplete and episode_list_unconfirmed
//
// A list that cannot be completed is the episodes-shaped version of the bug
// `play` had in #66 — a confident answer that was not the one the evidence
// supported. The count itself is evidence-backed; what was missing was any way
// to see that the evidence ran out.
//
// Two codes rather than one, which is find.go's rule applied to a case that
// had already shown why it exists: "the code is the discriminator because a
// caller switches on it", and folding cases together leaves the distinction
// inferable only by arithmetic the consumer skips. Here there was not even
// arithmetic available — one code covered both "the list is missing episodes"
// and "the list is whole but its last 404 was not double-checked", and the
// second is the normal outcome of a probing enumeration. Nine live `episodes`
// runs against a 12-episode AnimeOnsen series: eight returned the correct 12,
// one returned 8, and the single code fired on six of the nine. A warning that
// fires on two thirds of healthy runs is one a caller stops reading, and this
// is the signal that is supposed to say the list is short.
//
// Split, each code carries one next step. episode_list_incomplete means the
// source never found the end of the series, so the count is where its probe
// schedule stopped: treat it as a floor and expect more episodes.
// episode_list_unconfirmed means it did find the end and could not re-confirm
// it on a request of its own: treat the count as very likely right.
//
// The weak case is still reported rather than silent, and the argument for
// silence is worth answering because it is a reasonable one — nothing a caller
// can *do* differs between a confirmed and an unconfirmed boundary, and an
// unactionable warning is worse than none. What settles it is that the single
// unconfirmed observation is the exact one measured to lie: a 404 answered
// inside a concurrent wave for a manifest the CDN then served is what reported
// 10 episodes of KAMUI's 12, and that is the shape an unconfirmed boundary has.
// The episodes it can hide are the last ones, which is where a caller is most
// likely to be looking. So it is reported, under its own code, with wording
// that says the list is probably whole.
//
// # episode_list_from_fallback
//
// This one was argued against in the previous round and the argument was
// wrong, so it is worth writing down why.
//
// The case against: the envelope's `provider` key already names whoever
// answered, and this command documents that key as the thing that makes a
// listing checkable. True, and still not enough. `provider` tells a caller
// *who* answered; it does not tell them that someone else was asked first and
// could not answer. Those are different facts, and the second one is the one
// that was costing correctness: a 429 on one AnimeOnsen probe sent `episodes`
// to the chain, and the chain's AniPub answered with ten episodes of a
// twelve-episode series — from a provider whose stream path returns an
// encrypted blob, so every episode it listed was unplayable. Exit 0, a
// plausible list, no indication that anything had been substituted. The same
// find.go reasoning applies verbatim: "the distinction is inferable only by
// arithmetic the consumer skips".
//
// The count cannot be compared against what the requested source would have
// given — it did not answer, so there is no number to compare — which is
// exactly why the substitution rather than the shortfall is what is reported.
//
// Silent when no base was named, or "auto" was, or the base does not select
// the primary at all: broadening is then the documented behaviour rather than
// a departure from a request, which is the rule find.go already follows.
func episodeSourceWarnings(asked, answered provider.Provider, shortfall episodeShortfall, listed int) []map[string]any {
	var out []map[string]any
	if shortfall.code != "" {
		message := fmt.Sprintf(
			"%s could not establish where this season ends, so the %d episodes above are what it confirmed and there may be more: %s",
			providerLabel(answered), listed, shortfall.reason)
		if shortfall.code == "episode_list_unconfirmed" {
			message = fmt.Sprintf(
				"%s found nothing beyond the %d episodes above, but could not re-check that on a request of its own, so the count is very likely the whole season rather than certainly: %s",
				providerLabel(answered), listed, shortfall.reason)
		}
		out = append(out, map[string]any{
			"code":            shortfall.code,
			"provider":        providerLabel(answered),
			"episodes_listed": listed,
			"message":         message,
		})
	}
	configured := ""
	if cfg != nil {
		configured = config.NormalizeBase(cfg.Base)
	}
	// searchProviderBase, not providerBase: it is the same table behind a
	// package var, which is how a test maps a stub onto a token without the
	// stub having to be one of the concrete provider types.
	askedBase := searchProviderBase(asked)
	if asked != answered && configured != "" && configured != config.BaseAuto &&
		baseNamedThePrimary(configured, askedBase) {
		out = append(out, map[string]any{
			"code":            "episode_list_from_fallback",
			"base":            configured,
			"provider":        providerLabel(answered),
			"episodes_listed": listed,
			"message": fmt.Sprintf(
				"base %q could not list this season, so the %d episodes above came from %s instead; a fallback provider can list episodes it cannot stream, so check that a ref from this listing plays before relying on the count",
				configured, listed, providerLabel(answered)),
		})
	}
	return out
}

// episodeShortfall is what a provider said about an episode list it knows may
// be short: the warning code `episodes` reports it under, and the provider's
// own words for why the measurement stopped where it did.
//
// Its zero value means there is nothing to say, which is also what a complete
// list produces, so the two are the same case to every caller here.
type episodeShortfall struct {
	code   string
	reason string
	gap    bool
}

// shortfallFor reads a GetEpisodes error and says which warning code it is, or
// nothing at all when the error is not a provider reporting a short list.
//
// The "or nothing at all" is why the broad test lives here rather than at the
// two call sites: with it duplicated there, this function could only ever be
// handed an error it had already been decided about, so its own guard was a
// line no test could reach and a mutant could delete unseen. Here it is the
// single place that decides whether an error is an answer or a failure, and
// deleting it turns every ordinary provider error into a swallowed warning.
//
// It asks the narrow question first and the broad one second, which is the
// only order that works: provider.ErrUnconfirmedEpisodeList is always wrapped
// *alongside* provider.ErrIncompleteEpisodeList rather than instead of it, so
// errors.Is answers yes to both for the weak case and testing the broad one
// first would send every weak case to the strong code.
//
// A provider that reports a short list without saying which kind gets the
// strong code. That is the safe direction: it over-warns rather than telling a
// caller to trust a list the provider never claimed to have finished.
func shortfallFor(err error) episodeShortfall {
	if err == nil || !errors.Is(err, provider.ErrIncompleteEpisodeList) {
		return episodeShortfall{}
	}
	if errors.Is(err, provider.ErrUnconfirmedEpisodeList) {
		return episodeShortfall{code: "episode_list_unconfirmed", reason: err.Error()}
	}
	return episodeShortfall{code: "episode_list_incomplete", reason: err.Error(), gap: provider.IsCatalogueGap(err)}
}

// listSeasonEpisodes makes the first episode-listing call, under a deadline
// whenever the provider is a chain member rather than the configured primary.
//
// Every other chain call in this file goes through seasonsWithContext or
// episodesWithContext; this one did not, and a chain provider slow to list
// episodes could hold `episodes` for the HTTP client's own timeout — around
// 30s, six times the bound every other chain phase honours. The primary keeps
// its unbounded call: it is the user's own configured provider, it is asked
// exactly once, and no fan-out is waiting on it.
//
// What the command as a whole promises is a bound per chain phase, not one
// across them. It can serialise three — seasonAcrossHits' scan, this call, and
// firstEpisodeList's every-hit scan — each at episodesFallbackTimeout, so the
// worst case is around three times that, plus the primary's own unbounded
// GetSeasons and GetEpisodes.
//
// One shared deadline across the three would be a tighter promise and was
// tried; it is the wrong one. A single wedged provider first in chain order
// spends the entire budget inside the scan — fallbackSeasonHits must wait for
// it, because provider order decides the winner — and the healthy provider's
// episode list, already in hand, can then never be fetched. Sharing turns a
// command that answered in a little over 5s into one that reports
// providers_failed, which is what TestEpisodesFallbackScanIsBounded catches.
// A bounded wait for a real answer beats a tighter bound on a failure.
func listSeasonEpisodes(p provider.Provider, src seasonAnswer, sel media.Season) ([]media.Episode, error) {
	if src.fromPrimary {
		return p.GetEpisodes(src.id, sel.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), episodesFallbackTimeout)
	defer cancel()
	return episodesWithContext(ctx, p, src.id, sel.ID)
}

// providerLabel names a provider for the JSON envelope. provider.Provider has
// no Name method — cmd/fallback_providers_test.go reaches for %T for the same
// reason — so the concrete type is reduced to a lowercase token:
// *provider.TBCPL becomes "tbcpl".
//
// It is an attribution, not a --base value: episodes answers from whichever
// provider could enumerate the ref, which is often not the configured primary
// and need not be reachable as a base at all. Naming it is what makes a
// listing checkable — a run that looked like one provider's answer was
// another's, which is how two providers shipped invented episode lists without
// anyone noticing.
func providerLabel(p provider.Provider) string {
	name := fmt.Sprintf("%T", p)
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return strings.ToLower(name)
}

// agentFallbackProviders is the fallback chain, as a package var so tests can
// supply stubs instead of providers that reach the network. This file's season
// scan and tryFallbackStream (cmd/fallback.go) go through it.
//
// Not every caller does: fallbackSearchProviders (cmd/multisearch.go) calls
// fallbackProviders directly, so `find`'s fan-out is not stubbed by this seam.
// Worth knowing before writing a test that assumes installing a chain here
// means nothing in the run reaches the network — it does not.
//
// Note also that a stub installed here is usually handed its primary and
// ignores it, while the real fallbackProviders excludes that primary by
// concrete type. A test that turns on WHICH provider a chain was built from
// has to record the argument (withRecordingFallbackChain, in the tests).
var agentFallbackProviders = fallbackProviders

// episodesFallbackTimeout bounds the whole fallback season scan. It matches
// multiSearchTimeout, which bounds find's fan-out over the same chain — the two
// commands wait on the same providers and should give up at the same point.
// A var, not a const, so tests can shrink it and still be deterministic.
var episodesFallbackTimeout = multiSearchTimeout

// seasonSource returns the provider that can actually enumerate this ref's
// seasons, the ID to ask it about, that season list, whether the answer came
// from the primary (so a caller knows the fallback scan has not run yet), and
// the primary's error if it had one. callID is the primary's own ID for the
// ref; when it is empty (a catalogue row the primary does not list) the
// primary is not asked and the chain is searched by title.
//
// The primary is asked first and almost always answers. It fails for one
// specific, non-rare reason: a ref's ID need not belong to the primary at all.
// find searches the primary *and* the fallback chain (gatherSearchResults
// broadens whenever the primary returns fewer than three results) while
// stamping the configured base on every ref it prints — playRef.Base is a
// config-time choice of primary, a starting point rather than an attribution,
// and cmd/ref.go explains why no honest per-row one exists. A ref whose ID came from a
// fallback provider therefore reaches the primary as a foreign ID, and the
// primary answers "no seasons" or errors.
//
// play already survives that: resolveAndPlay has a branch for exactly this
// condition (cmd/search.go, `if err != nil || len(seasons) == 0`) that
// re-searches by title across the whole chain. episodes did not, so `find` →
// `episodes --ref` reported "no seasons found" for a show `play --ref` then
// played without complaint. The two commands must agree on what one ref means.
//
// Both apply the same admission rule, resolver.Admits: play's
// tryFallbackStream reaches it through resolver.Resolve. So a ref whose title
// the fallback spells differently — "Marvel's Agents of S.H.I.E.L.D." against
// "Agents of S.H.I.E.L.D." — neither plays from the chain nor lists anything.
// Relaxing the rule is not the obvious fix: it is what stops the resolver
// answering about a different show, and loosening it needs its own adversarial
// pass. Documented in GUIDE.md's "Content sources" section so the failure is
// at least findable.
//
// The re-search is by title, admitted only if resolver.Admits says the
// candidate is the same work, and then ranked and capped by
// resolver.Candidates so the ref's ID/Title/Year all count — the reason a ref
// carries more than an ID.
// Ranking alone is not a gate: candidatesFor applies no score threshold, so
// without Admits the first fallback that returns any seasons for any show
// wins, and the envelope echoes the ref's own title over it. The caller could
// not detect the swap. A candidate that matches but returns an empty season
// list is skipped too — it does not really have this show.
//
// The chain is scanned in parallel under a deadline, the same shape find uses
// (multiProviderSearch), because a serial scan is the wrong shape for a command
// whose premise is that an agent is never left waiting: eleven providers, each
// a Search plus up to MaxCandidates GetSeasons calls against a 30s HTTP client
// timeout, is minutes of silence on a degraded chain. Provider order still
// decides the winner, so the answer does not depend on which provider was
// quickest.
func seasonSource(primary provider.Provider, r playRef, callID string) seasonAnswer {
	var seasons []media.Season
	var err error
	if callID != "" {
		seasons, err = primary.GetSeasons(callID)
		if err == nil && len(seasons) > 0 {
			return seasonAnswer{provider: primary, id: callID, seasons: seasons, fromPrimary: true}
		}
		if len(seasons) > 0 && errors.Is(err, provider.ErrIncompleteEpisodeList) {
			return seasonAnswer{provider: primary, id: callID, seasons: seasons, fromPrimary: true, partial: true}
		}
	}
	debugf("episodes: primary could not enumerate %q as %q (err=%v, seasons=%d); re-searching the fallback chain by title", r.ID, callID, err, len(seasons))

	if hits := fallbackSeasonHits(primary, seasonRequest(r)); len(hits) > 0 {
		return seasonAnswer{
			provider: hits[0].provider,
			id:       hits[0].id,
			seasons:  hits[0].seasons,
			partial:  hits[0].partial,
			alts:     hits[1:],
		}
	}
	return seasonAnswer{provider: primary, id: r.ID, fromPrimary: true, err: err}
}

// seasonAcrossHits looks for wantSeason in the chain hits src did not pick,
// returning the hit that has it as the new answer, preferring one that lists
// it under its own number over a sequel entry. It reports ok false when
// none does, leaving the caller's own answer untouched.
//
// The scan only has to run when the season list came from the primary; a
// chain-sourced answer already carries its alternatives.
//
// It takes a resolver.Request rather than a playRef because both agent
// commands make this move and only one of them has a ref: play reaches it from
// a media.SearchResult (contentRequest). They have to make it identically —
// `episodes` advertising a season `play` then refuses is the agent workflow
// breaking in the middle, and seasonSource's own rule is that the two commands
// agree on what one ref means.
func seasonAcrossHits(primary provider.Provider, req resolver.Request, src seasonAnswer, wantSeason int) (seasonAnswer, []media.Season, media.Season, bool) {
	alts := src.alts
	if src.fromPrimary {
		alts = fallbackSeasonHits(primary, req)
	}
	for _, ownNumber := range []bool{true, false} {
		for i, h := range alts {
			sel, ok := h.pick(wantSeason)
			if !ok || (sel.Number == wantSeason) != ownNumber {
				continue
			}
			debugf("episodes: %T has season %d, which %T does not", h.provider, sel.Number, src.provider)
			// The other hits stay available, so a provider that has the season
			// but cannot list its episodes still falls through to the next.
			return seasonAnswer{
				provider: h.provider,
				id:       h.id,
				seasons:  h.seasons,
				partial:  h.partial,
				alts:     withoutHit(alts, i),
			}, h.seasons, sel, true
		}
	}
	for _, h := range alts {
		src.partial = src.partial || h.partial
	}
	return src, src.seasons, media.Season{}, false
}

// seasonAnswer is who ended up answering seasonSource, plus the chain hits it
// did not pick. alts exists so the caller can move on to the next provider
// when the chosen one turns out to enumerate seasons but not episodes, without
// paying for the chain scan a second time.
type seasonAnswer struct {
	provider provider.Provider
	id       string
	seasons  []media.Season
	alts     []*seasonHit
	// fromPrimary reports that the chain scan has not run, so alts is empty
	// because nothing looked rather than because nothing answered.
	fromPrimary bool
	// partial reports that a season list consulted for this answer, the
	// provider's own or a chain hit's, was flagged incomplete
	// (provider.ErrIncompleteEpisodeList), so a season absent from all of them
	// may still exist.
	partial bool
	err     error
}

// seasonRequest is the ref as the resolver sees it: the ID/Title/Year all
// count towards ranking, which is the reason a ref carries more than an ID.
func seasonRequest(r playRef) resolver.Request {
	return resolver.Request{
		ID:           r.ID,
		Title:        r.Title,
		Year:         r.Year,
		MediaType:    media.TV,
		YearRequired: r.Origin == refOriginCatalogue,
	}
}

// fallbackEpisodeList finds a chain provider that has this work and can list
// the requested season's episodes. seasonNumber is a concrete number — season
// 0 means season 0, and a chain provider that does not have it is no answer.
//
// It is the same move `episodes` makes, exposed for the playback paths: a
// primary that enumerates seasons but not episodes leaves every list-shaped
// caller — the interactive episode menu, the TUI download dialog, a
// multi-season batch — with nothing to show, and the chain usually has the
// list. The answer is a provider's own list, so a number offered from it is a
// number that provider will honour.
func fallbackEpisodeList(primary provider.Provider, content media.SearchResult, seasonNumber int) *episodeAnswer {
	return pickEpisodeAnswer(fallbackEpisodeAnswers(primary, content, seasonNumber), seasonNumber, anyEpisodeAnswer)
}

// fallbackEpisodeAnswers is every chain member's answer behind
// fallbackEpisodeList, for a caller that cannot take any answer.
func fallbackEpisodeAnswers(primary provider.Provider, content media.SearchResult, seasonNumber int) []*episodeAnswer {
	if seasonNumber < 0 {
		// Every caller here has a season in hand. A negative number is not a
		// request for "whatever is first" — it is a caller that lost track of
		// which season it was on, and answering it with some other season is
		// the substitution this path exists to refuse.
		debugf("fallback episode list: refusing a negative season number %d", seasonNumber)
		return nil
	}
	return episodeAnswers(fallbackSeasonHits(primary, contentRequest(content)), seasonNumber)
}

// contentRequest is a selected search result as the resolver sees it: the
// ID/Title/Year all count towards ranking a chain provider's candidates.
func contentRequest(content media.SearchResult) resolver.Request {
	return resolver.Request{
		ID:           content.ID,
		Title:        content.Title,
		Year:         content.Year,
		MediaType:    content.Type,
		YearRequired: content.FromCatalogue,
	}
}

// seasonUnspecified is pickSeason's "no season was requested", which is a
// distinct value rather than 0.
//
// Season 0 is a real, reachable number: consumet maps it straight from
// ep.Season for specials (internal/provider/consumet.go), and flixhqws and
// parser reach it through strconv.Atoi, which returns 0 whenever the label
// does not parse. While want <= 0 meant "first season", a caller asking for
// season 0 — and the recovery callers all pass a concrete number — was handed
// whatever season happened to be first, with nothing saying the season had
// changed.
const seasonUnspecified = -1

// pickSeason returns the season with the requested number, or the first season
// when want is seasonUnspecified. ok is false only for a requested number the
// list does not have — season 0 included.
func pickSeason(seasons []media.Season, want int) (media.Season, bool) {
	if len(seasons) == 0 {
		return media.Season{}, false
	}
	if want == seasonUnspecified {
		return seasons[0], true
	}
	for _, s := range seasons {
		if s.Number == want {
			return s, true
		}
	}
	return media.Season{}, false
}

// fallbackSeasonHits runs the parallel, deadline-bounded scan of the fallback
// chain described on seasonSource, returning every provider that has this work
// and can enumerate its seasons, in chain order.
//
// Every hit, not just the first: enumerating seasons does not imply
// enumerating episodes, so the caller needs somewhere to go when its first
// choice cannot answer the second question.
func fallbackSeasonHits(primary provider.Provider, req resolver.Request) []*seasonHit {
	ctx, cancel := context.WithTimeout(context.Background(), episodesFallbackTimeout)
	defer cancel()

	fallbacks := agentFallbackProviders(primary)
	// Indexed by provider so the result is provider order, not arrival order.
	hits := make([]*seasonHit, len(fallbacks))
	var wg sync.WaitGroup
	for i, fb := range fallbacks {
		wg.Add(1)
		go func(idx int, p provider.Provider) {
			defer wg.Done()
			hits[idx] = probeSeasons(ctx, p, req)
		}(i, fb)
	}
	// Every worker returns at the deadline even when a provider call is still
	// blocked: the calls are wrapped in the same select-on-ctx pattern
	// searchWithContext uses, so this Wait is bounded by the context.
	wg.Wait()

	found := make([]*seasonHit, 0, len(hits))
	for _, h := range hits {
		if h != nil {
			debugf("episodes: %T answers for %q (ID %s)", h.provider, h.title, h.id)
			found = append(found, h)
		}
	}
	return found
}

// episodeAnswer is one fallback provider's episode list for the requested
// season.
type episodeAnswer struct {
	hit      *seasonHit
	season   media.Season
	episodes []media.Episode
	// shortfall is what the provider said about a list it knows may be short
	// (provider.ErrIncompleteEpisodeList). Its zero value means the provider
	// reported a complete list.
	shortfall episodeShortfall
}

// firstEpisodeList is pickEpisodeAnswer over episodeAnswers, taking any
// answer, a flagged prefix included.
func firstEpisodeList(hits []*seasonHit, wantSeason int) *episodeAnswer {
	return pickEpisodeAnswer(episodeAnswers(hits, wantSeason), wantSeason, anyEpisodeAnswer)
}

func anyEpisodeAnswer(*episodeAnswer) bool { return true }

// pickEpisodeAnswer returns the first answer in chain order that accept takes
// and that answers under the requested number, else the first accepted one
// that answers under a sequel entry's own number, or nil.
func pickEpisodeAnswer(answers []*episodeAnswer, wantSeason int, accept func(*episodeAnswer) bool) *episodeAnswer {
	for _, a := range answers {
		if a != nil && a.season.Number == wantSeason && accept(a) {
			return a
		}
	}
	for _, a := range answers {
		if a != nil && accept(a) {
			return a
		}
	}
	return nil
}

// episodeAnswers asks every hit for the requested season's episodes and
// returns each hit's answer in chain order, nil where a hit gave none.
//
// It fans out under the same deadline the season scan uses, for the same
// reason: asking up to eleven providers in turn, each against a 30s HTTP
// timeout, is minutes of silence on a degraded chain, and `episodes` exists so
// an agent is never left waiting. The answers keep provider order, so the
// winner does not depend on which provider was quickest.
func episodeAnswers(hits []*seasonHit, wantSeason int) []*episodeAnswer {
	if len(hits) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), episodesFallbackTimeout)
	defer cancel()

	answers := make([]*episodeAnswer, len(hits))
	var wg sync.WaitGroup
	for i, h := range hits {
		sel, ok := h.pick(wantSeason)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(idx int, h *seasonHit, sel media.Season) {
			defer wg.Done()
			eps, err := episodesWithContext(ctx, h.provider, h.id, sel.ID)
			// A prefix a provider measured and flagged beats no list at all,
			// and the flag travels with it so the caller is never told it is
			// the whole season. Any other error means no answer.
			shortfall := episodeShortfall{}
			if sf := shortfallFor(err); len(eps) > 0 && sf.code != "" {
				shortfall, err = sf, nil
			}
			if err != nil || len(eps) == 0 {
				debugf("episodes: fallback %T cannot list season %d (err=%v, episodes=%d)", h.provider, sel.Number, err, len(eps))
				return
			}
			answers[idx] = &episodeAnswer{hit: h, season: sel, episodes: eps, shortfall: shortfall}
		}(i, h, sel)
	}
	wg.Wait()
	return answers
}

func withoutHit(hits []*seasonHit, i int) []*seasonHit {
	rest := make([]*seasonHit, 0, len(hits)-1)
	rest = append(rest, hits[:i]...)
	return append(rest, hits[i+1:]...)
}

// episodesWithContext is seasonsWithContext for GetEpisodes, with the same
// caveat: provider.Provider takes no context, so the inner goroutine runs to
// completion and its result is discarded when the deadline wins.
func episodesWithContext(ctx context.Context, p provider.Provider, id, seasonID string) ([]media.Episode, error) {
	type result struct {
		episodes []media.Episode
		err      error
	}
	ch := make(chan result, 1)
	go func() {
		e, err := p.GetEpisodes(id, seasonID)
		ch <- result{e, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		return r.episodes, r.err
	}
}

// seasonHit is one fallback provider's answer for a ref.
type seasonHit struct {
	seasonLookup
	title string
	// partial reports that seasons came with provider.ErrIncompleteEpisodeList.
	partial      bool
	requestTitle string
}

func (h *seasonHit) pick(want int) (media.Season, bool) {
	return pickSeasonOf(h.requestTitle, h.id, h.seasons, want)
}

func pickSeasonOf(requestTitle, id string, seasons []media.Season, want int) (media.Season, bool) {
	return pickSeason(seasons, resolver.SequelSeason(requestTitle, id, want))
}

// probeSeasons asks one fallback provider whether it has req's work and can
// enumerate its seasons. It returns nil for "no", including when the context
// expires mid-call.
func probeSeasons(ctx context.Context, p provider.Provider, req resolver.Request) *seasonHit {
	results, err := searchWithContext(ctx, p, req.Title)
	if err != nil {
		debugf("episodes: fallback %T search failed: %v", p, err)
		return nil
	}
	admitted := make([]media.SearchResult, 0, len(results))
	for _, c := range results {
		if !resolver.Admits(c, req) {
			debugf("episodes: fallback %T offered %q (%s), which is not %q (%s)", p, c.Title, c.Year, req.Title, req.Year)
			continue
		}
		admitted = append(admitted, c)
	}
	for _, c := range resolver.Candidates(admitted, req) {
		seasons, err := seasonsWithContext(ctx, p, c.ID)
		look := classifySeasonLookup(seasons, err)
		if look.kind != lookupListed {
			continue
		}
		look.provider, look.id = p, c.ID
		return &seasonHit{seasonLookup: look, title: c.Title, partial: look.gap != gapNone, requestTitle: req.Title}
	}
	return nil
}

// seasonsWithContext runs GetSeasons, abandoning the result if the context
// expires. provider.Provider takes no context, so — exactly as in
// searchWithContext — the inner goroutine runs to completion and its result is
// discarded; it ends when the underlying HTTP call does.
func seasonsWithContext(ctx context.Context, p provider.Provider, id string) ([]media.Season, error) {
	type result struct {
		seasons []media.Season
		err     error
	}
	ch := make(chan result, 1)
	go func() {
		s, err := p.GetSeasons(id)
		ch <- result{s, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		return r.seasons, r.err
	}
}
