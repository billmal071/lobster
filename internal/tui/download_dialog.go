package tui

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"lobster/internal/catalog"
	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/store"
	"lobster/internal/media"
	"lobster/internal/provider"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// dlStep tracks which step of the download dialog we're on.
type dlStep int

const (
	dlStepNone         dlStep = iota
	dlStepLoadSeasons         // loading seasons
	dlStepPickSeason          // user picks a season
	dlStepLoadEpisodes        // loading episodes
	dlStepPickMode            // one / all / range
	dlStepPickEpisode         // user picks a single episode
	dlStepRangeInput          // user types a range like "1-5,8"
)

// downloadDialog holds the state for the TV show download overlay.
type downloadDialog struct {
	active    bool
	step      dlStep
	item      media.SearchResult
	provider  provider.Provider
	manager   *dlmanager.Manager
	outputDir string

	seasons        []media.Season
	seasonsPartial bool
	episodes       []media.Episode
	partial        bool

	seasonCursor  int
	modeCursor    int
	episodeCursor int

	rangeInput textinput.Model

	err error
}

var modeLabels = []string{
	"Download one episode",
	"Download all episodes",
	"Download range (e.g. 1-5,8)",
}

func newDownloadDialog() downloadDialog {
	ri := textinput.New()
	ri.Placeholder = "e.g. 1-5,8,10-12"
	ri.CharLimit = 64
	ri.Width = 30
	return downloadDialog{rangeInput: ri}
}

// start initiates the download dialog for a TV show.
func (d *downloadDialog) start(item media.SearchResult, p provider.Provider, mgr *dlmanager.Manager, outputDir string) tea.Cmd {
	d.active = true
	d.step = dlStepLoadSeasons
	d.item = item
	d.provider = p
	d.manager = mgr
	d.outputDir = outputDir
	d.seasons, d.seasonsPartial = nil, false
	d.episodes, d.partial = nil, false
	d.seasonCursor = 0
	d.modeCursor = 0
	d.episodeCursor = 0
	d.err = nil

	prov := p
	id := item.ID
	return func() tea.Msg {
		seasons, err := prov.GetSeasons(id)
		if err != nil && !(errors.Is(err, provider.ErrIncompleteEpisodeList) && len(seasons) > 0) {
			return dlSeasonsMsg{err: err}
		}
		if len(seasons) == 0 {
			return dlSeasonsMsg{err: errors.New("no seasons found")}
		}
		return dlSeasonsMsg{seasons: seasons, partial: err != nil}
	}
}

func (d *downloadDialog) cancel() {
	d.active = false
	d.step = dlStepNone
	d.err = nil
}

// --- Messages ---

type dlSeasonsMsg struct {
	seasons []media.Season
	partial bool
	err     error
}

type dlEpisodesMsg struct {
	episodes []media.Episode
	err      error
	partial  bool
}

// --- Update ---

func (d *downloadDialog) Update(msg tea.Msg) (bool, tea.Cmd) {
	if !d.active {
		return false, nil
	}

	switch msg := msg.(type) {
	case dlSeasonsMsg:
		if msg.err != nil {
			d.err = msg.err
			return true, nil
		}
		d.seasons, d.seasonsPartial = msg.seasons, msg.partial
		if len(d.seasons) == 1 {
			// Skip season selection if only one season
			d.step = dlStepLoadEpisodes
			return true, d.fetchEpisodes(0)
		}
		d.step = dlStepPickSeason
		return true, nil

	case dlEpisodesMsg:
		if msg.err != nil {
			d.err = msg.err
			return true, nil
		}
		d.episodes = msg.episodes
		d.partial = msg.partial
		d.step = dlStepPickMode
		return true, nil

	case tea.KeyMsg:
		return d.handleKey(msg)
	}

	// Forward to range input if active
	if d.step == dlStepRangeInput {
		var cmd tea.Cmd
		d.rangeInput, cmd = d.rangeInput.Update(msg)
		return true, cmd
	}

	return true, nil
}

func (d *downloadDialog) handleKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	key := msg.String()

	// Escape always cancels
	if key == "esc" {
		d.cancel()
		return true, nil
	}

	// Error state: any key dismisses
	if d.err != nil {
		d.cancel()
		return true, nil
	}

	switch d.step {
	case dlStepLoadSeasons, dlStepLoadEpisodes:
		// Loading, ignore keys except esc
		return true, nil

	case dlStepPickSeason:
		return d.handlePickSeason(key)

	case dlStepPickMode:
		return d.handlePickMode(key)

	case dlStepPickEpisode:
		return d.handlePickEpisode(key)

	case dlStepRangeInput:
		return d.handleRangeInput(msg)
	}

	return true, nil
}

