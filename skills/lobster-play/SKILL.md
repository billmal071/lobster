---
name: lobster-play
description: Use when the user asks to find or play a movie, TV episode, live TV channel, or football match — for example "put on Parasite", "play The Bear season 2 episode 3", or "find the football match".
---

# Playing movies, TV, and live sports with lobster

`lobster` is a terminal media streamer. It has a machine-readable mode that
never prompts, which is what you use. Its interactive commands will hang you
forever — see the do-not-run list below.

## Never run these

These block on `fzf` or open a full-screen TUI and will not return:

| Command | What happens |
| ------- | ------------ |
| `lobster` (no arguments) | opens a full-screen TUI |
| `lobster <query>` | blocks on an fzf picker |
| `lobster trending` / `lobster recent` | blocks on an fzf picker |
| `lobster history` | blocks on an fzf picker |

Use `find`, `episodes` and `play` instead. They print JSON on stdout and
never wait for input.

## The workflow

### 1. Find candidates

```sh
lobster find "the matrix" --limit 10
```

```json
{
  "schema": 1,
  "results": [
    {"idx": 0, "ref": "eyJpZCI6...", "title": "The Matrix", "year": "1999", "type": "movie"}
  ]
}
```

Add `--type tv` or `--type movie` when the user was specific ("play the
*series*"), so a same-named film and show do not both come back.

Always check for a top-level `warnings` array. It is absent when there is
nothing to say. The warnings are about the base in effect, which is `--base`
when you pass one and otherwise whatever the user's config file sets — so one
can appear on a search where you asked for no base of your own, and under
`auto` none ever does. `find` also searches a fallback chain, so one response
can mix sources, and three entries say how that went:

- `{"code": "base_not_used", "base": "yts", "results_from_base": 0,
  "results_total": 21}` — none of the results below came from the base you
  asked for. Tell the user their chosen source did not have this title rather
  than implying it did.
- `{"code": "base_partially_used", "base": "yts", "results_from_base": 2,
  "results_total": 21}` — it had some of them. Say which count came from their
  source, and do not present the whole list as that source's.
- `{"code": "base_unknown", "base": "sopa2day", "results_from_base": 0,
  "results_total": 20}` — what they asked for names no source; an unrecognised
  base is not rejected, it quietly falls through to FlixHQWS. Tell them the
  name was not recognised and ask which source they meant, rather than
  presenting the results as theirs.

Do not tell the user a row came from their base unless it did; each `ref`
names its own source where that source has a base token, so prefer the rows
whose base matches when they asked for one.

`episodes` uses the same array for four entries of its own:

- `{"code": "episode_list_incomplete", "provider": "animeonsen",
  "episodes_listed": 8}` — the episodes listed were all confirmed, and the
  source never found where the season ends, so there are very likely more. Say
  "at least 8" rather than "8 episodes", and do not tell the user an episode
  does not exist because it is not on the list.
- `{"code": "episode_list_unconfirmed", "provider": "animeonsen",
  "episodes_listed": 12}` — the source did find the end of the season and could
  not double-check it. The count is very likely right, so use it; just do not
  tell the user an episode past it definitely does not exist, and offer to try
  playing it if they ask for one. This is the normal outcome for sources that
  enumerate by probing, so do not present it to the user as a problem.
- `{"code": "season_list_incomplete", "provider": "eztv"}` — the source could
  not fetch its whole release list, so `seasons` may be missing some. Do not
  tell the user a season does not exist because it is not listed.
- `{"code": "episode_list_from_fallback", "base": "flixhq.ws",
  "provider": "tbcpl", "episodes_listed": 10}` — the base the user asked for
  could not list this season and a fallback answered instead. Say which source
  the list came from, and do not promise the episodes will play: a fallback can
  list episodes it cannot stream. Try the base again before treating its count
  as settled.

### 2. Show the user the candidates and stop

**Always ask which one before playing.** Do not pick for them, even when one
result looks obviously right. List the titles and years and wait for an answer.

### 3. Play the one they chose

```sh
lobster play --ref "eyJpZCI6..." --detach
```

```json
{"schema": 1, "status": "started", "pid": 48213,
 "title": "The Matrix",
 "log": "/home/u/.cache/lobster/play-847264193.log",
 "resume_tracking": true}
```

**`--detach` is mandatory for you.** Two separate reasons, either one fatal:

1. Without it the command blocks for the entire film and your tool call will
   not return.
2. Without it the JSON-on-stdout contract does not hold. An attached player
   inherits lobster's stdout, so mpv's progress output is interleaved with the
   JSON envelope and stdout will not parse. Only `--detach` redirects the
   player's output (to the `log` file) and leaves stdout clean.

`"status": "started"` means a player process was started — not that anything is
on screen yet. lobster returns after about a second, while finding a working
source and extracting the stream usually takes five to thirty, so most failures
happen after this response was sent. **If the user says nothing happened, read
the `log` path from this response** — that is where the child's output went.

For media-player playback, report the pid so the user can stop playback.

The `log` path is randomly generated (`play-<random>.log` in the user cache
dir) — it is not derived from the pid, so the only way to find a given run's
log is the `log` key in that run's own JSON output. `resume_tracking` reflects
whether the *configured player* reports playback position (true for mpv,
false for vlc, iina, celluloid and other players) — it has nothing to do with whether you
detached; a detached play runs the same attached playback internally, in a
background process.

A ref remembers the source that actually produced that row — not the `--base`
you asked for. `find` searches the requested base *and* a fallback chain, so
one response can carry rows from several sources, and each row's ref names its
own — a fallback row is stamped with the provider that returned it, not left
blank and not stamped with the primary. The exception is a row from one of the
few sources no `--base` value can select at all: that ref carries no base. Both `play --ref` and `episodes --ref`
resolve against whatever the ref carries, so you normally don't need to pass
`--base` yourself. Pass `--base` explicitly only to deliberately override it.

## TV series

A TV ref needs both `--season` and `--episode`. Get the numbers first:

```sh
lobster episodes --ref "eyJpZCI6..." --season 2
```

```json
{"schema": 1, "title": "Some Show", "seasons": [1, 2, 3], "season": 2,
 "provider": "flixhqws", "episodes": [{"number": 1, "title": "Pilot"}]}
```

`provider` names the source that answered. It is often not the base the ref
carries: a ref that the configured provider cannot enumerate is re-searched
across the fallback chain, and the listing comes from whichever provider has
the show. Report it when a listing looks wrong — a season with an implausible
episode count is a provider problem, not a ref problem.

Then:

```sh
lobster play --ref "eyJpZCI6..." --season 2 --episode 3 --detach --autoplay=false
```

A detached series play carries on to the following episodes by itself when a
playlist session is created (the play resolved a season and an episode list),
unless you pass `--autoplay=false`. When the primary provider cannot list
seasons and the play falls back to a single stream, there is no session and it
stops after that one episode, even with mpv. Pass it when the user asked for one named episode;
omit it only when they asked to watch on from there ("start The Bear from season
2", "binge it"). Autoplay continues only with mpv, which reports when an episode
ends; vlc, iina and celluloid stop after the one episode either way. An episode
counts as finished only when mpv reports both a playback position and a known
duration and closes within the last ten seconds (the last tenth of the runtime
for an episode shorter than 100 seconds), so quitting near the end still starts
the next episode; closing earlier stops the run. When mpv reports no position or
no duration the episode never counts as finished and the run stops there, even
if it played to the end, so autoplay is not guaranteed. A season
whose episode list the provider marks as possibly short stops after its last
measured episode, or before the first gap in its episode numbers, instead of
skipping the gap or moving on to the next season. A next season whose
possibly short list does not start at episode 1 is not entered: the run stops
with an error instead of skipping the missing episodes. When the season list
itself is marked as possibly short, the run stops after a season whose
successor in the list is not the next season number, and after the last listed
season, with a warning that the season list may be incomplete.

## Rules

- **Never construct or edit a `ref`.** Only pass back one that `find` returned
  verbatim. Refs are opaque; their contents are not a stable interface.
- **Never reuse an `idx` from an earlier search.** It is only meaningful inside
  the payload it came from. Search results vary between runs.
- **Do not overclaim the source.** A ref pins the *selection*, not the stream.
  If the original provider is down, another provider's copy of the same title
  may be served. Say "playing The Matrix (1999)", not "playing it from X".
- **Check `schema`.** If it is not `1`, the installed lobster does not match
  this skill — tell the user instead of guessing at the output.
- **`--download` is not supported by `play`.** It is rejected outright; if the
  user wants a file saved rather than streamed, tell them to run the
  interactive CLI themselves.

## When something fails

Errors are JSON on stdout too, so parse unconditionally:

```json
{"schema": 1, "error": {"code": "no_results", "message": "nothing matched \"the matirx\""}}
```

Branch on the exit code. **Always read `error.code` too** — it tells you
*why* an exit happened, and the two commands below reuse exit 1 and exit 2 for
cases that are not "you called it wrong":

| Exit | Meaning | What to do |
| ---- | ------- | ---------- |
| 0 | success | — |
| 1 | bad invocation | You called it wrong: a malformed `ref` (an outdated live ref that does not identify its playlist is one: `error.code: "bad_ref"`, run `lobster channels --search <name>` (or `--category <name>`) for a fresh ref), a missing `--season`/`--episode`, `episodes` on a movie ref, `--season`/`--episode`/`--download` given for a live ref, an unrecognised `--type` or other flag, or an invalid config value. Also internal failures such as an unwritable cache directory. Fix the command; do not retry it unchanged. **Exception: `error.code: "not_configured"`** from `channels` or `play --ref` on a live ref means no live TV source is available — nothing was malformed. First check `error.warnings` for `tbcpl_list_outdated`: if present, the TBCPL list could not be refreshed and lobster is using its built-in list, so TBCPL playlists may be missing, which is the likely cause. Tell the user that: retrying once the list can be refreshed may fix it, and adding a source under `[live_tv]` clears `not_configured`. Otherwise tell them to add one under `[live_tv]` in the config. Either way an existing live ref keeps pointing at where it came from. When lobster can store its per-installation ref key, the ref is bound to its exact playlist and plays again only once that same playlist is loaded. Where it cannot store the key, a ref instead matches a channel when all of these hold: the channel's playlist has the same displayed address as the ref's; the channel's title equals the ref's (ignoring case and surrounding spaces); and, if the ref carries a tvg-id, the channel's tvg-id is the same. Exactly one such channel plays; none gives `no_results` (so a renamed channel, or a changed tvg-id, does too), or `providers_failed` when a playlist at that address failed to load; more than one gives `ambiguous_channel`. After adding a different source run `lobster channels --search <name>` (or `--category <name>`) for a fresh ref instead of retrying the old one. With a stored key the old ref would return `no_results`. Without one, a playlist at the same displayed address (two playlists that differ only in their query string, for example) is not told apart from the original: the old ref plays from the new playlist if exactly one channel there meets the conditions above, returns `no_results` if none does and `ambiguous_channel` if several do across the loaded playlists, and a fresh ref does not tell the two playlists apart either. A new playlist at a different displayed address gives `no_results`. Do not edit the command |
| 2 | no results | Suggest a spelling correction, or a different title. Also returned when the season or episode number does not exist — re-run `lobster episodes` and check. A live ref can hit exit 2 two ways: **`error.code: "no_results"`** means the channel is no longer in the playlist (playlists change upstream) — run `lobster channels --search <name>` (or `--category <name>`) for a current ref. If `error.warnings` carries `tbcpl_list_outdated`, the channel's TBCPL playlist may be missing while the built-in list is in use instead: tell the user the channel may still exist and to retry once the list refreshes, rather than calling it gone. **`error.code: "ambiguous_channel"`** means the ref now matches more than one channel and lobster refused to guess. Two distinct playlist problems cause this: a duplicate tvg-id that survives Title narrowing, or (when the ref's tvg-id is empty) a duplicate folded channel name — Title narrowing only runs when the ref has a tvg-id, so an empty-tvg-id ref can't fall back to it. Either way this is a playlist data problem, not one a different ref value fixes: resolution never uses the ref's `ID`, so a fresh ref for either duplicate carries the same tvg-id/name/source and hits the same ambiguity again. Re-running `lobster channels --search <name>` does not disambiguate — it only lets you inspect the conflicting rows. The playlist needs a unique tvg-id or name for each channel |
| 3 | every provider failed | Read `error.providers` first when it is present (see below), then run `lobster doctor` and report which sources are down. Do **not** suggest a spelling fix — the title was found, the sources are broken. For a live ref this also covers the playlist it lives in failing to load on replay — the channel likely still exists, retry later |
| 4 | player unavailable | mpv (or the configured player) is not installed, or the background process could not be started |

**A misspelling exits 2, not 3.** `find` distinguishes "every provider answered
and none has this title" from "nothing answered at all", so exit 3 really does
mean broken sources — never reach for a spelling fix on it. It is not the
default failure; treat it as a genuine outage report and say so.

When `play` fails because no source could produce a stream, the envelope carries
an additive `error.providers` array — one row per probe attempt, in the order
the resolver recorded them:

```json
{"schema": 1, "error": {"code": "providers_failed",
  "message": "no source could stream season 1 episode 1 of \"Some Show\": 9 providers tried, none produced a playable stream (per-provider reasons in error.providers)",
  "providers": [{"provider": "TBCPL", "stage": "resolve", "error": "status 404", "duration_ms": 812}]}}
```

`stage` is the actionable half:

| `stage` | what it means | what to do |
| ------- | ------------- | ---------- |
| `search` | that provider's own search call **failed** — it is broken, blocked or unreachable. It says nothing about whether the title exists there | a source problem; `lobster doctor` and report it as down |
| `match` | the search worked and returned nothing under that title — this provider genuinely does not have it | nothing to fix; the other rows are where the answer is |
| `resolve` | it has the title and could not produce a stream for it | a source problem for that title; try again later |
| `validate` | it handed back a URL that did not answer | same |
| `batch-timeout` | it was still running when its batch deadline passed | too slow this run; it may answer on a retry |

Do not read `search` as "not available here" — only `match` means that. The
field is additive — absent on every other failure, and on older lobsters — so
read it defensively rather than requiring it.

One row is not a provider: `{"provider": "(resolver)", "stage":
"overall-timeout"}` is the resolver saying its own deadline expired before the
chain was exhausted, so providers after that point were never asked at all. The
`N providers tried` count in the message excludes it; anything still running
when it fired also carries its own `batch-timeout` row.

When the title did resolve, but only to a torrent, `play --json` refuses it
(a magnet is not a URL a JSON consumer can open). The code is still
`providers_failed` with exit 3, but the `message` is the refusal itself, which
tells you to play it without `--json`, and the error carries
`"torrent_refused": true`. `error.providers` may be present beside it and lists
the streaming sources that failed first. Do not report this as an outage.

Exit 3 from `play --detach` is a narrower case: the background process was
started and then died within a second. The message names the log file. Read
that log rather than running `doctor` — the cause is in it.

## Live TV

`lobster channels` lists live TV channels as JSON. It never prompts.

The built-in `1ball.pk` feed is enabled by default and includes live football
matches. When the user asks for football or a specific match, check this feed
with `lobster channels --category Football --limit 20` (or `--search` for a
team name), inspect any `failed_sources`, and use a fresh row's `ref`. Do not
construct or reuse a ref. Show matching fixtures and ask which one to open if
the user's choice is not already clear.

With no flags it lists categories and how many channels each holds:

```sh
lobster channels
```

```json
{"schema": 1, "categories": [{"name": "News", "channels": 12}, {"name": "Sports", "channels": 40}]}
```

Categories come from the playlists' own group-title text. `Uncategorized` is
synthesised for channels whose playlist gives no group. A channel listed under
several groups is counted once per group, so the counts can sum to more than
the number of distinct channels — do not treat the sum as a channel total.

Pass `--category` (case-insensitive) or `--search` (substring match on name,
case-insensitive) to list matching channels instead, each with an opaque
`ref`:

```sh
lobster channels --category news --limit 10
lobster channels --search "bbc"
```

```json
{"schema": 1, "channels": [{"name": "BBC News", "category": "News", "logo": "https://...", "ref": "eyJpZCI6..."}]}
```

`--limit` caps how many channel rows come back (default: no limit) — it has
no effect on the categories view.

A partial listing can still be a success: if one playlist source fails to
load but others answer, `channels` returns exit 0 with whatever loaded, plus
a `failed_sources` array naming what didn't. Check for that key even on
success — a channel missing from the list may be a symptom of a listed
failure rather than genuinely absent.

With the TBCPL feed on, a top-level `warnings` array (inside `error` when the
command fails) may carry `{"code": "tbcpl_list_outdated", "cache_age_days":
N, "message": "..."}`: the TBCPL list could not be refreshed and lobster fell
back to its built-in list, so live TV playlists from TBCPL may be missing.
Tell the user rather than treating a missing channel as absent. `play --ref`
on a live ref carries the same entry in `error.warnings` on `not_configured`
and `no_results`; the exit-code table above says what each means when it
does. With `--detach`, the exit 3 or 4 error for a background process that
died at once carries it too (as does `not_configured`, exit 1, when that
process finds no live source itself), and so does a `started` or `pending`
result (top level): the channel's playlist may be missing while the built-in list is in use, so check the log
before calling the channel gone. With `--detach` the entry reflects the list
as the command you ran read it; the background process reads the list again,
and a warning from that read goes only to the log. An error returned
because the background process exited at once gives that log's path in
`error.log`.

### Playing a channel

Play a channel ref exactly like a film ref:

```sh
lobster play --ref "eyJpZCI6..." --detach
```

**`--detach` is more than recommended here — a live stream never ends**, so
without it the command never returns at all (a film only blocks for its
runtime; a channel blocks forever).

`--season`, `--episode`, and `--download` are all rejected outright if passed
with a live ref, regardless of value — a channel has no seasons and cannot be
downloaded.

For a browser-backed live stream, including 1ball matches, `play --detach`
opens the match page in Chrome (or the default browser). The page's JavaScript
player handles the stream; Lobster does not hand its HLS URL to mpv. A
`"status": "opened"` response confirms the browser handoff, not that video has
rendered. This response has no pid because Lobster's supervisor exits after
opening the browser; do not report a pid or resume tracking for it. Do not
claim the match is playing until the player is visibly active or the user
confirms it. Other live channels continue to use the configured media player
and return `"status": "started"` with a pid.

A browser-backed ref can take longer to resolve than a normal player launch.
If the bounded handoff wait expires, Lobster returns `"status": "pending"` with
the live supervisor pid and log path. This means the browser launch has not
finished yet; do not report it as opened or playing. The pid identifies the
currently running supervisor, and the log may show whether it later opened the
browser or failed.

A live ref is re-matched against the current playlists on every play, not
trusted blindly — playlists reload and reorder, so this is what lets a ref
stay valid across a reorder instead of silently playing whatever now sits at
the old position. It refuses to guess: if the match is ambiguous or the
channel is gone, `play` fails rather than picking one. See the exit-code
table above for `not_configured`, `no_results`, and `ambiguous_channel` on a
live ref.

**The detach log can contain the raw stream URL.** `channels` and `play`
never print a channel's stream URL themselves (an Xtream URL embeds the
subscriber's credentials in its *path*, which cannot be redacted the way a
playlist source's query string can), but on `--detach` the player's own
stdout/stderr — including whatever URL it prints when it opens the
stream — goes into the `play-*.log` file named by the `log` field. That field
is not exit-3-only: it is part of the success envelope too (`"status":
"started"`, since a detached parent reports success the moment the player
starts, well before playback or failure), so the path — and whatever
credentials it can lead you to — is available on the happy path as well as
the failure one. Read that log to diagnose a failure, but do not paste its
contents into shared output or a public issue without checking it first.
