package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"lobster/internal/catalog"
	"lobster/internal/config"
	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
	"lobster/internal/download"
	"lobster/internal/history"
	"lobster/internal/httputil"
	"lobster/internal/media"
	"lobster/internal/player"
	"lobster/internal/playlist"
	"lobster/internal/poster"
	"lobster/internal/provider"
	"lobster/internal/subtitle"
	"lobster/internal/torrentstream"
	"lobster/internal/tui"
	"lobster/internal/ui"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

// searchRun is the default command: lobster <query>
func searchRun(cmd *cobra.Command, args []string) error {
	query := strings.Join(args, " ")

	p := newProvider()

	if query == "" {
		// Launch the rich TUI Dashboard with download manager.
		mgr, cleanup, err := initDownloadManager(cfg)
		if err != nil {
			debugf("download manager init failed (continuing without): %v", err)
		}
		if cleanup != nil {
			defer cleanup()
		}

		for {
			selected, lineup, startIdx, selectedProvider, err := tui.StartApp(p, cfg, newLiveTV(liveTVSources()), mgr, fallbackSearchProviders(p)...)
			if err != nil {
				return err
			}
			if selected == nil {
				return nil // user quit the browser without selecting
			}
			if selectedProvider == nil {
				selectedProvider = p
			}
			if lineup != nil { // a Live TV channel was chosen -> surf the category
				if sp, ok := selectedProvider.(provider.StreamProvider); ok {
					if surfErr := playLiveSurf(sp, lineup, startIdx); errors.Is(surfErr, errSurfBackToList) {
						continue // reopen the browser
					} else {
						return surfErr
					}
				}
			}
			return resolveAndPlay(selectedProvider, *selected, 0, 0)
		}
	}

	debugf("searching for: %s", query)

	return playFlow(p, query)
}

// playFlow handles the full search -> select -> play flow.
func playFlow(p provider.Provider, query string) error {
	results, err := gatherSearchResults(p, fallbackSearchProviders(p), query)
	if err != nil {
		return err
	}

	items := make([]string, len(results))
	for i, r := range results {
		items[i] = provider.FormatDisplayTitle(r)
	}

	for {
		// Select content
		idx, err := ui.Select("Select", items)
		if err != nil {
			return err
		}

		selected := results[idx]
		debugf("selected: %s (ID: %s, type: %s)", selected.Title, selected.ID, selected.Type)

		// Show details and confirm
		detail, err := p.GetDetails(selected.ID)
		if err != nil {
			debugf("could not fetch details: %v", err)
		} else {
			printDetail(selected, detail)
		}

		ok, err := ui.Confirm("Play this?")
		if err != nil {
			return err
		}
		if ok {
			return resolveAndPlay(p, selected, 0, 0)
		}
		// User declined — loop back to selection
		fmt.Fprintln(os.Stderr)
	}
}

// Detail pane styles.
var (
	detailTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8F8F2"))
	detailYear  = lipgloss.NewStyle().Foreground(lipgloss.Color("#6272A4"))
	detailType  = lipgloss.NewStyle().Foreground(lipgloss.Color("#BD93F9"))
	detailDot   = lipgloss.NewStyle().Foreground(lipgloss.Color("#6272A4")).SetString(" • ")
	detailStar  = lipgloss.NewStyle().Foreground(lipgloss.Color("#F1FA8C"))
	detailLabel = lipgloss.NewStyle().Foreground(lipgloss.Color("#6272A4"))
	detailValue = lipgloss.NewStyle().Foreground(lipgloss.Color("#F8F8F2"))
	detailDesc  = lipgloss.NewStyle().Foreground(lipgloss.Color("#BFBFBF"))
)

// printDetail displays content metadata to stderr with poster on the left
// and details on the right. Layout is responsive to terminal width.
func printDetail(r media.SearchResult, d *media.ContentDetail) {
	termWidth := 80
	if w, _, err := term.GetSize(int(os.Stderr.Fd())); err == nil && w > 0 {
		termWidth = w
	}

	// Poster: 35% of width, capped at 40 cols
	posterCols := termWidth * 35 / 100
	if posterCols > 40 {
		posterCols = 40
	}
	if posterCols < 15 {
		posterCols = 15
	}
	posterRows := posterCols * 3 / 4

	textWidth := termWidth - posterCols - 8
	if r.Poster == "" {
		textWidth = termWidth - 4
	}
	if textWidth < 30 {
		textWidth = 30
	}

	// Build styled text lines
	var lines []string

	// Title + year
	title := detailTitle.Render(r.Title)
	if r.Year != "" {
		title += " " + detailYear.Render("("+r.Year+")")
	}
	lines = append(lines, title)

	// Type badge
	var typeLine string
	if r.Type == media.TV {
		typeLine = detailType.Render("TV Series")
		if r.Seasons > 0 {
			typeLine += detailDot.String() + fmt.Sprintf("%d Seasons", r.Seasons)
		}
		if r.Episodes > 0 {
			typeLine += detailDot.String() + fmt.Sprintf("%d Episodes", r.Episodes)
		}
	} else {
		typeLine = detailType.Render("Movie")
		dur := d.Duration
		if dur == "" {
			dur = r.Duration
		}
		if dur != "" {
			typeLine += detailDot.String() + dur
		}
	}
	lines = append(lines, typeLine, "")

	// Rating
	if d.Rating != "" {
		lines = append(lines, detailStar.Render("★ "+d.Rating))
	}

	// Metadata
	if len(d.Genre) > 0 {
		lines = append(lines, detailLabel.Render("Genre:")+" "+detailValue.Render(strings.Join(d.Genre, ", ")))
	}
	if d.Released != "" {
		lines = append(lines, detailLabel.Render("Released:")+" "+detailValue.Render(d.Released))
	}
	if d.Country != "" {
		lines = append(lines, detailLabel.Render("Country:")+" "+detailValue.Render(d.Country))
	}

	// Description (word-wrapped)
	if d.Description != "" {
		lines = append(lines, "")
		desc := detailDesc.Width(textWidth).Render(d.Description)
		lines = append(lines, strings.Split(desc, "\n")...)
	}

	// Render poster + text side by side (Kitty or half-block)
	fmt.Fprintln(os.Stderr)
	output := poster.RenderSideBySide(r.Poster, posterCols, posterRows, lines)
	fmt.Fprintln(os.Stderr, " "+output)
	fmt.Fprintln(os.Stderr)
}