func (d *downloadDialog) handlePickSeason(key string) (bool, tea.Cmd) {
	switch key {
	case "up", "k":
		if d.seasonCursor > 0 {
			d.seasonCursor--
		}
	case "down", "j":
		if d.seasonCursor < len(d.seasons)-1 {
			d.seasonCursor++
		}
	case "enter":
		d.step = dlStepLoadEpisodes
		return true, d.fetchEpisodes(d.seasonCursor)
	}
	return true, nil
}

func (d *downloadDialog) handlePickMode(key string) (bool, tea.Cmd) {
	switch key {
	case "up", "k":
		if d.modeCursor > 0 {
			d.modeCursor--
		}
	case "down", "j":
		if d.modeCursor < len(modeLabels)-1 {
			d.modeCursor++
		}
	case "enter":
		switch d.modeCursor {
		case 0: // one episode
			d.step = dlStepPickEpisode
			d.episodeCursor = 0
		case 1: // all episodes
			return true, d.queueEpisodes(d.episodes)
		case 2: // range
			d.step = dlStepRangeInput
			d.rangeInput.SetValue("")
			d.rangeInput.Focus()
			return true, textinput.Blink
		}
	}
	return true, nil
}

func (d *downloadDialog) handlePickEpisode(key string) (bool, tea.Cmd) {
	switch key {
	case "up", "k":
		if d.episodeCursor > 0 {
			d.episodeCursor--
		}
	case "down", "j":
		if d.episodeCursor < len(d.episodes)-1 {
			d.episodeCursor++
		}
	case "enter":
		ep := d.episodes[d.episodeCursor]
		return true, d.queueEpisodes([]media.Episode{ep})
	}
	return true, nil
}

func (d *downloadDialog) handleRangeInput(msg tea.KeyMsg) (bool, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEnter:
		matched, err := parseEpisodeRange(d.rangeInput.Value(), d.episodes)
		if err != nil {
			d.err = fmt.Errorf("invalid range: %w", err)
			return true, nil
		}
		if len(matched) == 0 {
			d.err = fmt.Errorf("no episodes matched the range")
			return true, nil
		}
		return true, d.queueEpisodes(matched)
	case tea.KeyEsc:
		d.step = dlStepPickMode
		d.rangeInput.Blur()
		return true, nil
	default:
		var cmd tea.Cmd
		d.rangeInput, cmd = d.rangeInput.Update(msg)
		return true, cmd
	}
}

// EpisodeListFallback, when set, is asked for a season's episodes after the
// provider itself could not list them. cmd wires it to the fallback chain; the
// tui package must not reach the chain directly, because building it needs the
// configured primary and the health store.
//
// The bool reports a list that is short because the source lacks episodes.
//
// It exists because a provider can enumerate seasons and not episodes —
// MovieBox and VidNest both do — which left this dialog showing an error where
// another provider had the list.
var EpisodeListFallback func(prov provider.Provider, item media.SearchResult, seasonNumber int) ([]media.Episode, bool, error)

func (d *downloadDialog) fetchEpisodes(seasonIdx int) tea.Cmd {
	prov := d.provider
	item := d.item
	season := d.seasons[seasonIdx]
	return func() tea.Msg {
		episodes, err := prov.GetEpisodes(item.ID, season.ID)
		partial := false
		if err != nil && provider.ListedWithCatalogueGap(len(episodes), err) {
			err, partial = nil, true
		}
		var fallbackErr error
		if (err != nil || len(episodes) == 0) && EpisodeListFallback != nil {
			eps, fpartial, ferr := EpisodeListFallback(prov, item, season.Number)
			if ferr == nil && len(eps) > 0 {
				return dlEpisodesMsg{episodes: eps, partial: fpartial}
			}
			fallbackErr = ferr
		}
		if err != nil {
			return dlEpisodesMsg{err: err}
		}
		if len(episodes) == 0 && fallbackErr != nil {
			return dlEpisodesMsg{err: fmt.Errorf("no episodes listed for season %d: %w", season.Number, fallbackErr)}
		}
		if len(episodes) == 0 {
			return dlEpisodesMsg{err: fmt.Errorf("no episodes listed for season %d", season.Number)}
		}
		return dlEpisodesMsg{episodes: episodes, partial: partial}
	}
}

