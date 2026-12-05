# Lobster — Terminal Media Streamer

<p align="center"><img src="site/assets/mascot/mascot.svg" alt="Marlowe, the lobster mascot: a coral-red lobster in front of a terminal, waving and holding a remote" width="200"></p>

![Go](https://img.shields.io/badge/Go-1.22+-00ADD8?style=flat&logo=go&logoColor=white)
![Cobra](https://img.shields.io/badge/Cobra-CLI-blue?style=flat)
![fzf](https://img.shields.io/badge/fzf-TUI-hotpink?style=flat)
![mpv](https://img.shields.io/badge/mpv-default%20player-6f4e7c?style=flat)
![VLC](https://img.shields.io/badge/VLC-supported-orange?style=flat)
![IINA](https://img.shields.io/badge/IINA-supported-lightgrey?style=flat)
![ffmpeg](https://img.shields.io/badge/ffmpeg-download-red?style=flat)
![Security](https://img.shields.io/badge/security-hardened-green?style=flat)
![Platform](https://img.shields.io/badge/platform-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey?style=flat)
![License](https://img.shields.io/badge/license-GPL--2.0-blue?style=flat)

> **Search in your terminal. Stream instantly in your media player.**

Lobster is a security-hardened Go rewrite of [lobster.sh](https://github.com/justchokingaround/lobster). The original was a shell script; this version replaces every unsafe `eval` and shell interpolation with structured, auditable Go code.

---

## Features

- 🔍 Search movies and TV shows by name
- 🔥 Browse trending and recently added content
- 🎬 Stream in mpv, vlc, iina, or celluloid
- 🔄 Continuous playback — auto-plays next episode with 10s countdown (detached series plays carry on by themselves with mpv)
- 🧭 Episode navigation — next, previous, replay, episode list, cross-season
- ⬇ Download with ffmpeg for offline viewing
- 🌍 Subtitles with automatic language matching
- ▶ Watch history with resume on by default (`--continue=false` to start fresh)
- 🎞 Quality selection — 360p, 480p, 720p, 1080p (HLS variant matching)
- 📺 Live TV — free IPTV channels including a 456-channel Sports category ([jump to guide](#live-tv-and-sports))
- 📦 JSON output mode for scripting and piping
- 🛰 TBCPL catalog feed — keeps mirror domains fresh and broadens source/live-TV coverage

See [GUIDE.md](GUIDE.md) for detailed usage instructions.

---

## Requirements

1. **Go 1.27+** — build only
2. **fzf** — runtime (interactive menus)
3. **mpv** — default playback
4. **vlc** — alternative playback
5. **iina** — macOS playback
6. **ffmpeg** — required for `--download`

## Installation

### Quick Install (Linux & macOS)

You can easily install Lobster system-wide by running our automatic installation script. It automatically detects your OS and architecture, and downloads the appropriate system package (`.deb`, `.rpm`, or `.tar.gz`) to install dependencies like `fzf`.

```bash
curl -sSfL https://raw.githubusercontent.com/billmal071/lobster/main/install.sh | sh
```

### From Source (macOS / Linux)

```bash
brew install go fzf mpv

git clone https://github.com/billmal071/lobster && cd lobster

go build -o lobster .
sudo make install # installs to /usr/local/bin
```

### Quick Install (Windows)

Run this in PowerShell — it downloads lobster and installs dependencies (mpv, fzf, ffmpeg) automatically:

```powershell
irm https://raw.githubusercontent.com/billmal071/lobster/main/install.ps1 | iex
```

Or download the zip from [Releases](https://github.com/billmal071/lobster/releases/latest), extract, and double-click `install.bat`.

### From Source (Windows)

Install [Go](https://go.dev/dl/), [fzf](https://github.com/junegunn/fzf#windows), [mpv](https://mpv.io/installation/) (or [VLC](https://www.videolan.org/)), and optionally [ffmpeg](https://ffmpeg.org/download.html). Ensure they are in your PATH.

```powershell
git clone https://github.com/billmal071/lobster && cd lobster

go build -o lobster.exe .
```

Config is stored in `%APPDATA%\lobster\config.toml` and history in `%LOCALAPPDATA%\lobster\history.tsv`.

---

## Usage

```bash
./lobster trending
./lobster 28 Years Later: The Bone Temple
./lobster Star Wars -q 1080
./lobster version
```

---

## Flags

```
-c, --continue[=false]      (resume from history; on by default)
-a, --audio-language <lang>
-d, --download <path>
-j, --json
-l, --language <lang>
-n, --no-subs
-p, --provider <name>
-q, --quality <360|480|720|1080|best>
    --player <mpv|vlc|iina|celluloid>
-x, --debug
```

---

## Checking provider health

Providers break constantly — a domain moves, a player is replaced, an API starts
signing its requests. `lobster doctor` probes each one and names the stage that
broke, which is the difference between a cheap fix and a rewrite:

```
$ lobster doctor
Provider health (query: "The Matrix")

  ok   AnimeHeaven    1.207s           3 results, stream resolved
  ok   AnimeOnsen      3.31s           17 results, stream resolved
  ok   EZTV           2.165s           1 results, magnet resolved
  ok   FlixHQWS       1.759s           5 results, 3 servers, embed via Vidmoly
  ok   Nyaa            703ms           2 results, magnet resolved
  ok   TBCPL          1.159s           20 results, stream resolved
  ok   TBCPL(1shows)  1.927s           20 results, stream resolved
  ok   YTS            1.107s           7 results, magnet resolved
  FAIL 1337x          10.939s  search   1337x search: 1337x: https://1337x.to answered status 403
(further per-mirror 403 lines trimmed here)

8 of 9 providers usable.
```

Only sources lobster still wires in are probed. Soap2Day, MovieBox, VidNest,
FlixHQ (`flixhq.to`), KimCartoon, AllAnime and AniPub were retired on
2026-11-07, and VaPlayer on 2026-11-13, after each was verified dead upstream
with nothing to fix on lobster's side. A config file still naming one is
replaced with `flixhq.ws` (`auto` when `torrent_fallback` is on) with a
warning, so `lobster doctor` keeps working; an explicit `--base` naming one is
an error that says so. Both apply only when `api_url` is unset: with `api_url`
configured, `base` is never read, so a retired value is left alone with no
warning, `--base` accepts it, and the API provider is used. (A ref stamped with
a retired source still warns and is ignored.)

A failure at `search` usually means a moved domain or a renamed field. A failure
at `watch` or `embed` means the player changed. Pass a title to probe with
something else; anime providers are probed with an anime title automatically.
Exits non-zero when nothing is usable, so it works as a check.

In the sample above 1337x reads FAIL: every mirror answered 403, which is the
Cloudflare challenge lobster's own HTTP client cannot pass. That was observed from
one network on one day.
## Live TV and Sports

Live TV streams free, public IPTV playlists — by default the community-maintained
[iptv-org](https://github.com/iptv-org/iptv) index. No account and no API key.

### Watching football

Live TV lives in the dashboard, so start it with **no search query**:

```bash
./lobster
```

Then:

1. Press **`4`** to open the **Live TV** tab.
2. Pick the **Sports** category and press **Enter**. (It currently carries **456 channels**.)
3. Pick a channel and press **Enter** — it opens in your player.

After a channel starts, you get a **Next channel / Previous channel / Back to browser / Quit**
menu, so you can flip through the Sports lineup looking for the match without going
back to the list each time. On **mpv** the dead channels are skipped automatically;
on other players use the menu, and lobster tells you so on startup.

### Finding a specific match faster

456 channels is a lot to scroll. Press **`s`** or **`/`** to search channel names
directly — searching is a plain case-insensitive substring match on the channel
name, so search by **broadcaster, not by fixture**:

```
bein        → beIN SPORTS XTRA, beIN Sports USA, …
sky sport   → Sky Sport channels
espn        → ESPN feeds
dazn        → DAZN Combat, DAZN Darts, …
football    → CCTV-Storm Football, …
sport       → the broadest net
```

Searching `arsenal vs chelsea` will find nothing — there is no fixture metadata
in a playlist, only channel names.

### What to expect

These are free public streams, so a few things are worth knowing before kickoff:

- **Channel names carry annotations.** `[Geo-blocked]` means it will fail unless
  you are in the right country; `[Not 24/7]` means it only broadcasts part of the
  day. `beIN Sports USA (1080p) [Geo-blocked]` is a typical Sports entry.
- **Dead channels are normal.** Public IPTV links rot. mpv auto-skips them; after
  12 consecutive failures lobster stops so a fully-unreachable network can't loop.
- **Live channels can't be downloaded.** `--download` is rejected for Live TV.
- **First load is slow.** The category playlist is ~3 MB and is fetched once, then
  cached for the session.

### Adding your own playlists

If a match isn't on a free channel, point lobster at your own M3U playlists or an
Xtream-codes subscription in `config.toml`:

```toml
[live_tv]
# Include the built-in iptv-org playlist (default: true).
# Set false to use only your own sources.
iptv_org = true

# Include 1ball.pk live sports (default: true). Playback opens the match page
# in your default browser because the site's JavaScript player handles the stream.
oneball = true

# Extra M3U URLs or local file paths. A leading "~/" is expanded.
# If you put credentials in a URL here, percent-encode any "/", "?" or "#"
# inside them — "/" is %2F, "?" is %3F, "#" is %23 — so a password of
# "pa/ss" becomes "https://user:pa%2Fss@example.com/list.m3u". Left raw, the
# URL does not parse, and the error can quote the password up to that
# character as an "invalid port" — so redact it before sharing it.
playlists = [
  "https://example.com/sports.m3u8",
  "~/playlists/mine.m3u",
]

# Optional Xtream-codes subscription. When server is set, lobster builds the
# get.php m3u_plus URL for you and escapes username and password itself, so
# write those two as-is — no percent-encoding. A bare IPv6 address with a port
# must be bracketed: server = "[2001:db8::1]:8080".
[live_tv.xtream]
server = "example.com:8080"
username = "your-username"
password = "your-password"
```

Sources are merged in that order — iptv-org, 1ball.pk, your playlists, then
Xtream — so your own channels appear alongside the built-in sports listings.

---

## Use it from a coding agent

`lobster` ships an agent skill so you can ask Claude Code (or another agent)
to find and play something for you.

```bash
mkdir -p ~/.claude/skills
cp -r skills/lobster-play ~/.claude/skills/
```

Then just ask: *"find me The Matrix and play it"*. The agent will show you the
matches and wait for you to pick one before starting playback.

Under the hood it uses four non-interactive commands, which are useful for
scripting on their own:

```bash
lobster find "the matrix" --limit 5      # JSON candidates, each with a ref
lobster find "the bear" --type tv        # filter to movie | tv (case-insensitive)
lobster episodes --ref <REF> --season 2  # JSON season/episode listing
lobster play --ref <REF> --detach        # start playback, return immediately
lobster play --ref <REF> --season 1 --episode 1 --detach   # series with an episode list: keeps going to the next episode (mpv only; vlc, iina and celluloid stop after one)
lobster play --ref <REF> --season 1 --episode 1 --detach --autoplay=false  # stop after this episode
lobster channels                         # JSON categories + channel counts
lobster channels --category news         # JSON channels in a category, each with a ref
```

`find`'s response may also carry a top-level `warnings` array. It is absent
when there is nothing to warn about — which includes every search run under
`auto`, since broadening is then the intended behaviour. The entries it
currently emits all mean that an explicit base was in effect and some of the
printed results came from elsewhere, because `find` searches a fallback chain
as well. "In effect" is the `--base` flag when you pass one and otherwise the
`base` key in the config file, so a warning can appear on a command line that
never mentioned `--base`:

- `{"code": "base_not_used", "base": "yts", "results_from_base": 0,
  "results_total": 21}` — the requested base produced none of the printed
  results, so that source did not have the title.
- `{"code": "base_partially_used", "base": "yts", "results_from_base": 2,
  "results_total": 21}` — it produced some of them, and the rest are another
  source's rows.
- `{"code": "base_unknown", "base": "sopa2day", "results_from_base": 0,
  "results_total": 20}` — the value passed to `--base` names no source at all.
  An unrecognised base is not rejected; it falls through to FlixHQWS, the
  primary (when FlixHQWS returns fewer than three results, `find` also
  searches the fallback providers, so some rows can come from them). Fix the spelling rather than retrying. (A base
  naming a retired source — `soap2day`, `vaplayer` — is rejected outright
  when passed as `--base`; in the config file it is replaced with `flixhq.ws`
  (`auto` under `torrent_fallback`) with a warning; neither happens when
  `api_url` is set.)

`episodes` carries the same array for a different question — whether the
listing is the whole season:

- `{"code": "episode_list_incomplete", "provider": "animeonsen",
  "episodes_listed": 8}` — every episode printed was confirmed to exist, and
  enumeration never found the end of the season. Sources that have no episode
  index are enumerated by probing for each episode in turn, so "8 episodes" and
  "8 is as far as we got" are different answers and this is the one that
  distinguishes them. The count is where the probing stopped, not where the
  season does: treat the list as a floor, and expect more episodes.
- `{"code": "episode_list_unconfirmed", "provider": "animeonsen",
  "episodes_listed": 12}` — the weaker version of the same thing, and the
  common one. Enumeration did find the end — the episode after the last one
  printed answered "not found" — but could not re-check that on a request of
  its own, which is the check these sources need because a CDN under load
  answers "not found" for episodes it will serve. The list is very likely the
  whole season. It is not a floor in the way the code above is, and the two are
  separate codes because a single code fired on most correct runs and so said
  nothing.
- `{"code": "season_list_incomplete", "provider": "eztv"}` — the source could
  not fetch its whole release list, so `seasons` may be missing some. A season
  absent from it is not proof the season does not exist.
- `{"code": "episode_list_from_fallback", "base": "flixhq.ws",
  "provider": "tbcpl", "episodes_listed": 10}` — the source named by `--base`
  (or by the ref) could not list this season, so the listing came from a
  fallback provider. `provider` has always named whoever answered; this says
  that someone else was asked first and could not, which is a different fact
  and the one that matters: a fallback can list episodes it has no way to
  stream. Check that a ref from this listing actually plays before relying on
  the count.

The counts describe the rows you actually received, so `--type` and `--limit`
are already applied. Each row's `ref` names the source that produced it, where
that source has a base token of its own; a few are reachable only as fallbacks
and no `--base` value selects them, so their rows carry no base at all.

All four print JSON on stdout and never prompt — including on failure. `find`,
`episodes` and `channels` print nothing else, so their stdout is always
parseable; `play` shares stdout with the player unless you pass `--detach`
(see below).

`channels` and `play --ref` on a channel's ref are how an agent reaches live
TV. A ref from `channels` also plays with `play --ref --detach` — for a live
channel `--detach` matters even more than for a film, since the stream never
ends and the command otherwise never returns. `--season`, `--episode` and
`--download` are all rejected outright against a live ref. A live ref is
re-matched against the current playlists on every play rather than trusted as
a fixed position, so it survives a playlist reload or reorder and fails
closed (rather than guessing) if the match becomes ambiguous or the channel
is gone.

`play --ref` and `episodes --ref` both resolve against the base the ref
carries — the source that actually produced that row, which is not necessarily
the `--base` the search was run with, since `find` also searches a fallback
chain — and `play` forwards any flags you pass explicitly (`--base`,
`--quality`, `--player`, `--provider`, `--language`, `--audio-language`,
`--no-subs`, `--debug`, `--continue`, `--autoplay`) to the detached child so overrides still
apply in the background. A detached play of a series turns `--autoplay` on for the child unless you
pass `--autoplay=false`, which plays just the one episode. A title that resolves as a single stream with no episode list plays one episode either way. Scripts and agents that relied on one episode per `play --detach` must
now pass `--autoplay=false`.

`--detach` is what makes the stdout-is-only-JSON guarantee hold: attached, the
player inherits lobster's stdout and its progress output is interleaved with
the envelope. That is deliberate — a human running `lobster play --ref` should
still see the player — so a script must pass `--detach` and read the player's
output from the `log` path in the response.

Failures use the same envelope — `{"schema": 1, "error": {"code": ..., "message": ...}}`
— so stdout always parses. The exit code is what to branch on:

| Exit | Meaning | What it usually means |
| ---- | ------- | --------------------- |
| `0` | Success | — |
| `1` | Bad invocation | Malformed `ref`, missing `--season`/`--episode`, `--season`/`--episode`/`--download` given for a live ref, unknown flag, unrecognised `--type`, `--download` (unsupported by `play`), or an invalid config value. Also internal failures such as an unwritable cache directory. Retrying unchanged will not help — except `error.code: "not_configured"` from `channels` or a live `play --ref`, which means no live TV source is configured at all, not a bad command |
| `2` | Nothing matched | A misspelling, or a season/episode number the show does not have. For a live ref, `error.code: "no_results"` means the channel is no longer in the playlist (re-run `channels`) and `error.code: "ambiguous_channel"` means the ref now matches more than one channel and lobster refused to guess (also re-run `channels`) |
| `3` | Every provider failed | The title exists, the sources are down. Run `lobster doctor`; do not suggest a spelling fix. From `play --detach` it means something narrower — the background process started and then died within a second, and the error message names the log that says why. For a live ref it also covers the channel's own playlist failing to load on replay — the channel likely still exists, retry later |
| `4` | Player unavailable | mpv (or whichever player is configured) is not installed or not on `PATH`. From `play --detach` it also covers a background process that could not be started at all — distinct from exit 3, which is one that started and then died |

Always check `error.code`, not just the exit code — as the `not_configured`,
`no_results` and `ambiguous_channel` cases above show, the same exit can mean
"you called it wrong" for one command and something else entirely for
another. Check `schema` before trusting the shape of the rest.

## Configuration

Config file location:
- **Linux/macOS:** `~/.config/lobster/config.toml`
- **Windows:** `%APPDATA%\lobster\config.toml`

```toml
player = "mpv"
quality = "1080"   # or "best" for the highest the source offers (uncapped)
subs_language = "english"
audio_language = "english"   # preferred audio track on multi-dub releases
history = true
auto_next = true
download_dir = "~/Videos/lobster"

# Provider selection (default: auto)
# "auto" means "no preference": movies play from YTS where YTS carries them,
# series always go to a scraping source (YTS has no TV catalogue), and
# anything YTS does not carry falls back to flixhq.ws. Any other value is an
# explicit choice and is used for both content types.
# Available: auto, flixhq.ws, tbcpl, 1shows.org, animeonsen, animeheaven,
# vidrock (unofficial third-party HTTP API, TMDB ids), yts,
# nyaa (anime torrents), eztv (TV series torrents), 1337x (film and series
# torrents)
# All other providers except animeheaven (used only when named) are
# automatically used as fallbacks (the torrent ones only with
# torrent_fallback = true).
# Retired (replaced with "flixhq.ws" — "auto" under torrent_fallback — with a
# warning here; an error as --base; neither when api_url is set): soap2day,
# moviebox, vidnest, flixhq.to, kimcartoon, allanime, anipub, vaplayer.
# What each value covers, and which of them cannot list a series' episodes, is
# in GUIDE.md -> "Content sources"; `lobster doctor` reports which are working
# right now. Changing base loses in-progress resume positions, because history
# is keyed on the provider's own ID — see GUIDE.md -> "Changing source loses
# your resume positions".
# base = "auto"

# yts, nyaa, eztv and 1337x are BitTorrent, not HTTP streaming. They play while
# downloading, but also make you a participant in the swarm: your IP is visible to every peer
# and to the monitoring firms that sit in them, which ordinary streaming never
# does. This applies to the default install, because "auto" plays movies from
# YTS — set base = "flixhq.ws" (or another explicit non-torrent source, or
# api_url) and leave torrent_fallback false to never join a swarm. Naming yts,
# nyaa, eztv or 1337x joins one even with torrent_fallback false. Otherwise use a VPN.
# Needs a 64-bit build, or the classic storage backend, which lobster selects
# for you on a run that may stream a torrent (GUIDE.md -> "Torrent storage
# backend"). Pieces land in ~/Videos/.lobster/ and are removed when playback
# ends; torrent_dir moves them (GUIDE.md -> "Where torrent data lands").

# Where a streaming torrent's pieces are written. Unset means
# ~/Videos/.lobster/torrent-<random>, on the same volume as your home
# directory rather than on the small filesystem /tmp usually lives on — a 4K
# remux can be tens of gigabytes. The directory is deleted when playback ends.
# torrent_dir = "/mnt/scratch/lobster"

# Lifted AllAnime's adult filter on search. Inert since AllAnime's retirement
# (see base above); kept so existing config files still parse.
# allow_adult_anime = false

# Optional: use a consumet API backend instead of the built-in scraper.
# Self-host from: https://github.com/consumet/api.consumet.org
# When set, lobster uses this API for search, streaming, etc. It overrides
# `base` entirely, and counts as an explicit source: movies are not routed to
# YTS. With torrent_fallback left false, such a run never joins a swarm —
# torrent_fallback = true puts YTS, EZTV, Nyaa and 1337x back in the fallback chain
# whatever api_url says.
# api_url = "https://your-consumet-instance.example.com"

# Optional: your own TMDB API key, for richer lists (see "TMDB catalogue"
# below). LOBSTER_TMDB_KEY overrides it.
# tmdb_api_key = "..."

# Live TV sources. See "Live TV and Sports" above.
[live_tv]
iptv_org = true          # include the built-in iptv-org playlist
oneball = true           # include 1ball.pk live sports (opens its match page in your browser)
playlists = []           # extra M3U URLs or local file paths
```

### TMDB catalogue (optional)

With a TMDB API key, the Movies, Series and Anime tabs and the `trending` and
`recent` commands list titles from the official TMDB API instead of the
streaming source. This is the only way the Anime tab shows anything, and
`recent` works where the source's own list is gone. Get a free key from your
own account at themoviedb.org, then set `tmdb_api_key` in `config.toml` or the
`LOBSTER_TMDB_KEY` environment variable (the variable wins). Either a v3 API
key or a v4 read access token works. A key in `config.toml` feeds only these
lists; title search needs the environment variable (see below).

- The key is sent only to `api.themoviedb.org`, is never written to logs or
  printed by `lobster doctor`, and is not shipped with lobster.
- Playback is unchanged: picking a catalogue title searches the usual sources
  by title and year (`tbcpl`, `1shows.org` and `vidrock` take its TMDB ID
  as their own). The catalogue supplies lists and details, never streams.
  A catalogue title TMDB gives no release year for is not played or
  downloaded by a source that matches by title, since a title alone cannot
  tell it from a same-titled remake. Sources that take its TMDB ID as their
  own still play it, and if one cannot list its seasons, the fallback sources
  are tried only with a known year, never on the title alone. A
  queued download of a catalogue title asks TMDB for its year when it starts. Resuming a catalogue title
  from history, which stores no year, opens the usual picker when the source
  lists that title, so you confirm which work it is. If the source lists none,
  lobster asks TMDB for the title's release year and tries the usual fallback
  sources with it. Under
  `--base tbcpl`, `1shows.org` or `vidrock`, whose own IDs look like TMDB's,
  history entries are treated as the source's own and resume as before.
- Without a key nothing changes, except one line saying the key enables richer
  lists. If TMDB rejects the key, rate-limits you or cannot be reached, lobster
  says so in one line and shows the source's own list instead.
- Anime tab: Japanese-language animation, most popular first. It has no
  "recent" list: the anime source returns none, with or without a key.
- Responses are cached in memory for ten minutes.

This product uses the TMDB API but is not endorsed or certified by TMDB. The
TUI shows this notice in its footer while a list from the catalogue is on
screen, and `lobster trending` and `lobster recent` print it above a list from
the catalogue. TMDB's terms allow non-commercial use only and require you to use your
own key; read them at https://www.themoviedb.org/api-terms-of-use before
enabling this.

### TMDB key for title search

`tbcpl`, `vidrock`, `eztv` and the TBCPL embed fallback find titles through
TMDB. Without a key they use the keyless `www.themoviedb.org` search, which
TMDB now answers with HTTP 403, so their title search fails. Get a free key
from a themoviedb.org account and export it:

```sh
export LOBSTER_TMDB_KEY="..."   # v3 API key or v4 read access token
```

With it set, search goes to `api.themoviedb.org/3/search/multi`, and `eztv`
reads IMDb ids from `/tv/{id}/external_ids`. A key TMDB refuses (HTTP 401 or
403) fails the search with `TMDB API rejected the key in LOBSTER_TMDB_KEY`;
lobster does not fall back to the keyless search, so a bad key is not hidden.
Title search reads the key from the environment only, not from `tmdb_api_key`
in `config.toml`. The key is sent only to `api.themoviedb.org` (redirects are
not followed) and kept out of error messages.

---

## Project Structure

```
lobster/
├── main.go                 # Entry point
├── cmd/                    # CLI commands (Cobra)
│   ├── root.go             # Root command, config loading, global flags
│   ├── search.go           # Search → select → play flow
│   ├── session.go          # Continuous playback loop and episode menu
│   ├── trending.go         # trending and recent commands
│   ├── history.go          # Watch history resume
│   └── version.go          # version command
├── internal/
│   ├── config/             # TOML config loading and validation
│   ├── download/           # ffmpeg-based downloading
│   ├── extract/            # MegaCloud stream URL extraction and decryption
│   ├── history/            # Watch history (TSV storage)
│   ├── httputil/           # Hardened HTTP client, input sanitisation
│   ├── media/              # Shared types (Stream, SearchResult, etc.)
│   ├── player/             # Player backends (mpv, vlc, iina, celluloid)
│   ├── playlist/           # Episode navigation and session state
│   ├── provider/           # Content providers (FlixHQ scraper, Consumet API)
│   ├── subtitle/           # Subtitle download and language matching
│   └── ui/                 # fzf-based terminal UI
├── Makefile
└── go.mod
```

---

## Running Tests

```bash
make test    # Run all tests with race detector
make lint    # Run go vet
```

---

## Security

Built to remove the shell attack surface entirely.

- No shell evaluation — uses `exec.Command` only
- Strict input sanitisation
- Path traversal protection
- TLS 1.2+ enforced
- Randomised mpv IPC sockets
- Safe TOML config parsing (data only)

---

## Credits

<img src="site/assets/tmdb/tmdb-primary-long-blue.svg" alt="TMDB" width="200">

This product uses the TMDB API but is not endorsed or certified by TMDB.

The optional TMDB catalogue (see "TMDB catalogue (optional)" above) lists titles
from the TMDB API once you set `tmdb_api_key` or `LOBSTER_TMDB_KEY`. The logo is
TMDB's "Primary long (blue)" SVG from
https://www.themoviedb.org/about/logos-attribution, unaltered.

---

## License

Licensed under the **GNU General Public License v2.0** — see [LICENSE](LICENSE).

Lobster is a Go rewrite of [lobster.sh](https://github.com/justchokingaround/lobster),
which is itself GPL-2.0. GPL-2.0 is copyleft, so this project stays under the same
licence as the work it derives from: you are free to use, study, modify, and
redistribute it, provided derivative works remain GPL-2.0 and ship their source.