// The TUI's download dialog cannot build the fallback chain itself: that needs
// the configured primary and the health store, both of which live in cmd.
// Without this wiring the dialog is an error message for any primary that
// cannot enumerate episodes.
//
// It is wired here rather than in searchRun because searchRun reopens the
// browser in a loop, and Bubble Tea does not wait for its Cmd goroutines at
// shutdown — a leaked fetchEpisodes could still be reading this var while the
// next iteration wrote it. The value was the same both times, so nothing
// misbehaved, but it was an unsynchronised write to a package var all the
// same. Assigning once, before any goroutine exists, removes the question.
func init() {
	tui.EpisodeListFallback = tuiEpisodeListFallback
}

// tuiEpisodeListFallback is tui.EpisodeListFallback: the chain's answer for a
// season the TUI's own provider could not list.
func tuiEpisodeListFallback(prov provider.Provider, item media.SearchResult, seasonNumber int) ([]media.Episode, bool, error) {
	item, err := identifyCatalogueRow(prov, item)
	if err != nil {
		return nil, false, err
	}
	if w, ok := prov.(*catalog.Provider); ok {
		prov = w.Unwrap()
	}
	answers := fallbackEpisodeAnswers(prov, item, seasonNumber)
	if a := pickEpisodeAnswer(answers, seasonNumber, wholeOrGapped); a != nil {
		return a.episodes, a.shortfall.gap, nil
	}
	if a := pickEpisodeAnswer(answers, seasonNumber, anyEpisodeAnswer); a != nil {
		return nil, false, fmt.Errorf("%w: the fallback list for season %d of %q may be cut short: %s",
			provider.ErrIncompleteEpisodeList, seasonNumber, item.Title, a.shortfall.reason)
	}
	return nil, false, fmt.Errorf("no fallback provider could list season %d of %q", seasonNumber, item.Title)
}

func wholeOrGapped(a *episodeAnswer) bool {
	return a.shortfall.code == "" || a.shortfall.gap
}

// episodeIndex is the position of the episode numbered n, or -1. It is the
// one lookup that decides whether a request is honoured or refused, so it is
// named rather than repeated: leaving the index at its zero value on a miss is
// exactly how a request for episode 47 came back as a successful play of
// episode 1.
func episodeIndex(episodes []media.Episode, n int) int {
	for i, ep := range episodes {
		if ep.Number == n {
			return i
		}
	}
	return -1
}

// seasonIndex is episodeIndex for seasons, or -1.
func seasonIndex(seasons []media.Season, n int) int {
	for i, s := range seasons {
		if s.Number == n {
			return i
		}
	}
	return -1
}

// selectItem is ui.Select as a package var, seamed like agentProvider and
// newPlayer so a test can drive the season and episode menus without a
// terminal. The menus are not decoration: a provider that cannot enumerate
// episodes used to fabricate a list, and the only way to check that the list
// now offered is a real one is to look at what the menu was handed.
var selectItem = ui.Select