func (d *downloadDialog) queueEpisodes(episodes []media.Episode) tea.Cmd {
	mgr := d.manager
	item := d.item
	outputDir := d.outputDir
	seasonNum := 0
	if d.seasonCursor < len(d.seasons) {
		seasonNum = d.seasons[d.seasonCursor].Number
	}

	dls := make([]*store.Download, 0, len(episodes))
	for _, ep := range episodes {
		epLabel := fmt.Sprintf("S%02dE%02d", seasonNum, ep.Number)
		if ep.Title != "" {
			epLabel += " - " + ep.Title
		}
		dls = append(dls, &store.Download{
			Title:         fmt.Sprintf("%s %s", item.Title, epLabel),
			MediaTitle:    item.Title,
			MediaType:     item.Type.String(),
			Year:          item.Year,
			MediaID:       item.ID,
			FromCatalogue: item.FromCatalogue,
			EpisodeID:     ep.ID,
			Season:        seasonNum,
			Episode:       ep.Number,
			OutputPath:    fmt.Sprintf("%s/%s/Season %02d/%s.mkv", outputDir, item.Title, seasonNum, epLabel),
			Status:        "queued",
			StreamType:    "hls",
		})
	}

	d.cancel()

	if len(dls) == 1 {
		return queueDownloadCmd(mgr, dls[0])
	}
	return queueSeasonCmd(mgr, dls)
}

// --- parseEpisodeRange (same logic as cmd/batch.go) ---

func parseEpisodeRange(input string, episodes []media.Episode) ([]media.Episode, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, fmt.Errorf("empty range")
	}

	byNum := make(map[int]media.Episode)
	for _, ep := range episodes {
		byNum[ep.Number] = ep
	}

	requested := make(map[int]bool)
	parts := strings.Split(input, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if idx := strings.Index(part, "-"); idx >= 0 {
			startStr := strings.TrimSpace(part[:idx])
			endStr := strings.TrimSpace(part[idx+1:])
			start, err := strconv.Atoi(startStr)
			if err != nil {
				return nil, fmt.Errorf("invalid range start %q", startStr)
			}
			end, err := strconv.Atoi(endStr)
			if err != nil {
				return nil, fmt.Errorf("invalid range end %q", endStr)
			}
			if start > end {
				return nil, fmt.Errorf("invalid range: %d > %d", start, end)
			}
			for n := start; n <= end; n++ {
				requested[n] = true
			}
		} else {
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil, fmt.Errorf("invalid episode number %q", part)
			}
			requested[n] = true
		}
	}

	if len(requested) == 0 {
		return nil, fmt.Errorf("no episode numbers in range")
	}

	var matched []media.Episode
	for num := range requested {
		if ep, ok := byNum[num]; ok {
			matched = append(matched, ep)
		}
	}

	sort.Slice(matched, func(i, j int) bool {
		return matched[i].Number < matched[j].Number
	})

	return matched, nil
}

// --- View ---

