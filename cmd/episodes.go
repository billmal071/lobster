package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

	primary := agentProvider()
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
	look := lookupPrimarySeasons(primary, r.ID)
	// A provider's season list can be short of the show (one that measures
	// seasons by probing stops at the first it cannot reach): resolveSeason
	// asks the chain before refusing.
	res := resolveSeason(primary, seasonRequest(r), look, wantSeason)
	switch res.verdict {
	case seasonNoList:
		return emitErr("no_results", exitNoResults, "no seasons found for %q", r.Title)
	case seasonLookupFailed:
		return primaryFailedErr(primary, r.Title, look, "no fallback provider listed any")
	case seasonUndetermined:
		if !res.anyListed && look.kind == lookupFailed {
			return primaryFailedErr(primary, r.Title, look, "a fallback provider's lookup failed")
		}
		if !res.anyListed {
			return emitErr("providers_failed", exitProvidersFailed,
				"%s listed no seasons of %q, and a fallback provider's lookup failed within %s, so the show may still exist",
				providerLabel(primary), r.Title, episodesFallbackTimeout)
		}
		return emitErr("providers_failed", exitProvidersFailed,
			"season %d was not in the season lists that could be fetched for %q, and a lookup failed or a list is incomplete, so it may still exist",
			flagSeason, r.Title)
	case seasonAbsent:
		if res.gapSource != nil {
			return emitErr("no_results", exitNoResults, "%s", seasonNotFound(res, flagSeason, r.Title).Error())
		}
		return emitErr("no_results", exitNoResults, "season %d not found for %q", flagSeason, r.Title)
	}
	src, sel := res.answer, res.season
	p, seasons := src.provider, src.seasons

	// Whoever answers below, this is who the request named — the configured
	// primary, and not whatever the chain has already put in p. The chain can
	// replace p, and when it does the replacement's list is not comparable to
	// the one the requested source would have given, so the fact of the
	// substitution is itself the finding. See episodeSourceWarnings.
	//
	// It must be captured from primary rather than from p, because by this
	// line p is no longer necessarily the primary: resolveSeason hands back a
	// chain hit whenever the primary cannot enumerate seasons or its list
	// lacks the requested season. Reading p here made the comparison below
	// "did the chain member that answered differ from the chain member that
	// answered", which is never true — so the warning stayed silent in exactly
	// the case it exists for, a base that could not answer at all, and the
	// base test below asked whether the *chain member's* token named the
	// primary.
	asked := primary
	seasonGap := src.gap

	eps, err := listSeasonEpisodes(p, src, sel)
	epsKind, _ := classifyList(len(eps), err)
	askedLacks := src.primaryLacks || (src.fromPrimary && epsKind == lookupAbsent)
	askedSeason := sel.Number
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
	fallbackFailed := false
	if err != nil || len(eps) == 0 {
		// Enumerating seasons and enumerating episodes are different
		// questions, and a provider can answer the first and not the second:
		// A provider that measures seasons from search data or stream probes
		// may have no episode index at all. It returns an error rather than a
		// generated list, so without this the command would be exit 3 for
		// every show under such a primary.
		//
		// Whoever answered here, the chain is asked next — and every hit in it
		// is asked, not just the first. Selecting a source on "can you
		// enumerate seasons?" and then making one GetEpisodes call meant a
		// single seasons-yes/episodes-no provider ended the search for a show
		// the rest of the chain could list.
		//
		// src.alts is already in hand when the season list came from the
		// chain, so that case costs no extra scan. Only a primary-sourced
		// season list has to run the scan here.
		debugf("episodes: %T enumerated seasons but not episodes (err=%v, episodes=%d); asking the fallback chain", p, err, len(eps))
		alts, scanFailed := src.alts, src.scanFailed
		if src.fromPrimary {
			alts, scanFailed = fallbackSeasonScan(primary, seasonRequest(r), []int{wantSeason})
		} else if len(src.reserves) > 0 {
			// The selected hit is not asked again, but the reserve candidates
			// of it and of the hits ranked before it are the same work and may
			// list what it could not.
			held := make([]*seasonHit, 0, len(src.reserves)+len(alts))
			for _, r := range src.reserves {
				held = append(held, &seasonHit{reserve: r})
			}
			alts = append(held, alts...)
		}
		lists, listFailed := episodeListsFor(alts, wantSeason, firstListed)
		fallbackFailed = len(lists) == 0 && (scanFailed || listFailed)
		if len(lists) > 0 {
			a := lists[0]
			debugf("episodes: %T listed %d episodes of season %d", a.hit.provider, len(a.episodes), a.season.Number)
			p, seasons, sel, eps, err = a.hit.provider, a.hit.seasons, a.season, a.episodes, nil
			shortfall = a.shortfall
			seasonGap = a.hit.gap
			if sel.Number != askedSeason {
				askedLacks = src.primaryLacks
			}
		}
	}
	if !src.fromPrimary && epsKind == lookupAbsent && len(eps) == 0 {
		err = nil
	}
	if err != nil && len(eps) == 0 && errors.Is(err, provider.ErrNoEpisodeIndex) {
		listed := "no fallback provider listed them"
		if fallbackFailed {
			listed += " (a fallback provider's lookup failed)"
		}
		return emitErr("providers_failed", exitProvidersFailed,
			"%s cannot list the episodes of season %d of %q (it has no episode index), and %s, so the season may still have episodes",
			providerLabel(p), sel.Number, r.Title, listed)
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
	if len(eps) == 0 && fallbackFailed {
		return emitErr("providers_failed", exitProvidersFailed,
			"%s listed no episodes for season %d of %q, and a fallback provider's lookup failed, so the season may still have episodes",
			providerLabel(p), sel.Number, r.Title)
	}
	if len(eps) == 0 {
		return emitErr("no_results", exitNoResults,
			"no episodes found for season %d of %q", sel.Number, r.Title)
	}

	seasonNums := make([]int, 0, len(seasons))
	for _, s := range seasons {
		seasonNums = append(seasonNums, s.Number)
	}
	out := make([]map[string]any, 0, len(eps))
	for _, e := range eps {
		out = append(out, map[string]any{"number": e.Number, "title": e.Title})
	}

	payload := map[string]any{
		"title":    r.Title,
		"seasons":  seasonNums,
		"season":   sel.Number,
		"episodes": out,
		"provider": providerLabel(p),
	}
	w := episodeSourceWarnings(asked, p, shortfall, len(out), askedLacks)
	if seasonGap != gapNone {
		message := fmt.Sprintf("%s flagged its season list as incomplete, so the seasons above may be missing some", providerLabel(p))
		if seasonGap == gapCatalogue {
			message = fmt.Sprintf("%s has standalone releases for only some seasons of %q, so the seasons above are the ones it lists", providerLabel(p), r.Title)
		}
		w = append(w, map[string]any{
			"code":     "season_list_incomplete",
			"provider": providerLabel(p),
			"message":  message,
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
func episodeSourceWarnings(asked, answered provider.Provider, shortfall episodeShortfall, listed int, askedLacks bool) []map[string]any {
	var out []map[string]any
	if shortfall.code != "" {
		message := fmt.Sprintf(
			"%s could not establish where this season ends, so the %d episodes above are what it confirmed and there may be more: %s",
			providerLabel(answered), listed, shortfall.reason)
		if shortfall.gap {
			message = fmt.Sprintf(
				"%s has no standalone release for some episodes of this season, so the %d episodes above are the ones it has standalone releases for and others may exist elsewhere: %s",
				providerLabel(answered), listed, shortfall.reason)
		}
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
		message := fmt.Sprintf(
			"base %q could not list this season, so the %d episodes above came from %s instead; a fallback provider can list episodes it cannot stream, so check that a ref from this listing plays before relying on the count",
			configured, listed, providerLabel(answered))
		if askedBase == "eztv" && askedLacks {
			message = fmt.Sprintf(
				"base %q could not list this season, so the %d episodes above came from %s instead; EZTV could not list it, so these episodes will not play via EZTV and play only if another source serves them",
				configured, listed, providerLabel(answered))
		}
		out = append(out, map[string]any{
			"code":            "episode_list_from_fallback",
			"base":            configured,
			"provider":        providerLabel(answered),
			"episodes_listed": listed,
			"message":         message,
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

func (s episodeShortfall) mayBeTruncated() bool {
	return s.code != "" && !s.gap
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
	return episodeShortfall{code: "episode_list_incomplete", reason: err.Error(), gap: errors.Is(err, provider.ErrNotCarried)}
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
// across them. It can serialise four — resolveSeason's scan, this call,
// firstEpisodeList's every-hit scan, and the reserve lookups that follow it
// under their own deadline — each at episodesFallbackTimeout, so the worst case
// is around four times that, plus the primary's own unbounded GetSeasons and
// GetEpisodes.
//
// One shared deadline across the four would be a tighter promise and was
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

func primaryFailedErr(primary provider.Provider, title string, look seasonLookup, fallbacks string) error {
	return emitErr("providers_failed", exitProvidersFailed,
		"no provider could list the seasons of %q: %s reported %v, and %s",
		title, providerLabel(primary), look.err, fallbacks)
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

// resolveSeason weighs the configured primary's season answer (look) against
// the fallback chain's for want, scanning the chain only when the primary's own
// list does not hold the season. combineSeasons decides the verdict.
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
// They still do not agree completely, and this is the remaining gap: the
// admission gate (resolver.Matches, in probeSeasons) is applied by the season scan, while play's tryFallbackStream
// goes through resolver.Resolve, which has no such gate. So a ref whose title
// the fallback spells differently — "Marvel's Agents of S.H.I.E.L.D." against
// "Agents of S.H.I.E.L.D." — still plays and still lists nothing. Relaxing
// Matches is not the obvious fix: it is what stops the resolver answering
// about a different show, and loosening it needs its own adversarial pass.
// Documented in GUIDE.md's "Content sources" section so the failure is at
// least findable.
//
// The re-search is by title, ranked by resolver.Candidates so the ref's
// ID/Title/Year all count — the reason a ref carries more than an ID — and then
// admitted only if resolver.Matches says the candidate is the same work.
// Ranking alone is not a gate: candidatesFor applies no score threshold, so
// without Matches the first fallback that returns any seasons for any show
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
func resolveSeason(primary provider.Provider, req resolver.Request, look seasonLookup, want int) seasonResolution {
	if look.kind == lookupListed {
		if _, ok := pickSeason(look.seasons, want); ok {
			return combineSeasons(look, nil, false, want)
		}
	}
	debugf("episodes: primary lookup of %q gave kind=%d, season %d not in it; re-searching the fallback chain by title", look.id, look.kind, want)
	hits, failed := fallbackSeasonScan(primary, req, []int{want})
	return combineSeasons(look, hits, failed, want)
}

// lookupPrimarySeasons asks the configured primary for id's seasons.
func lookupPrimarySeasons(primary provider.Provider, id string) seasonLookup {
	seasons, err := primary.GetSeasons(id)
	look := classifySeasonLookup(seasons, err)
	look.provider, look.id = primary, id
	return look
}

// seasonAnswer is the one result of a season lookup: the list in use and who
// gave it (the embedded seasonLookup, with its gap), what the configured
// primary itself said, and the chain hits that were not picked. alts exists so
// the caller can move on to the next provider when the chosen one turns out to
// enumerate seasons but not episodes, without paying for the chain scan twice.
type seasonAnswer struct {
	seasonLookup
	alts []*seasonHit
	// fromPrimary reports that the chain scan has not run, so alts is empty
	// because nothing looked rather than because nothing answered.
	fromPrimary bool
	// scanFailed reports that a fallback lookup behind alts errored rather
	// than answering.
	scanFailed bool
	// primaryLacks reports that the primary answered without this season.
	primaryLacks bool
	// reserves are the same-work candidates the selected fallback hit and the
	// hits ranked before it did not keep, for recovering episodes the selected
	// hit itself cannot list.
	reserves []*candidateReserve
}

// seasonRequest is the ref as the resolver sees it: the ID/Title/Year all
// count towards ranking, which is the reason a ref carries more than an ID.
func seasonRequest(r playRef) resolver.Request {
	return resolver.Request{
		ID:        r.ID,
		Title:     r.Title,
		Year:      r.Year,
		MediaType: media.TV,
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
// number that provider will honour. pref says which list: the first in chain
// order, the first that is complete or short only by catalogue gaps with any
// other as a last resort, or such a list and nothing else.
func fallbackEpisodeList(primary provider.Provider, content media.SearchResult, seasonNumber int, pref listPreference) *episodeAnswer {
	if seasonNumber < 0 {
		// Every caller here has a season in hand. A negative number is not a
		// request for "whatever is first" — it is a caller that lost track of
		// which season it was on, and answering it with some other season is
		// the substitution this path exists to refuse.
		debugf("fallback episode list: refusing a negative season number %d", seasonNumber)
		return nil
	}
	hits := fallbackSeasonHits(primary, contentRequest(content), []int{seasonNumber})
	if pref == firstListed {
		return firstEpisodeList(hits, seasonNumber)
	}
	lists, _ := episodeListsFor(hits, seasonNumber, pref)
	if a := firstConfirmed(lists); a != nil || pref == confirmedOnly {
		return a
	}
	if len(lists) > 0 {
		return lists[0]
	}
	return nil
}

type listPreference int

const (
	firstListed listPreference = iota
	confirmedElseFirst
	confirmedOnly
)

func firstConfirmed(lists []*episodeAnswer) *episodeAnswer {
	for _, a := range lists {
		if !a.shortfall.mayBeTruncated() {
			return a
		}
	}
	return nil
}

// contentRequest is a selected search result as the resolver sees it: the
// ID/Title/Year all count towards ranking a chain provider's candidates.
func contentRequest(content media.SearchResult) resolver.Request {
	return resolver.Request{
		ID:        content.ID,
		Title:     content.Title,
		Year:      content.Year,
		MediaType: content.Type,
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
// chain described on resolveSeason, returning every provider that has this work
// and can enumerate its seasons, in chain order.
//
// Every hit, not just the first: enumerating seasons does not imply
// enumerating episodes, so the caller needs somewhere to go when its first
// choice cannot answer the second question.
func fallbackSeasonHits(primary provider.Provider, req resolver.Request, wants []int) []*seasonHit {
	hits, _ := fallbackSeasonScan(primary, req, wants)
	return hits
}

// fallbackSeasonScan is fallbackSeasonHits plus whether any provider's lookup
// failed rather than answering, so a caller can tell "the chain lacks it" from
// "the chain could not say". A provider contributes one hit per title
// probeSeasons keeps.
func fallbackSeasonScan(primary provider.Provider, req resolver.Request, wants []int) ([]*seasonHit, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), episodesFallbackTimeout)
	defer cancel()

	fallbacks := agentFallbackProviders(primary)
	// Indexed by provider so the result is provider order, not arrival order.
	hits := make([][]*seasonHit, len(fallbacks))
	failures := make([]bool, len(fallbacks))
	var wg sync.WaitGroup
	for i, fb := range fallbacks {
		wg.Add(1)
		go func(idx int, p provider.Provider) {
			defer wg.Done()
			hits[idx], failures[idx] = probeSeasons(ctx, p, req, wants)
		}(i, fb)
	}
	// Every worker returns at the deadline even when a provider call is still
	// blocked: the calls are wrapped in the same select-on-ctx pattern
	// searchWithContext uses, so this Wait is bounded by the context.
	wg.Wait()

	found := make([]*seasonHit, 0, len(hits))
	for _, perProvider := range hits {
		for _, h := range perProvider {
			debugf("episodes: %T answers for %q (ID %s)", h.provider, h.title, h.id)
			found = append(found, h)
		}
	}
	failed := false
	for _, f := range failures {
		failed = failed || f
	}
	return found, failed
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

func firstEpisodeList(hits []*seasonHit, wantSeason int) *episodeAnswer {
	if lists, _ := episodeListsFor(hits, wantSeason, firstListed); len(lists) > 0 {
		return lists[0]
	}
	return nil
}

func confirmedEpisodeList(hits []*seasonHit, scanFailed bool, season int, title string) (*episodeAnswer, error) {
	lists, listFailed := episodeListsFor(hits, season, confirmedOnly)
	if a := firstConfirmed(lists); a != nil {
		return a, nil
	}
	if len(lists) > 0 {
		return nil, fmt.Errorf("no fallback provider could confirm season %d of %q: %s", season, title, lists[0].shortfall.reason)
	}
	if scanFailed || listFailed {
		return nil, fmt.Errorf("no fallback provider could list season %d of %q: a fallback lookup failed", season, title)
	}
	return nil, nil
}

// episodeLists asks every hit for the requested season's episodes and returns
// the ones that answer, in chain order, and whether any hit's lookup failed
// rather than answering.
//
// It fans out under the same deadline the season scan uses, for the same
// reason: asking up to eleven providers in turn, each against a 30s HTTP
// timeout, is minutes of silence on a degraded chain, and `episodes` exists so
// an agent is never left waiting. The result is in provider order, so it does
// not depend on which provider was quickest.
//
// It is episodeListsFor for a caller that may want a confirmed list, which is
// the preference that asks every reserve it might need.
func episodeLists(hits []*seasonHit, wantSeason int) ([]*episodeAnswer, bool) {
	return episodeListsFor(hits, wantSeason, confirmedElseFirst)
}

// episodeListsFor is episodeLists for a caller with a list preference. A
// first-listed caller reads only the first answer, so a reserve whose answers
// would follow one already in hand, a flagged prefix included, is not asked: it
// could only cost a further lookup budget. A reserve ordered before every
// answer still is, and a caller that prefers or requires a confirmed list keeps
// the confirmation checks.
func episodeListsFor(hits []*seasonHit, wantSeason int, pref listPreference) ([]*episodeAnswer, bool) {
	if len(hits) == 0 {
		return nil, false
	}

	ctx, cancel := context.WithTimeout(context.Background(), episodesFallbackTimeout)
	defer cancel()

	answers := make([]*episodeAnswer, len(hits))
	failures := make([]bool, len(hits))
	var wg sync.WaitGroup
	for i, h := range hits {
		sel, ok := pickSeason(h.seasons, wantSeason)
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
				kind, _ := classifyList(len(eps), err)
				failures[idx] = kind == lookupFailed
				return
			}
			answers[idx] = &episodeAnswer{hit: h, season: sel, episodes: eps, shortfall: shortfall}
		}(i, h, sel)
	}
	wg.Wait()

	// A reserve is asked once, and its answers follow the last hit that shares
	// it, wherever the hits sit relative to each other. It gets its own
	// deadline: retained lookups that used the whole budget must not leave it
	// a cancelled context.
	lastShare := make(map[*candidateReserve]int)
	for i, h := range hits {
		if h.reserve != nil {
			lastShare[h.reserve] = i
		}
	}
	reserveCtx, cancelReserve := context.WithTimeout(context.Background(), episodesFallbackTimeout)
	defer cancelReserve()
	extras := make(map[*candidateReserve][]*episodeAnswer)
	var extrasMu sync.Mutex
	reserveFailed := false
	for i, h := range hits {
		r := h.reserve
		if r == nil || lastShare[r] != i {
			continue
		}
		if slices.ContainsFunc(answers, func(a *episodeAnswer) bool {
			return a != nil && a.hit.reserve == r && !a.shortfall.mayBeTruncated()
		}) {
			continue
		}
		// Answers from this hit or an earlier one come before everything this
		// reserve could add, and a first-listed caller reads only the first.
		if pref == firstListed && slices.ContainsFunc(answers[:i+1], func(a *episodeAnswer) bool { return a != nil }) {
			continue
		}
		// A complete list from an earlier hit outranks anything this reserve
		// could add for every list preference, so asking it only costs time.
		if slices.ContainsFunc(answers[:i], func(a *episodeAnswer) bool {
			return a != nil && !a.shortfall.mayBeTruncated()
		}) {
			continue
		}
		wg.Add(1)
		go func(r *candidateReserve) {
			defer wg.Done()
			found, failed := r.episodeLists(reserveCtx, wantSeason, pref)
			extrasMu.Lock()
			extras[r] = found
			reserveFailed = reserveFailed || failed
			extrasMu.Unlock()
		}(r)
	}
	wg.Wait()

	listed := make([]*episodeAnswer, 0, len(answers))
	for i, a := range answers {
		if a != nil {
			listed = append(listed, a)
		}
		if r := hits[i].reserve; r != nil && lastShare[r] == i {
			listed = append(listed, extras[r]...)
		}
	}
	return listed, reserveFailed || slices.Contains(failures, true)
}

// episodeLists asks the reserve's candidates in turn for wantSeason's
// episodes, fetching a candidate's seasons the first time it is asked and
// skipping any that is not the edition of the first one to answer a season. It
// stops at the first list that is not flagged as possibly truncated, or at the
// first list of any kind for a first-listed caller.
func (r *candidateReserve) episodeLists(ctx context.Context, wantSeason int, pref listPreference) ([]*episodeAnswer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []*episodeAnswer
	failed := false
	for i := range r.candidates {
		if ctx.Err() != nil {
			// The deadline passed: start no more provider calls, and say the
			// remaining candidates went unasked.
			return found, true
		}
		c := &r.candidates[i]
		if r.chosen != nil && !resolver.ConfidentMatch(c.result(), r.chosen.request()) {
			continue
		}
		if !c.probed {
			seasons, err := seasonsWithContext(ctx, r.provider, c.id)
			look := classifySeasonLookup(seasons, err)
			if look.kind == lookupFailed {
				failed = true
				continue
			}
			look.provider, look.id = r.provider, c.id
			c.look, c.probed = look, true
		}
		if c.look.kind != lookupListed {
			continue
		}
		sel, ok := pickSeason(c.look.seasons, wantSeason)
		if !ok {
			failed = failed || c.look.gap == gapShort
			continue
		}
		if ctx.Err() != nil {
			return found, true
		}
		eps, err := episodesWithContext(ctx, r.provider, c.id, sel.ID)
		shortfall := episodeShortfall{}
		if sf := shortfallFor(err); len(eps) > 0 && sf.code != "" {
			shortfall, err = sf, nil
		}
		if err != nil || len(eps) == 0 {
			if kind, _ := classifyList(len(eps), err); kind == lookupFailed {
				failed = true
			}
			continue
		}
		r.chosen = c
		hit := &seasonHit{seasonLookup: c.look, title: c.title, reserve: r}
		found = append(found, &episodeAnswer{hit: hit, season: sel, episodes: eps, shortfall: shortfall})
		if pref == firstListed || !shortfall.mayBeTruncated() {
			break
		}
	}
	return found, failed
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

// seasonHit is one fallback provider's listed answer for a ref.
type seasonHit struct {
	seasonLookup
	title   string
	reserve *candidateReserve
}

// candidateReserve holds a provider's same-work candidates that probeSeasons
// did not keep, shared by every hit it kept from that provider. episodeLists
// asks them, in rank order, only when no kept hit of the provider lists the
// season's episodes in full.
type candidateReserve struct {
	mu         sync.Mutex
	provider   provider.Provider
	candidates []reserveCandidate
	chosen     *reserveCandidate
}

type reserveCandidate struct {
	id, title, year string
	// rank is the candidate's place in the ranked search results, which is the
	// order the reserve asks in.
	rank   int
	probed bool
	look   seasonLookup
}

func (c *reserveCandidate) result() media.SearchResult {
	return media.SearchResult{ID: c.id, Title: c.title, Year: c.year}
}

func (c *reserveCandidate) request() resolver.Request {
	return resolver.Request{ID: c.id, Title: c.title, Year: c.year}
}

// probeSeasons asks one fallback provider whether it has req's work and can
// enumerate its seasons. It returns nothing for "no", including when the
// context expires mid-call. Of several matching candidates the first whose list
// holds every season in wants is returned first, followed by those kept before
// it; otherwise the first that lists any, followed by each later one that lists
// a season in wants the ones kept so far lack or whose list was cut short. Once
// one is kept, a later candidate is considered only when resolver.ConfidentMatch
// takes it for the same work as the ref and every kept candidate (a kept
// candidate's year never widens the ref's, and its title is one later
// candidates must fit even when it has no year). A candidate not yet asked when
// ctx expires is left unasked and failed is set. The
// same-work candidates it does not keep, probed or not, go to the kept hits'
// shared reserve. failed is true when any lookup errored or timed out rather than answering,
// whichever candidates were kept, and when a list that lacks a season in wants
// was cut short.
func probeSeasons(ctx context.Context, p provider.Provider, req resolver.Request, wants []int) (hits []*seasonHit, failed bool) {
	results, err := searchWithContext(ctx, p, req.Title)
	if errors.Is(err, provider.ErrNoResults) {
		return nil, false
	}
	if err != nil {
		debugf("episodes: fallback %T search failed: %v", p, err)
		return nil, true
	}
	var kept []resolver.Request
	reserve := &candidateReserve{provider: p}
	// held are candidates whose season lookup errored, and listed candidates not
	// kept. They are reserved only if they are the work of every hit kept by the
	// end of the scan, so an edition kept later cannot sit beside a sibling one.
	type heldCand struct {
		c  media.SearchResult
		rc reserveCandidate
	}
	var held []heldCand
	defer func() {
		if len(hits) > 0 {
			for _, h := range held {
				if sameWorkAsKept(h.c, req, kept) {
					reserve.candidates = append(reserve.candidates, h.rc)
				}
			}
			slices.SortStableFunc(reserve.candidates, func(a, b reserveCandidate) int { return a.rank - b.rank })
		}
		if len(reserve.candidates) == 0 {
			return
		}
		for _, h := range hits {
			h.reserve = reserve
		}
	}()
	candidates := resolver.Candidates(results, req)
	for i, c := range candidates {
		if !resolver.Matches(c, req) {
			debugf("episodes: fallback %T candidate %q (ID: %s) is not the requested work, skipping", p, c.Title, c.ID)
			continue
		}
		if len(hits) > 0 && !sameWorkAsKept(c, req, kept) {
			debugf("episodes: fallback %T candidate %q (%s, ID: %s) is not the work already kept, skipping", p, c.Title, c.Year, c.ID)
			continue
		}
		// Past the deadline no further candidate is asked: the call would start
		// a provider request after the scan has given up, and an unasked
		// candidate is not a negative answer. The hits kept so far stand, and
		// the scan is reported as unfinished.
		if ctx.Err() != nil {
			debugf("episodes: fallback %T scan deadline passed before candidate %q (ID: %s) was asked", p, c.Title, c.ID)
			failed = true
			if len(hits) > 0 {
				for j, later := range candidates[i:] {
					if resolver.Matches(later, req) && sameWorkAsKept(later, req, kept) {
						reserve.candidates = append(reserve.candidates, reserveCandidate{id: later.ID, title: later.Title, year: later.Year, rank: i + j})
					}
				}
			}
			break
		}
		seasons, err := seasonsWithContext(ctx, p, c.ID)
		look := classifySeasonLookup(seasons, err)
		switch look.kind {
		case lookupFailed:
			failed = true
			held = append(held, heldCand{c: c, rc: reserveCandidate{id: c.ID, title: c.Title, year: c.Year, rank: i}})
		case lookupListed:
			look.provider, look.id = p, c.ID
			listed := &seasonHit{seasonLookup: look, title: c.Title}
			// Each kept candidate is a work later ones are judged against,
			// whether or not it carries a year. Their titles are what keep
			// sibling editions ("The Office (US)" and "(UK)") apart when the
			// ref's own title fits both; a year narrows the window only when
			// the candidate has one.
			keptAs := req
			keptAs.Title = c.Title
			if c.Year != "" {
				keptAs.Year = c.Year
			}
			if listsEverySeason(seasons, wants) {
				kept = append(kept, keptAs)
				for j, later := range candidates[i+1:] {
					if resolver.Matches(later, req) && sameWorkAsKept(later, req, kept) {
						reserve.candidates = append(reserve.candidates, reserveCandidate{id: later.ID, title: later.Title, year: later.Year, rank: i + 1 + j})
					}
				}
				hits = append([]*seasonHit{listed}, hits...)
				return hits, failed
			}
			if look.gap == gapShort {
				failed = true
			}
			if len(hits) == 0 || look.gap == gapShort || addsWantedSeason(hits, seasons, wants) {
				hits = append(hits, listed)
				kept = append(kept, keptAs)
			} else {
				held = append(held, heldCand{c: c, rc: reserveCandidate{id: c.ID, title: c.Title, year: c.Year, rank: i, probed: true, look: look}})
			}
		}
	}
	return hits, failed
}

// sameWorkAsKept judges c against the ref as well as every kept candidate,
// so a kept entry's year cannot widen the window the ref allows. A one-year
// discrepancy with any of them is tolerated; an exact ID match is always the work.
func sameWorkAsKept(c media.SearchResult, req resolver.Request, kept []resolver.Request) bool {
	return resolver.ConfidentMatch(c, req) && !slices.ContainsFunc(kept, func(k resolver.Request) bool {
		return !resolver.ConfidentMatch(c, k)
	})
}

func addsWantedSeason(kept []*seasonHit, seasons []media.Season, wants []int) bool {
	for _, want := range wants {
		if _, listed := pickSeason(seasons, want); !listed {
			continue
		}
		covered := slices.ContainsFunc(kept, func(h *seasonHit) bool {
			_, ok := pickSeason(h.seasons, want)
			return ok
		})
		if !covered {
			return true
		}
	}
	return false
}

func listsEverySeason(seasons []media.Season, wants []int) bool {
	for _, want := range wants {
		if _, ok := pickSeason(seasons, want); !ok {
			return false
		}
	}
	return true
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