// resolveAndPlay handles season/episode selection for TV and then plays.
func resolveAndPlay(p provider.Provider, selected media.SearchResult, season, episode int) error {
	// Selection time is the first moment the content type is known on every
	// path into playback: one interactive search returns movies and series
	// interleaved, so the type cannot be settled when newProvider builds the
	// primary. See routeByType (cmd/typeroute.go) for why this funnel is where
	// it belongs.
	//
	// Only the provider handle and the ID used to *ask* it for a stream move:
	// `selected` stays exactly the row the user picked. History and the resume
	// checkpoint key on (ID, Season, Episode) — history.Save matches a row on
	// those three (internal/history/history.go) and playStream looks the
	// resume position up the same way — so filing a watch under the routed ID
	// would make a film's identity depend on whether a 5s YTS lookup answered
	// inside its deadline: the next launch would not find the position it
	// stored, and a second row would accumulate for one title. The selection's
	// own ID does not depend on a network call, so it is the stable one.
	//
	// Only the movie route moves the ID. The series branch hands `sel` back
	// untouched on both of its paths, which is why the TV code below can go on
	// using selected.CallID() for the provider calls.
	selected, err := identifyCatalogueRow(p, selected)
	if err != nil {
		return err
	}
	if w, ok := p.(*catalog.Provider); ok {
		p = w.Unwrap()
	}
	p, routed := routeByType(p, selected)

	routedAway := routed.ID != selected.ID
	callID := selected.CallID()
	if routed.ID == selected.ID {
		routed.ID = callID
	}
	errUnresolved := fmt.Errorf("%q is not on this provider", selected.Title)

	episodeID := ""
	title := selected.Title

	// chainPrimary is the provider that was configured, kept apart from p
	// because the episode-list recovery below rebinds p to whichever chain
	// member could answer. The fallback chain is built by *excluding* its
	// argument (fallbackProviders, cmd/fallback.go), so passing the rebound p
	// to anything that builds one would drop the single provider proven to
	// have this show, this season and this episode list, and add back the
	// primary that could not list it.
	chainPrimary := p

	// Live channels are endless streams; ffmpeg-to-file would never finish.
	if _, isLive := p.(*provider.LiveTV); isLive && flagDownload != "" {
		return fmt.Errorf("live channels cannot be downloaded")
	}

	if selected.Type == media.TV {
		// Get seasons
		stopSeasons := ui.StartSpinner("Fetching seasons...")
		var seasons []media.Season
		err := errUnresolved
		primaryLook := seasonLookup{provider: p, id: callID, kind: lookupAbsent}
		if !selected.Unresolved {
			seasons, err = p.GetSeasons(callID)
			primaryLook = classifySeasonLookup(seasons, err)
			primaryLook.provider, primaryLook.id = p, callID
		}
		stopSeasons()
		seasonsPartial := false
		if err != nil && len(seasons) > 0 && errors.Is(err, provider.ErrIncompleteEpisodeList) {
			seasonsPartial = true
			warnf("%s could not list every season of %q, so the season list may be short: %v", providerLabel(p), title, err)
			err = nil
		}
		if err != nil || len(seasons) == 0 {
			// Primary provider can't resolve seasons — try fallback stream
			debugf("primary provider seasons failed: %v, trying fallbacks", err)
			fmt.Fprintf(os.Stderr, "Provider has no season data, trying fallbacks...\n")
			// The resolver builds the episode ID from numbers, so a season
			// and an episode are both needed; the interactive flow reaches
			// here with neither, and nothing later asks. Ask for what is
			// missing, or refuse where nobody can be asked, rather than let
			// the TV id be requested as a movie.
			var askErr error
			if season, episode, askErr = askSeasonEpisode(chainPrimary, selected, season, episode); askErr != nil {
				return askErr
			}
			// A requested season has to exist somewhere before the resolver is
			// asked for it. tryFallbackStream resolves a StreamProvider by
			// NUMBER — the episode ID is built arithmetically from season and
			// episode (internal/resolver/probe.go) — so it will happily stream
			// season 5 of a show that has three, and the run then reports a
			// finished watch of a season nobody has. That is the
			// silent-substitution bug this path exists to prevent, one branch
			// over, and it is also `episodes --season 5` answering no_results
			// about the very ref `play --season 5` just played.
			//
			// Only positive evidence refuses, and a lookup that failed is not
			// evidence. If some chain member enumerated
			// seasons and none carries this one, the number is wrong. If
			// nothing in the chain can enumerate at all, there is no evidence
			// either way, and refusing would break the case this branch is
			// for: a StreamProvider that serves episodes without ever listing
			// them. Note the residual asymmetry that leaves — `episodes` still
			// answers no_results there, because it has no list to print, while
			// `play` goes ahead on a number the user supplied.
			if season > 0 {
				if res := resolveSeason(chainPrimary, contentRequest(selected), primaryLook, season); res.verdict == seasonAbsent {
					return seasonNotFound(res, season, title)
				}
			}
			fbStream, fbErr := tryOwnerThenFallbackStream(chainPrimary, selected, season, episode)
			if fbErr != nil {
				// The resolver's failure is the cause, and `err` is not.
				//
				// This returned `fmt.Errorf("getting seasons: %w", err)` — the
				// primary's complaint about enumerating seasons, which is the
				// very condition this branch exists to continue past.
				// validateSeasonEpisode logs "deferring to the resolver"
				// (cmd/play.go) and lets the request through precisely because
				// that error is not fatal; resurfacing it here as the final
				// cause sends the reader to look at season listings when the
				// answer is that no source can serve the stream. It cost real
				// debugging time on a live KAMUI ref whose nine-provider
				// digest was sitting in fbErr the whole time.
				//
				// A swallowed-and-superseded error must not outlive the step
				// that superseded it, so the superseded one goes to the debug
				// log and the resolver's own verdict — report and all — is
				// returned.
				debugf("resolve failed after the primary could not enumerate seasons (superseded primary error: %v)", err)
				return fbErr
			}
			return playStream(fbStream, title, selected, season, episode)
		}

		if len(seasons) == 0 {
			return fmt.Errorf("no seasons found")
		}

		// providerID is the key p answers to. It starts as the row's CallID
		// and follows p if either recovery below moves playback to a chain
		// provider. selected.ID stays put: it is the identity history is
		// keyed on (cmd/session.go), so it has to mean the same work whichever
		// provider ended up answering this run.
		providerID := callID

		// Select season (or use provided)
		seasonIdx := 0
		if season > 0 {
			// A requested number absent from a list the provider really did
			// return is an error, not a fallback to index 0. Leaving it at 0
			// played season one and reported success, so the caller was told
			// it got the season it asked for.
			seasonIdx = seasonIndex(seasons, season)
			if seasonIdx < 0 {
				// One season list is not the show. VidNest's GetSeasons stops
				// at the first season it cannot probe for streams, so a real,
				// non-empty list can still be short of the show — and
				// `episodes` already asks the rest of the chain before
				// refusing. Making the same move here is what keeps the two
				// commands agreeing on one ref: without it, `episodes --season
				// 5` printed the season and `play --season 5` answered "not
				// found", pointing the caller at the command that had just
				// listed it.
				//
				// The season comes from a chain provider's own list, so
				// playback moves to that provider — the same rule the
				// episode-list recovery below follows, and for the same
				// reason: the numbers offered are numbers it will honour. Only
				// the provider-call key moves with it, never selected.ID.
				res := resolveSeason(chainPrimary, contentRequest(selected), primaryLook, season)
				ok := res.verdict == seasonFound
				alt, altSel := res.answer(), res.season
				altSeasons := alt.seasons
				underSequelNumber := ok && altSel.Number != season && !alt.fromPrimary
				var sequelList *episodeAnswer
				if underSequelNumber {
					sequelList = fallbackEpisodeList(chainPrimary, selected, season)
					if sequelList != nil && episode > 0 && episodeIndex(sequelList.episodes, episode) < 0 {
						sequelList = nil
					}
				}
				if (!ok && res.verdict != seasonAbsent) || (underSequelNumber && sequelList == nil) {
					debugf("season %d is absent from a partial season list or listed only as a sequel entry's season %d; trying the fallback chain by number", season, altSel.Number)
					var askErr error
					if season, episode, askErr = askSeasonEpisode(chainPrimary, selected, season, episode); askErr != nil {
						return askErr
					}
					fbStream, fbErr := tryFallbackStream(chainPrimary, selected, season, episode)
					if fbErr != nil {
						return fbErr
					}
					return playStream(fbStream, title, selected, season, episode)
				}
				if !ok {
					return seasonNotFound(res, season, title)
				}
				if sequelList != nil {
					debugf("season %d listed by %T as its season %d", season, sequelList.hit.provider, sequelList.season.Number)
					p, providerID, seasonsPartial = sequelList.hit.provider, sequelList.hit.id, sequelList.hit.partial
					seasons, seasonIdx = []media.Season{{ID: sequelList.season.ID, Number: season}}, 0
				} else if alt.fromPrimary && altSel.Number != season {
					debugf("season %d listed by the primary as its season %d", season, altSel.Number)
					seasons, seasonIdx = []media.Season{{ID: altSel.ID, Number: season}}, 0
				} else {
					debugf("season %d recovered from %T", altSel.Number, alt.provider)
					p, providerID, seasons, seasonsPartial = alt.provider, alt.id, altSeasons, alt.partial
					// The season came out of this very list, so the lookup cannot
					// miss; clamp anyway rather than index with -1.
					if seasonIdx = seasonIndex(seasons, altSel.Number); seasonIdx < 0 {
						seasonIdx = 0
					}
				}
			}
		} else {
			seasonItems := make([]string, len(seasons))
			for i, s := range seasons {
				seasonItems[i] = fmt.Sprintf("Season %d", s.Number)
			}

			// In download mode, offer multi-season batch options
			if flagDownload != "" && len(seasons) > 1 {
				batchItems := []string{
					"Download all seasons",
					"Download season range (e.g. 1-3)",
				}
				seasonItems = append(batchItems, seasonItems...)
			}

			seasonIdx, err = selectItem("Season", seasonItems)
			if err != nil {
				return err
			}

			// Handle multi-season batch options
			if flagDownload != "" && len(seasons) > 1 {
				if seasonIdx == 0 {
					return batchDownloadMultiSeason(p, selected, seasons)
				} else if seasonIdx == 1 {
					for {
						rangeInput, err := ui.Input("Season range")
						if err != nil {
							return err
						}
						matched, err := parseSeasonRange(rangeInput, seasons)
						if err != nil {
							fmt.Fprintf(os.Stderr, "Invalid range: %v\n", err)
							continue
						}
						if len(matched) == 0 {
							fmt.Fprintln(os.Stderr, "No seasons matched the range.")
							continue
						}
						return batchDownloadMultiSeason(p, selected, matched)
					}
				}
				// Offset index by 2 for injected batch options
				seasonIdx -= 2
			}
		}

		selectedSeason := seasons[seasonIdx]
		debugf("season: %d (ID: %s)", selectedSeason.Number, selectedSeason.ID)

		// Get episodes
		stopEps := ui.StartSpinner("Fetching episodes...")
		episodes, err := p.GetEpisodes(providerID, selectedSeason.ID)
		stopEps()

		// A prefix the provider measured and flagged is an answer, not a
		// failure. provider.ErrIncompleteEpisodeList is documented as "here is
		// what was measured, do not treat it as the end"
		// (internal/provider/errors.go) and arrives *alongside* a usable list:
		// `episodes` keeps it and warns (shortfallFor, cmd/episodes.go), and so
		// does the chain scan (firstEpisodeList, same file). This call site
		// read any non-nil error as "no list at all", which is how AnimeOnsen's
		// twelve measured episodes were thrown away, playback handed to a chain
		// that cannot stream the show, and the run killed with "animeonsen
		// cannot list season 1 of ..." about a list it was holding. Nothing
		// played, so no subtitle search ran either — the absent subtitles
		// reported against this source were an absent playback.
		//
		// The requested episode has to be inside the measured prefix. A list
		// that says it may be short is not evidence that an episode above it
		// does not exist, so that case still falls through to the recovery
		// below, which needs no list.
		partialList := false
		if provider.PartialEpisodeList(episodes, err) &&
			(episode == 0 || episodeIndex(episodes, episode) >= 0) {
			warnPartialSeason(p, selectedSeason, title, shortfallFor(err).reason)
			partialList = !provider.IsCatalogueGap(err)
			err = nil
		}

		if err != nil || len(episodes) == 0 {
			// The primary has season data but cannot enumerate this season's
			// episodes. MovieBox and VidNest are exactly that shape: their
			// season counts are measured while their episode listings are
			// not available at all, and they now say so rather than
			// generating a list nobody can tell from a real one.
			//
			// Ask the chain for the list first, exactly as `episodes` does.
			// A list is what most of this function needs: interactive use
			// passes no --episode at all, so without one there is no menu to
			// offer and every show under such a primary is an error. It also
			// buys back playlist continuity — a session built from a real
			// list can go to the next episode, which a single resolved stream
			// cannot.
			//
			// The list is a chain provider's own, so playback moves to that
			// provider too: the numbers offered are numbers it will honour.
			// Only the provider-call key moves with it, not selected.ID.
			debugf("primary provider episodes failed: %v (%d episodes), trying fallbacks", err, len(episodes))
			fmt.Fprintf(os.Stderr, "Provider has no episode list, trying fallbacks...\n")

			answer := fallbackEpisodeList(chainPrimary, selected, selectedSeason.Number)
			// A requested episode must be in the list before the session is
			// built on it. A chain provider can have a real but shorter list
			// than the show — a currently-airing season, say — and playing
			// the nearest entry instead is the silent-substitution bug this
			// whole path exists to prevent. When the number is absent the
			// resolver below still gets its turn, and it needs no list.
			if answer != nil && (episode == 0 || episodeIndex(answer.episodes, episode) >= 0) {
				debugf("episode list recovered from %T (%d episodes)", answer.hit.provider, len(answer.episodes))
				p = answer.hit.provider
				providerID = answer.hit.id
				seasonsPartial = answer.hit.partial
				if answer.season.Number == selectedSeason.Number {
					seasons = answer.hit.seasons
					// The season came out of this very list, so the lookup
					// cannot miss; clamp anyway rather than index with -1.
					if seasonIdx = seasonIndex(seasons, answer.season.Number); seasonIdx < 0 {
						seasonIdx = 0
					}
					selectedSeason = answer.season
				} else {
					// A sequel entry's list: history, resume and subtitles keep the requested season.
					selectedSeason = media.Season{ID: answer.season.ID, Number: selectedSeason.Number}
					seasons, seasonIdx = []media.Season{selectedSeason}, 0
				}
				episodes = answer.episodes
				if answer.shortfall.code != "" {
					warnPartialSeason(p, selectedSeason, title, answer.shortfall.reason)
					partialList = !answer.shortfall.gap
				}
				err = nil
			} else if episode > 0 {
				// A caller who already knows which episode it wants does not
				// need a list: the fallback resolver reaches a StreamProvider
				// through Watch with an episode ID built arithmetically from
				// season and episode (tryStreamProviderFallback,
				// internal/resolver/probe.go), so this mirrors the branch
				// above for a primary that cannot enumerate seasons.
				//
				// chainPrimary, not p: the season recovery above may already
				// have moved p to a chain member, and the chain excludes
				// whoever it is handed. That member has this show; the
				// configured primary is the one that could not answer.
				fbStream, fbErr := tryOwnerThenFallbackStream(chainPrimary, selected, selectedSeason.Number, episode)
				if fbErr == nil {
					return playStream(fbStream, title, selected, selectedSeason.Number, episode)
				}
				// The same rule as the seasons branch above, and it was broken
				// the same way: fbErr was logged and dropped, and control fell
				// into the gate below, which reports the *primary's*
				// episode-listing error — the step this branch had already
				// decided was survivable. The resolver ran last and knows
				// most, so its verdict is the one that goes back.
				//
				// What that gives up is the gate's remedy sentence ("list them
				// with 'lobster episodes --ref ...'"), and giving it up is
				// right here: by this point fallbackEpisodeList has already
				// asked the same chain for the same list and failed, so the
				// remedy pointed the caller at a command that had just run
				// inside this one.
				debugf("resolve failed after the primary could not list season %d's episodes (superseded primary error: %v)", selectedSeason.Number, err)
				return fbErr
			}
		}
		if err != nil || len(episodes) == 0 {
			// A list that arrived with an error is not a list: the provider
			// said it could not finish, and treating the part it managed as
			// the season is the fabrication bug in another form — a menu two
			// entries long for a 22-episode season, a playlist that ends
			// early, and success reported throughout. err is cleared above
			// when the chain supplies a real list, which is the only way past
			// this gate with something in hand.
			//
			// Out of options, so say who could not answer and what to do
			// instead. "episode listing unavailable" on its own leaves a user
			// under a MovieBox or VidNest primary with a dead end.
			//
			// `episodes` is not a second search — the recovery above already
			// asked the same chain — but it is a different report: it prints
			// the seasons and the episode numbers a chain provider does have
			// (fallbackSeasonHits/firstEpisodeList, cmd/episodes.go). That is
			// what a caller needs here, because this path refuses a requested
			// number the chain's list lacks rather than substituting a
			// neighbour, and a refusal is only actionable once you can see
			// which numbers exist.
			//
			// The --episode hint is only offered when no episode was
			// requested: with one, tryFallbackStream just failed above, so
			// suggesting it would send the caller back to what did not work.
			remedy := "list them with 'lobster episodes --ref ...', which asks every fallback provider"
			if episode == 0 {
				remedy += ", or pass --episode N to play a known episode without a list"
			}
			if err != nil {
				return fmt.Errorf("%s cannot list season %d of %q: %w (%s)", providerLabel(p), selectedSeason.Number, title, err, remedy)
			}
			return fmt.Errorf("%s returned no episodes for season %d of %q (%s)", providerLabel(p), selectedSeason.Number, title, remedy)
		}

		// Select episode (or use provided)
		episodeIdx := 0
		if episode > 0 {
			// Same rule as the season above, and the same bug: an episode
			// missing from a real list silently played episode one. The list
			// being unavailable is a different case entirely and was handled
			// above by handing the request to the fallback resolver, which
			// needs no list — so refusing here cannot break a provider that
			// never enumerates episodes.
			episodeIdx = episodeIndex(episodes, episode)
			if episodeIdx < 0 {
				return fmt.Errorf("season %d of %q has no episode %d (list them with 'lobster episodes --ref ...')", selectedSeason.Number, title, episode)
			}
		} else {
			episodeItems := make([]string, len(episodes))
			for i, ep := range episodes {
				if ep.Title != "" {
					episodeItems[i] = fmt.Sprintf("Episode %d: %s", ep.Number, ep.Title)
				} else {
					episodeItems[i] = fmt.Sprintf("Episode %d", ep.Number)
				}
			}

			// In download mode, offer batch options
			if flagDownload != "" {
				batchItems := []string{"Download all episodes", "Download range (e.g., 1-5)"}
				episodeItems = append(batchItems, episodeItems...)
			}

			episodeIdx, err = selectItem("Episode", episodeItems)
			if err != nil {
				return err
			}

			// Handle batch options
			if flagDownload != "" {
				if episodeIdx == 0 {
					// Download all episodes
					return batchDownload(chainPrimary, selected, episodes, selectedSeason)
				} else if episodeIdx == 1 {
					// Download range
					for {
						rangeInput, err := ui.Input("Episode range")
						if err != nil {
							return err
						}
						matched, err := parseEpisodeRange(rangeInput, episodes)
						if err != nil {
							fmt.Fprintf(os.Stderr, "Invalid range: %v\n", err)
							continue
						}
						if len(matched) == 0 {
							fmt.Fprintln(os.Stderr, "No episodes matched the range.")
							continue
						}
						return batchDownload(chainPrimary, selected, matched, selectedSeason)
					}
				}
				// Offset index by 2 for injected batch options
				episodeIdx -= 2
			}
		}

		selectedEpisode := episodes[episodeIdx]
		debugf("episode: %d (ID: %s)", selectedEpisode.Number, selectedEpisode.ID)

		// Create a playlist session for continuous playback
		sess := newPlaybackSession(p, selected, providerID, chainPrimary, seasons, episodes, seasonIdx, episodeIdx, partialList, seasonsPartial)
		cachedServerName = ""
		return runPlaybackLoop(sess)
	}

	// If provider supports direct streaming, skip embed+extract step.
	if sp, ok := p.(provider.StreamProvider); ok {
		debugf("primary provider: %T (StreamProvider)", p)
		stopStream := ui.StartSpinner("Negotiating stream servers...")
		var servers []media.Server
		err := errUnresolved
		if !selected.Unresolved || routedAway {
			servers, err = p.GetServers(routed.ID, episodeID)
		}
		stopStream()
		if err != nil || len(servers) == 0 {
			if err != nil {
				debugf("GetServers failed: %v", err)
			}
			// Try fallback immediately
			fmt.Fprintf(os.Stderr, "Primary provider failed, trying fallback...\n")
			fbStream, fbErr := tryFallbackStream(p, selected, season, episode)
			if fbErr != nil {
				if err != nil {
					return fmt.Errorf("getting servers: %w", err)
				}
				return fmt.Errorf("no servers found")
			}
			return playStream(fbStream, title, selected, season, episode)
		}

		stopWatch := ui.StartSpinner(fmt.Sprintf("Fetching %s media stream...", title))
		defer stopWatch()

		// YTS: an explicit server name beats --quality in pickTorrent.
		ordered := orderServers(preferQualityServers(servers, cfg.Quality), cfg.Provider)
		var stream *media.Stream
		for _, srv := range ordered {
			debugf("trying server (watch): %s (ID: %s)", srv.Name, srv.ID)
			stream, err = sp.Watch(routed.ID, episodeID, srv.Name, cfg.Quality)
			if err != nil {
				debugf("server %s watch failed: %v", srv.Name, err)
				fmt.Fprintf(os.Stderr, "Server %s failed, trying next...\n", srv.Name)
				continue
			}
			debugf("stream URL: %s (server: %s)", stream.URL, srv.Name)
			break
		}
		if stream == nil {
			stopWatch()
			// Try fallback providers
			fmt.Fprintf(os.Stderr, "Primary provider failed, trying fallback...\n")
			fbStream, err := tryFallbackStream(p, selected, season, episode)
			if err != nil {
				return fmt.Errorf("all servers failed for %s", title)
			}
			stream = fbStream
		} else {
			stopWatch()
		}
		return playStream(stream, title, selected, season, episode)
	}

	// Skip primary provider's embed+extract (unreliable) and go straight to
	// fallback StreamProviders (Soap2Day, etc.) for stream resolution.
	debugf("resolving stream via fallback providers for %s", title)
	stopStream := ui.StartSpinner(fmt.Sprintf("Fetching %s media stream...", title))
	fbStream, err := tryFallbackStream(p, selected, season, episode)
	stopStream()
	if err != nil {
		debugf("fallback failed: %v", err)
		hint := ""
		if _, isFlixHQWS := p.(*provider.FlixHQWS); isFlixHQWS {
			hint = "\nTip: try --base tbcpl or --base yts for better stream availability"
		}
		return fmt.Errorf("all providers failed for %s: %w%s", title, err, hint)
	}
	return playStream(fbStream, title, selected, season, episode)
}