func (d *downloadDialog) View(width, height int) string {
	if !d.active {
		return ""
	}

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FF0055"))
	labelStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#6272A4"))
	selectedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#50FA7B")).Bold(true)
	normalStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8F8F2"))

	footer := labelStyle.Render("[ESC] Cancel  [ENTER] Select  [j/k] Navigate")

	boxWidth := dialogBoxWidth(width)
	boxStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#FF0055")).
		Padding(1, 2).
		Width(boxWidth)
	textWidth := boxWidth - boxStyle.GetHorizontalPadding()
	frame := func(content string, compact bool) string {
		if compact {
			return boxStyle.Padding(0, 2).Render(content + "\n" + footer)
		}
		return boxStyle.Render(content + "\n\n" + footer)
	}
	fit := func(slots []bodySlot) (string, bool) {
		budget := func(compact bool) int { return height - (lipgloss.Height(frame("", compact)) - 1) }
		if body, ok := layoutBody(slots, budget(false), textWidth); ok {
			return frame(body, false), true
		}
		body, ok := layoutBody(slots, budget(true), textWidth)
		return frame(body, true), ok
	}
	seasonsNotice := func(prio int) bodySlot {
		return choiceSlot(prio, textWidth, labelStyle.Render(partialSeasonsNotice), labelStyle.Render(partialSeasonsShortNotice))
	}
	partialLabel := func(prio int) bodySlot {
		return bodySlot{min: 1, priority: prio, render: func(rows int) (string, bool) {
			return labelStyle.Render(partialListLabel(d.episodes, textWidth, rows)), true
		}}
	}
	cursorList := func(n, cursor int, label func(i int) string) func(rows int) (string, bool) {
		return func(rows int) (string, bool) {
			start := min(max(cursor-rows/2, 0), max(n-rows, 0))
			var lines []string
			for i := start; i < min(start+rows, n); i++ {
				if i == cursor {
					lines = append(lines, selectedStyle.Render("> "+label(i)))
				} else {
					lines = append(lines, normalStyle.Render("  "+label(i)))
				}
			}
			return strings.Join(lines, "\n"), true
		}
	}

	var out string
	content := ""

	switch d.step {
	case dlStepLoadSeasons:
		content = labelStyle.Render("Loading seasons...")

	case dlStepPickSeason:
		slots := []bodySlot{
			fixedSlot(0, textWidth, titleStyle.Render("Select Season")),
			optionalSlot(3, textWidth, ""),
			{min: 1, priority: 1, render: cursorList(len(d.seasons), d.seasonCursor, func(i int) string {
				return fmt.Sprintf("Season %d", d.seasons[i].Number)
			})},
		}
		if d.seasonsPartial {
			slots = append(slots, optionalSlot(4, textWidth, ""), seasonsNotice(2))
		}
		out, _ = fit(slots)

	case dlStepLoadEpisodes:
		content = labelStyle.Render("Loading episodes...")

	case dlStepPickMode:
		modeSlots := func(title string, attributed bool) []bodySlot {
			slots := []bodySlot{fixedSlot(0, textWidth, titleStyle.Render(title))}
			if d.seasonCursor < len(d.seasons) {
				slots = append(slots, optionalSlot(3, textWidth, labelStyle.Render(fmt.Sprintf("Season %d - %d episodes", d.seasons[d.seasonCursor].Number, len(d.episodes)))))
			}
			if d.seasonsPartial {
				slots = append(slots, seasonsNotice(2))
			}
			if d.partial {
				slots = append(slots, partialLabel(1))
			}
			slots = append(slots,
				optionalSlot(4, textWidth, ""),
				bodySlot{min: len(modeLabels), render: cursorList(len(modeLabels), d.modeCursor, func(i int) string { return modeLabels[i] })},
			)
			if attributed {
				slots = append(slots, optionalSlot(5, textWidth, ""), fixedSlot(0, textWidth, labelStyle.Render(catalog.Attribution)))
			}
			return slots
		}
		var fits bool
		out, fits = fit(modeSlots(fmt.Sprintf("Download: %s", d.item.Title), d.item.FromCatalogue))
		if !fits && d.item.FromCatalogue {
			out, _ = fit(modeSlots("Download", false))
		}

	case dlStepPickEpisode:
		var lines []string
		lines = append(lines, titleStyle.Render("Select Episode"))
		lines = append(lines, "")
		// Show a scrollable window of episodes
		windowSize := height - 6
		if windowSize < 5 {
			windowSize = 5
		}
		start := d.episodeCursor - windowSize/2
		if start < 0 {
			start = 0
		}
		end := start + windowSize
		if end > len(d.episodes) {
			end = len(d.episodes)
			start = end - windowSize
			if start < 0 {
				start = 0
			}
		}
		for i := start; i < end; i++ {
			ep := d.episodes[i]
			label := fmt.Sprintf("E%02d", ep.Number)
			if ep.Title != "" {
				label += " - " + ep.Title
			}
			if i == d.episodeCursor {
				lines = append(lines, selectedStyle.Render("> "+label))
			} else {
				lines = append(lines, normalStyle.Render("  "+label))
			}
		}
		content = strings.Join(lines, "\n")

	case dlStepRangeInput:
		slots := []bodySlot{fixedSlot(0, textWidth, titleStyle.Render("Episode Range"))}
		switch {
		case len(d.episodes) == 0:
		case d.partial:
			slots = append(slots, partialLabel(1))
		default:
			const prefix = "Available: "
			slots = append(slots, optionalSlot(1, textWidth, labelStyle.Render(prefix+availableEpisodesLabel(d.episodes, textWidth-len(prefix)))))
		}
		slots = append(slots, optionalSlot(2, textWidth, ""), fixedSlot(0, textWidth, d.rangeInput.View()))
		out, _ = fit(slots)
	}

	if d.err != nil {
		errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#FF5555"))
		out = frame(errStyle.Render(fmt.Sprintf("Error: %v\n\nPress any key to dismiss.", d.err)), false)
	} else if out == "" {
		out = frame(content, false)
	}

	// Center the dialog
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, out)
}

// bodySlot is one part of a dialog body laid out by layoutBody. render gives
// the slot's fullest form within rows; false leaves the slot out.
type bodySlot struct {
	min      int
	priority int
	render   func(rows int) (string, bool)
}

// layoutBody lays slots out top to bottom within budget rows. Every slot first
// gets its min rows; the rest go to slots in priority order, lowest first, and
// a slot with min 0 that gets no rows is left out. It reports false when the
// mins alone exceed budget, and then lays every slot out at its min.
func layoutBody(slots []bodySlot, budget, width int) (string, bool) {
	rows := make([]int, len(slots))
	text := make([]string, len(slots))
	shown := make([]bool, len(slots))
	spare := budget
	for i, s := range slots {
		spare -= s.min
		if s.min > 0 {
			text[i], shown[i] = s.render(s.min)
			rows[i] = s.min
		}
	}
	if spare >= 0 {
		order := make([]int, len(slots))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(a, b int) bool { return slots[order[a]].priority < slots[order[b]].priority })
		for _, i := range order {
			t, ok := slots[i].render(rows[i] + spare)
			if !ok {
				continue
			}
			h := textHeight(t, width)
			spare -= h - rows[i]
			text[i], shown[i], rows[i] = t, true, h
		}
	}
	var lines []string
	for i := range slots {
		if shown[i] {
			lines = append(lines, text[i])
		}
	}
	return strings.Join(lines, "\n"), spare >= 0
}

func textHeight(s string, width int) int {
	return lipgloss.Height(lipgloss.NewStyle().Width(width).Render(s))
}

func choiceSlot(priority, width int, forms ...string) bodySlot {
	last := forms[len(forms)-1]
	return bodySlot{min: textHeight(last, width), priority: priority, render: func(rows int) (string, bool) {
		for _, f := range forms {
			if textHeight(f, width) <= rows {
				return f, true
			}
		}
		return last, true
	}}
}

func fixedSlot(priority, width int, s string) bodySlot {
	return choiceSlot(priority, width, s)
}

func optionalSlot(priority, width int, s string) bodySlot {
	return bodySlot{priority: priority, render: func(rows int) (string, bool) {
		return s, textHeight(s, width) <= rows
	}}
}

const (
	partialSeasonsNotice      = "Partial season list: other seasons may exist."
	partialSeasonsShortNotice = "Partial season list"
)

const partialListPrefix = "Partial list, standalone releases:"

func partialListLabel(episodes []media.Episode, width, rows int) string {
	runs := episodeRuns(episodes)
	lines := func(keep int) []string {
		words := strings.Fields(partialListPrefix)
		for i, r := range runs[:keep] {
			word := formatEpisodeRun(r)
			if i < keep-1 {
				word += ","
			}
			words = append(words, word)
		}
		if keep < len(runs) {
			hidden := 0
			for _, r := range runs[keep:] {
				hidden += r[1] - r[0] + 1
			}
			words = append(words, "and", strconv.Itoa(hidden), "more")
		}
		return wrapWords(words, width)
	}
	keep := len(runs)
	if len(lines(keep)) > rows {
		keep = sort.Search(len(runs)-1, func(i int) bool { return len(lines(i+1)) > rows })
		keep = min(max(keep, 1), len(runs))
	}
	if rows >= 1 && len(lines(keep)) > rows {
		short := wrapWords([]string{"Partial", "list"}, width)
		return strings.Join(short[:min(len(short), rows)], "\n")
	}
	return strings.Join(lines(keep), "\n")
}

func wrapWords(words []string, width int) []string {
	var lines []string
	for _, w := range words {
		if last := len(lines) - 1; last >= 0 && len(lines[last])+1+len(w) <= width {
			lines[last] += " " + w
			continue
		}
		lines = append(lines, w)
	}
	return lines
}

func formatEpisodeRun(r [2]int) string {
	if r[1] > r[0] {
		return fmt.Sprintf("%d-%d", r[0], r[1])
	}
	return strconv.Itoa(r[0])
}

func episodeRuns(episodes []media.Episode) [][2]int {
	nums := make([]int, len(episodes))
	for i, ep := range episodes {
		nums[i] = ep.Number
	}
	sort.Ints(nums)
	var runs [][2]int
	for _, n := range nums {
		switch last := len(runs) - 1; {
		case last >= 0 && n <= runs[last][1]:
		case last >= 0 && n == runs[last][1]+1:
			runs[last][1] = n
		default:
			runs = append(runs, [2]int{n, n})
		}
	}
	return runs
}

func availableEpisodesLabel(episodes []media.Episode, maxWidth int) string {
	var runs []string
	for _, r := range episodeRuns(episodes) {
		runs = append(runs, formatEpisodeRun(r))
	}

	if label := strings.Join(runs, ", "); lipgloss.Width(label) <= maxWidth {
		return label
	}
	for k := len(runs) - 1; k > 0; k-- {
		if label := strings.Join(runs[:k], ", ") + ", …"; lipgloss.Width(label) <= maxWidth {
			return label
		}
	}
	return "…"
}

func dialogBoxWidth(width int) int {
	return min(max(width/2, 40), 60)
}