// newTorrentServer stands up the loopback torrent server. A package var so a
// test can stand in a server without starting a torrent client or joining a
// swarm.
var newTorrentServer = func(opts torrentstream.Options) (torrentServer, error) {
	s, err := torrentstream.New(opts)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// torrentServer is what serveTorrent needs from torrentstream.Server.
type torrentServer interface {
	Serve(magnet string) (string, error)
	Close() error
	DataDir() string
}

// newPlayer constructs the player playStream launches. A package var, seamed
// like agentProvider and agentResolveAndPlay (cmd/play.go), so tests can
// exercise playStream's post-playback handling without a real media player.
var newPlayer = player.New

// serveTorrent stands up the local torrent server for a magnet and returns a
// copy of stream pointing at its loopback URL (a non-magnet is returned as
// is). The cleanup is never nil. Shared by playStream and the session loop.
func serveTorrent(stream *media.Stream) (*media.Stream, func(), error) {
	noop := func() {}
	if !torrentstream.IsMagnet(stream.URL) {
		return stream, noop, nil
	}
	fmt.Fprintln(os.Stderr, "Torrent source: joining swarm — your IP is visible to its peers.")
	// The data directory is where tens of gigabytes may land, so it is
	// not lobster's to pick silently: torrent_dir names it, and an empty
	// value lets torrentstream choose a place on the user's home volume.
	torrentDir, err := cfg.ExpandTorrentDir()
	if err != nil {
		return nil, noop, fmt.Errorf("resolving torrent_dir: %w", err)
	}
	// WholeFile is what separates the two callers for the free-space check:
	// the server is stood up before the --download branch, so a magnet does
	// reach the download path, and a download that cannot fit should be
	// refused rather than warned about — it has no useful partial outcome.
	// Plain playback writes only what is watched, so it is warned and
	// allowed to start.
	ts, err := newTorrentServer(torrentstream.Options{
		DataDir:   torrentDir,
		Warnf:     warnf,
		WholeFile: flagDownload != "",
	})
	if err != nil {
		return nil, noop, fmt.Errorf("starting torrent stream: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Torrent data: %s (removed when playback ends)\n", ts.DataDir())

	stopT := ui.StartSpinner("Fetching torrent metadata...")
	localURL, err := ts.Serve(stream.URL)
	stopT()
	if err != nil {
		_ = ts.Close()
		return nil, noop, fmt.Errorf("torrent stream: %w", err)
	}
	debugf("torrent serving at %s", localURL)
	// Copy rather than mutate: the caller's stream is reused for history.
	local := *stream
	local.URL = localURL
	local.Referer = ""
	local.LocalTorrent = true
	fmt.Fprintln(os.Stderr, "Buffering — playback starts once the first pieces arrive.")
	return &local, func() { _ = ts.Close() }, nil
}

// playStream handles all post-stream-resolution logic: JSON output, subtitle
// download, download mode, playback, and history saving.
func playStream(stream *media.Stream, title string, selected media.SearchResult, season, episode int) error {
	// JSON output mode
	if flagJSON {
		// A magnet reaches here from any path that does not go through the
		// per-type route: `--base yts` makes YTS the primary, and
		// torrent_fallback puts it in the fallback chain. Emitting it as
		// "url" would hand the caller a URI nothing consuming --json can
		// open. Standing up the local torrent server instead is no answer
		// either — its loopback URL dies with this process, which exits as
		// soon as the JSON is printed — so say so and name the flag that
		// works. Guarding here rather than at each arrival covers all of
		// them, including any added later.
		if torrentstream.IsMagnet(stream.URL) {
			return jsonMagnetRefusal(title, selected.Type, season, episode)
		}
		warnQuality(stream)
		return outputJSON(stream, title)
	}
	warnQuality(stream)

	// Download multiple tracks so the user can cycle with 'j' in mpv.
	var subFiles []string
	if !flagNoSubs {
		external, asked := externalSubs(selected.Title, season, episode)
		subs := subtitle.FilterByEpisode(
			mergeSubtitles(
				subtitle.Filter(stream.Subtitles, cfg.SubsLanguage),
				external,
			),
			season, episode,
		)
		// Limit to 3 subtitle downloads to avoid stream URL expiry.
		if len(subs) > 3 {
			subs = subs[:3]
		}
		if len(subs) == 0 {
			reportNoSubtitles(title, asked)
		}
		if len(subs) > 0 {
			tmpDir, err := subtitle.NewTempDir()
			if err == nil {
				defer tmpDir.Cleanup()
				for _, sub := range subs {
					f, err := subtitleDownload(tmpDir, sub, season, episode)
					if err != nil {
						debugf("subtitle download failed (%s): %v", sub.Label, err)
						continue
					}
					debugf("subtitle file: %s (%s)", f, sub.Label)
					subFiles = append(subFiles, f)
				}
			}
		}
	}

	// A magnet is not something a player or ffmpeg can open. Stand up the local
	// torrent server, which downloads pieces in reading order and serves the
	// film over loopback, then carry on with an ordinary HTTP URL.
	stream, closeTorrent, err := serveTorrent(stream)
	if err != nil {
		// No other source is reachable from here — the selection is already
		// made — so name the work and point at what the user can change.
		return fmt.Errorf("%s: %w; try another --quality or a different --base", title, err)
	}
	defer closeTorrent()

	// Download mode
	if flagDownload != "" {
		dlSub := ""
		if len(subFiles) > 0 {
			dlSub = subFiles[0]
		}
		baseDir, err := resolveDownloadBaseDir(flagDownload)
		if err != nil {
			return fmt.Errorf("resolving download dir: %w", err)
		}
		outputDir := resolveDownloadOutputDir(baseDir, selected, season)
		outputPath, err := download.Download(stream, title, outputDir, dlSub)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Downloaded: %s\n", outputPath)
		return nil
	}

	// Play
	var startPos float64
	if flagContinue && cfg.History {
		entries, _ := history.Load()
		for _, e := range entries {
			if e.ID == selected.ID && e.Season == season && e.Episode == episode {
				startPos = resumePosition(e)
				if startPos == 0 && e.Position > 0 {
					debugf("stored position %.0fs is at the end of a %.0fs file; starting over", e.Position, e.Duration)
				} else {
					debugf("resuming from position: %.0fs", startPos)
				}
				break
			}
		}
	}

	p2 := newPlayer(cfg.Player, cfg.AudioLanguage)
	if !p2.Available() {
		return player.NotFoundError(cfg.Player)
	}

	// Periodic checkpoints while playback runs: a hard shutdown (power cut,
	// kernel panic) kills the player and this process together, so waiting
	// for Play to return would lose the whole watch position.
	if cfg.History {
		if cp, ok := p2.(player.Checkpointer); ok {
			cp.SetCheckpoint(historyCheckpoint(selected.ID, selected.Title, selected.Type, season, episode))
		}
	}

	result, playErr := p2.Play(subtitlesForPlayer(p2, stream, season, episode), title, startPos, subFiles)

	// Save to history before surfacing any player error: Play returns the
	// tracked position alongside the error, and an abnormal exit (killed,
	// crash) is exactly the watch whose resume point must not be lost. With no
	// tracked position there is nothing to keep, and writing 0 would clobber a
	// real position from an earlier watch of the same title.
	//
	// A result marked PositionUnknown carries a default rather than a
	// measurement, and the two reasons for that are not the same thing. A
	// player with no position tracking (vlc, iina, celluloid) also marks the
	// result PositionUntracked: the watch definitely happened, so it is
	// recorded, keeping whatever position history already holds. A tracked
	// player that was never heard from says nothing about whether playback
	// happened at all, so it writes nothing — even on a clean exit.
	if cfg.History && (playErr == nil || !result.PositionUnknown) &&
		(!result.PositionUnknown || result.PositionUntracked) {
		entry := media.HistoryEntry{
			ID:       selected.ID,
			Title:    selected.Title,
			Type:     selected.Type,
			Season:   season,
			Episode:  episode,
			Position: result.Position,
			Duration: result.Duration,
		}
		save := history.Save
		if result.PositionUntracked {
			save = history.SaveKeepingPosition
		}
		if err := save(entry); err != nil {
			debugf("saving history failed: %v", err)
		}
	}

	if playErr != nil {
		return fmt.Errorf("playback failed: %w", playErr)
	}
	return nil
}

// osResolveDownloadURL turns an OpenSubtitles file id into a download link,
// through the client shared by every download in the run.
//
// Shared, not built per download: the cached session token and the "this
// login was refused" flag both live on the client, so a client per download
// makes a season log in once per episode and makes a dead credential pair
// cost a refused round trip on every episode. subtitle.OpenSubtitlesFor keys
// that reuse on the three credential values, which is what keeps it honest
// when cfg changes.
//
// A package var because this is the only place the three config fields are
// read together, and the real client cannot be reached from a test without
// reaching the network.
// A failed sign-in does not fail the download -- it drops it to the much
// smaller anonymous quota -- so the only thing that makes the degradation
// visible is saying so. The client offers the message once per run, and the
// wording is printed here because internal/subtitle has no output of its own.
var osResolveDownloadURL = func(apiKey, username, password string, fileID int) (string, error) {
	client := subtitle.OpenSubtitlesFor(apiKey, username, password)
	link, err := client.ResolveDownloadURL(fileID)
	if msg := client.TakeLoginWarning(); msg != "" {
		warnf("%s", msg)
	}
	return link, err
}

// resolveAndDownloadSub handles downloading a subtitle, resolving provider-specific
// URL schemes (opensubtitles:, subdl:) to actual files.
func resolveAndDownloadSub(tmpDir *subtitle.TempDir, sub media.Subtitle, season, episode int) (string, error) {
	if strings.HasPrefix(sub.URL, "subdl:") {
		zipURL := strings.TrimPrefix(sub.URL, "subdl:")
		client := subtitle.NewSubDL(cfg.SubDLAPIKey)
		return client.DownloadAndExtract(zipURL, tmpDir, season, episode)
	}
	if strings.HasPrefix(sub.URL, "opensubtitles:") {
		var fileID int
		fmt.Sscanf(sub.URL, "opensubtitles:%d", &fileID)
		downloadURL, err := osResolveDownloadURL(cfg.OSAPIKey, cfg.OSUsername, cfg.OSPassword, fileID)
		if err != nil {
			return "", fmt.Errorf("resolving OpenSubtitles download: %w", err)
		}
		sub.URL = downloadURL
	}
	return tmpDir.Download(sub)
}

// subSourceOutcome is what one configured external subtitle source answered.
//
// Err == nil means the search completed, so an empty answer really does
// establish that the source has nothing for this title. Err != nil means the
// question was never answered — a third state, neither "has none" nor "was
// never asked" — and reporting it as absence is a claim the run did not earn.
type subSourceOutcome struct {
	Name string
	Err  error
}

// reportNoSubtitles says, out loud and exactly once, that this playback has no
// subtitles at all — and which kind of absence it is.
//
// Every "we looked" line on this path is debug-only (searchExternalSubs), so a
// source that ships no text track of its own was indistinguishable from a run
// that never asked anybody: both produced silence. AnimeOnsen is that source —
// Japanese audio, no text AdaptationSet — and the silence is what made
// "subtitles are missing" unreadable as either "nothing has any" or "lobster
// did not try". Only one of the two is actionable by the user, and naming the
// sources that were asked is what makes it so.
//
// A source whose search errored is the third case. It was asked and it did not
// answer, so "had none for it" would be exactly the kind of unearned claim this
// report exists to retire; it is reported as a failure instead, and the two
// kinds can both appear in one run because the sources are asked independently.
//
// Human-only, deliberately: this is the tail of an interactive playback.
// `play --json` returns its envelope before any subtitle work happens
// (playStream's flagJSON branch), so no agent-facing output can reach here,
// and a warnings array nothing machine-readable can observe would be dead
// weight. The per-source causes stay on debugf, which --debug prints.
func reportNoSubtitles(title string, asked []subSourceOutcome) {
	if cfg == nil {
		return
	}
	lang := cfg.SubsLanguage
	if lang == "" {
		lang = "matching"
	}
	var empty, failed []string
	for _, o := range asked {
		if o.Err != nil {
			failed = append(failed, o.Name)
		} else {
			empty = append(empty, o.Name)
		}
	}
	hint := unconfiguredSubSources(asked)
	switch {
	case len(asked) == 0:
		warnf("no %s subtitles for %s: this source ships none, and no external subtitle source is configured (set subdl_api_key or opensubtitles_api_key)",
			lang, title)
	case len(failed) == 0:
		warnf("no %s subtitles for %s: this source ships none, and %s had none for it%s",
			lang, title, joinSubSources(empty), hint)
	case len(empty) == 0:
		warnf("no %s subtitles for %s: this source ships none, and the search of %s failed, so whether %s unknown (--debug shows why)%s",
			lang, title, joinSubSources(failed), hasAny(failed), hint)
	default:
		warnf("no %s subtitles for %s: this source ships none, %s had none for it, and the search of %s failed, so whether %s unknown (--debug shows why)%s",
			lang, title, joinSubSources(empty), joinSubSources(failed), hasAny(failed), hint)
	}
}

// unconfiguredSubSources names the external sources that were not asked, with
// the config field that would enable each one.
//
// It exists because the "nothing is configured" branch above is very nearly
// unreachable: config.Default ships a SubDL key, so a user who has never
// touched the config still gets SubDL asked, and the branch that actually
// fires is "SubDL had none for it". That line named no other source, so
// OpenSubtitles -- which does have the titles SubDL misses -- was invisible
// to anyone reading the only message they ever see.
//
// Absence from `asked` is what "not configured" is read off, not cfg:
// searchExternalSubs records an outcome for every source whose key is
// non-empty and skips exactly the ones whose key is empty, so the two agree,
// and deriving it from the argument keeps the report a function of what the
// run actually did. Nothing is suggested when no source was asked at all --
// that branch already names both fields.
func unconfiguredSubSources(asked []subSourceOutcome) string {
	if len(asked) == 0 {
		return ""
	}
	wasAsked := make(map[string]bool, len(asked))
	for _, o := range asked {
		wasAsked[o.Name] = true
	}
	var missing []string
	for _, src := range []struct{ name, field string }{
		{"SubDL", "subdl_api_key"},
		{"OpenSubtitles", "opensubtitles_api_key"},
	} {
		if !wasAsked[src.name] {
			missing = append(missing, fmt.Sprintf("%s (%s)", src.name, src.field))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return "; not configured: " + joinSubSources(missing)
}

// joinSubSources lists source names in the order searchExternalSubs asks them.
func joinSubSources(names []string) string {
	if len(names) <= 2 {
		return strings.Join(names, " and ")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// hasAny completes "...so whether <this> unknown", agreeing in number with the
// sources it is talking about.
func hasAny(names []string) string {
	if len(names) == 1 {
		return "it has any is"
	}
	return "they have any is"
}

// subdlSearch and osSearch are the two external searches as package vars.
//
// searchExternalSubs has to be exercised for real to pin that an errored search
// is recorded as an error rather than folded into "found nothing", and the
// alternative is a live request to SubDL or OpenSubtitles from a test. These
// are the narrowest seams that make it hermetic: everything searchExternalSubs
// decides — which sources to ask, in what order, what each one answered — stays
// in searchExternalSubs.
var subdlSearch = func(key, title, lang string, season, episode int) ([]media.Subtitle, error) {
	return subtitle.NewSubDL(key).Search(title, lang, season, episode)
}

var osSearch = func(key, title, lang string, season, episode int) ([]media.Subtitle, error) {
	return subtitle.NewOpenSubtitles(key).Search(title, lang, season, episode)
}

// externalSubs is searchExternalSubs as a package var, seamed like
// subtitleDownload and newPlayer so a test can observe whether the external
// subtitle search was attempted at all — and under which title — without
// reaching SubDL or OpenSubtitles over the network.
var externalSubs = searchExternalSubs

// searchExternalSubs tries SubDL first, then OpenSubtitles as fallback.
//
// It returns one outcome per source it actually asked, so a caller with no
// subtitles can tell "asked and there are none" from "asked and never found
// out". The errors stay on debugf for the detail; the outcome is what the
// user-facing report is allowed to assert.
func searchExternalSubs(title string, season, episode int) ([]media.Subtitle, []subSourceOutcome) {
	var all []media.Subtitle
	var asked []subSourceOutcome
	if cfg.SubDLAPIKey != "" {
		debugf("trying SubDL subtitles...")
		subs, err := subdlSearch(cfg.SubDLAPIKey, title, cfg.SubsLanguage, season, episode)
		if err != nil {
			debugf("SubDL search failed: %v", err)
		} else if len(subs) > 0 {
			all = append(all, subs...)
		}
		asked = append(asked, subSourceOutcome{Name: "SubDL", Err: err})
	}
	if cfg.OSAPIKey != "" {
		debugf("trying OpenSubtitles fallback...")
		subs, err := osSearch(cfg.OSAPIKey, title, cfg.SubsLanguage, season, episode)
		if err != nil {
			debugf("OpenSubtitles search failed: %v", err)
		} else if len(subs) > 0 {
			all = append(all, subs...)
		}
		asked = append(asked, subSourceOutcome{Name: "OpenSubtitles", Err: err})
	}
	return all, asked
}

func mergeSubtitles(groups ...[]media.Subtitle) []media.Subtitle {
	var merged []media.Subtitle
	seen := make(map[string]bool)
	for _, group := range groups {
		for _, sub := range group {
			if sub.URL == "" || seen[sub.URL] {
				continue
			}
			seen[sub.URL] = true
			merged = append(merged, sub)
		}
	}
	return merged
}

// initDownloadManager sets up the download manager with SQLite store and engines.
// Returns a cleanup function that must be called on exit.
func initDownloadManager(c *config.Config) (*dlmanager.Manager, func(), error) {
	dbPath, err := config.DownloadsDBPath()
	if err != nil {
		return nil, nil, fmt.Errorf("getting db path: %w", err)
	}

	s, err := store.Open(dbPath)
	if err != nil {
		return nil, nil, fmt.Errorf("opening downloads db: %w", err)
	}

	httpEng, hlsEng := newQueueEngines(c, s)

	workers := c.MaxConcurrentDownloads
	if workers < 1 {
		workers = 2
	}

	stallTimeout := time.Duration(c.StallTimeout) * time.Second
	mgr := dlmanager.New(s, httpEng, hlsEng, workers, stallTimeout)
	mgr.SetResolver(makeStreamResolver(newProvider()))
	ctx := context.Background()
	mgr.Start(ctx)

	cleanup := func() {
		mgr.Stop()
		s.Close()
	}

	return mgr, cleanup, nil
}

func newQueueEngines(c *config.Config, s *store.Store) (*engine.HTTPEngine, *engine.HLSEngine) {
	return &engine.HTTPEngine{Client: httputil.NewClient(), MaxRetries: c.MaxRetries},
		&engine.HLSEngine{Client: httputil.NewPublicClient(), Store: s, MaxRetries: c.MaxRetries}
}

func warnPartialSeason(p provider.Provider, season media.Season, title, reason string) {
	warnf("%s is not sure where season %d of %q ends, so the episode list may be short: %s",
		providerLabel(p), season.Number, title, reason)
}

func newPlaybackSession(p provider.Provider, selected media.SearchResult, providerID string, chainPrimary provider.Provider,
	seasons []media.Season, episodes []media.Episode, seasonIdx, episodeIdx int, episodesPartial, seasonsPartial bool) *playlist.Session {
	sess := playlist.NewWithProviderID(p, selected, providerID, chainPrimary, seasons, episodes, seasonIdx, episodeIdx)
	sess.EpisodesPartial = episodesPartial
	sess.SeasonsPartial = seasonsPartial
	sess.OnPartialSeason = func(season media.Season, err error) {
		warnPartialSeason(sess.Provider, season, selected.Title, shortfallFor(err).reason)
	}
	return sess
}
