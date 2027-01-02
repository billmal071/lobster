# Lobster User Guide

## Quick Start

```bash
# Search and play
./lobster "breaking bad"

# Browse trending
./lobster trending

# Resume from history
./lobster history
```

## Searching

Pass your query as arguments or let lobster prompt you:

```bash
./lobster the bear             # search by name
./lobster                      # interactive search prompt
./lobster trending             # browse trending content
./lobster recent               # browse recently added
```

After searching, use fzf to select a result. Lobster shows metadata (rating, genre, synopsis) and asks for confirmation before playing.

## Continuous Playback (TV Shows)

When watching a TV show, lobster plays episodes continuously. After each episode finishes:

1. A **10-second countdown** starts: `Playing in 10s — press any key for menu, q to quit...`
2. If you do nothing, the **next episode auto-plays**
3. Press **any key** to open the navigation menu
4. Press **q** to quit immediately

### Navigation Menu

When you interrupt the countdown, you get these options:

| Option | What it does |
|--------|-------------|
| **Next episode** | Play the next episode |
| **Previous episode** | Go back one episode |
| **Replay current episode** | Watch the current episode again |
| **Episode list** | Pick any episode from the current season |
| **Quit** | Exit lobster |

### Cross-Season Navigation

- At the **last episode of a season**, "Next episode" jumps to the first episode of the next season
- At the **first episode of a season**, "Previous episode" goes to the last episode of the prior season
- At the **last episode of the last season**, lobster prints "End of series" and exits

### Disabling Auto-Play

If you prefer to always see the menu without a countdown, set `auto_next = false` in your config:

```toml
# ~/.config/lobster/config.toml
auto_next = false
```

## Quality Selection

Use `-q` to set your preferred video quality:

```bash
./lobster "inception" -q 720       # prefer 720p
./lobster "the bear" -q 1080      # prefer 1080p (default)
./lobster "anime" -q 480          # prefer 480p
```

Lobster parses the HLS master playlist and selects the variant closest to your preference. If your exact quality isn't available, it picks the closest one that doesn't exceed it.

The quality lobster reports (in `--json` output and the warning below) is what plays, not what you asked for. Where lobster reads the source's HLS ladder (MegaCloud, Vidrock), it reports the height of the variant it chose; when Vidrock plays a master playlist whole, that is the tallest rendition the master lists, which is what mpv picks. Torrent sources report the release's quality label (`1080p`), and Byse, MovieBox, Consumet, AnimeOnsen and VidNest's download links report the height the source states. A source that returns a single media playlist or a bare URL with no resolution (Vidzee, VaPlayer, VidNest's other formats, Netu, VidWish, or a ladder that lists only `BANDWIDTH`) reports an empty quality: lobster does not download segments to measure it.

When you ask for a specific quality with `-q` or `quality` in the config file, and the stream is lower or its height unknown, lobster prints one line on stderr and plays anyway:

```
lobster: requested 1080p, this source only has 480p
lobster: requested 1080p, this source does not report its resolution
```

There is no warning for `best`, when the request is met, or when the quality comes only from the built-in default (1080).

## Subtitles

Subtitles are enabled by default, matched to your configured language.

```bash
./lobster "parasite" -l spanish   # Spanish subtitles
./lobster "movie" -n              # disable subtitles
```

`-l` takes a language name (`english`) or, for the languages lobster knows, its ISO code (`en`, `eng`). SubDL and OpenSubtitles are searched by the language's two-letter code: a two-letter code lobster does not know (`uk`) is sent unchanged, and any other value it does not know searches English. Only subtitles in that language reach the player, at most three HTTPS tracks in the order the source lists them, skipping any whose URL or label names another episode (`S01E01` while S01E02 plays). A track's language is read from its language tag; when the tag is missing or names no language lobster knows (`und`, `unknown`, `xyz`), from its label; and when the label names none either, from the last language its file name names (`english_1.vtt`; `English.Subs.Spanish.srt` is Spanish), so a track labelled `English` at `es.vtt` is English. In a tag or label a code counts only as the first word, so `SDH-en` is English but `English [HI]` is not Hindi and `Spanish (AR)` is not Arabic; a full language name counts anywhere, and within one word the first language decides, so `eng-Spanish` is English. A region in a tag belongs to its language: `es-AR` is Spanish, never Arabic, and a two-letter uppercase part after the first is always a region, so `ro-AR` is not Arabic either; `-l portuguese` takes `Portuguese-br`, and `-l portuguese-br` takes only tracks tagged that way. When the source lists no track in your language, the player gets none of the source's tracks. With `subs_language = ""` the source's tracks in every language are kept, still at most three. With `-n` the player gets none. mpv is also passed `--slang` so it picks a track in that language. Downloads pick the source's tracks by the same rule, skipping any that are not HTTPS, and try at most three: a track whose download fails is not replaced by a later one.

## Downloading

Download instead of streaming:

```bash
./lobster "movie" -d ~/Videos              # download a movie
./lobster "show" -d ~/Videos               # download individual or batch episodes
```

When downloading TV episodes, lobster offers batch options:
- **Download all episodes** in the selected season
- **Download range** — e.g., `1-5`, `3,7,9`, `1-3,7,10-12`

The local proxy that de-obfuscates fake-PNG HLS streams (for playback and `-d`) and the TUI download queue's HLS downloads only fetch public addresses. They refuse a playlist, segment or redirect whose host is `localhost`, a scoped IPv6 literal, a malformed IPv4 address (a host ending in a decimal or `0x` number that is not a valid IP address, such as `0177.0.0.1`, `127.1` or `127.0.0.1.`), or an address in one of the ranges listed under [TBCPL catalog feed](#tbcpl-catalog-feed), whether written in the URL or resolved from a hostname. A plain `http` segment is fetched, but not after a redirect from `https`. When an `HTTP_PROXY`/`HTTPS_PROXY` environment proxy carries the request, lobster first resolves the host itself and refuses it if any address is local or if the name does not resolve; the proxy may still resolve the name to a different address. The de-obfuscating proxy answers 502 when the upstream fails or returns a non-2xx status, so the player sees an error instead of decoding an error page as video. The queue's non-HLS file downloads are not checked this way.

A download never writes into the file it is going to replace. Everything a download writes goes first to a working file next to the target, and that file is renamed over the target only when it is complete. The queue's HTTP download works in `<name>.part`. `-d` works in `<name>.dpart`, and when a later attempt resumes also in `<name>.rest.dpart` (the remainder) and `<name>.join.dpart` (the joined video); it never reads or changes a `<name>.part`. Everything else (the queue's segments and its joined video, and `-d`'s concat list, `.concat.txt`) goes to a temporary file named `.<name>.<random>.stage`. When `<name>` with one of these suffixes would be longer than 255 bytes, the working file is named `<name>` cut short, then `~` and eight hex digits, then the suffix; the name is the same on every run. A download that fails or is cancelled leaves an existing video as it was, and `-d` does not delete it after its last failed attempt. A cancel is checked just before the final rename, not during it: one that arrives in that instant can still be followed by the rename, which then puts the complete new video in place. The queue's HTTP download that is cancelled at that check removes its complete `.part`, so its next try downloads from the start. If the final rename fails, the working file is removed, except the queue's `.part`, which is kept and resumed by the queue's next try, and a finished `-d` video in its `.dpart` or `.join.dpart`: the remaining attempts of that `-d` run only retry the rename and download nothing again. If those fail too, that file is left where it is, playable under its working name (a finished `.join.dpart` with the `.dpart` it was joined from still beside it), and the next `-d` run removes them and downloads from the start (see Resuming). A retry renames only the file that attempt finished: if another file is at that name by then, the run fails and leaves it. The download directory must allow lobster to create, rename and remove entries. If lobster is killed, a `.stage` file can be left behind; lobster does not clean these up and they are safe to delete. A killed `-d` leaves only fixed names (those three, `.concat.txt` and the lock file `<name>.lock`), unless it is killed in the instant it writes `.concat.txt`, which goes through a `.stage` file: the next `-d` of the same title takes over the lock file, removes the other four before it downloads anything, and removes the lock file when it ends.

- **What is refused.** A symlink, directory or anything else that is not a regular file at a target is refused: nothing is written to it or through it, and it is left in place. A refusal fails the download without retrying. If a symlink appears at the target while the download runs, the rename replaces the link and does not write to the file it points at; a directory or other non-regular file appearing there fails the download. A hard link at the target is not written through either: the rename replaces that name and the other name keeps its content.
- **Permissions (Linux and macOS).** A working file is created with the usual mode under your umask (the queue's HTTP download as 0644, everything else as 0666; `-d`'s concat list is always 0600, whatever the umask) and never wider than the file it replaces, so a 0600 video stays 0600. The remainder and the joined video of a resumed `-d` download are also no wider than the file they resume from. If the new file's group differs from the old file's, or from the group of the file a `-d` download resumes from, the new file has no group permission bits. Both rules are applied before any media is written and again just before the rename, in case either file was made stricter meanwhile; a `.part` kept from an earlier run, or a `.dpart` kept from an earlier attempt, is narrowed the same way when it is reopened. Lobster never changes a file's group and never adds permission bits for the group or for others. For the owner it adds two things: a working file that ffmpeg writes is readable and writable from then until it is renamed or removed, and a `.part`, `.dpart` or `.join.dpart` stays readable and writable so that it can be resumed or its rename retried. Just before the rename such a file is set to its final mode plus owner read, and the exact final mode is set right after the rename, so a run killed between the two leaves a file its owner can still open. If setting that exact mode fails, the video is complete and in place and the download counts as done; the file keeps owner read, which `-d` reports on stderr and the queue does not report. When `-d` retries a rename, the file gets the mode the first rename would have given it. A `.part` lobster kept after a failed download has those owner bits on disk, and when a later run resumes and completes it the video is published with them even if your umask would have dropped them, though still never wider than a video already at the final name (over a 0444 video the result is 0400). A `.part` found without one of them is published without it only when the download that made it writable completes; if that download fails, the `.part` is kept with both bits like any other, and later resumes follow the rule before this one (see Resuming). The result is a new file: the old file's owner, group, ACL and extended attributes are not carried over, and a default ACL on the directory still applies.
- **One download per file.** While a download runs it holds a lock on its output, an operating system lock on an empty file named `<name>.lock` next to it, and no other lobster download, from the queue or `-d`, in the same process or another, writes that output or its working files. A second `-d` fails at once, and says that another lobster download is writing the file. A second queue download waits up to 10 seconds and then fails with the same message; retry it once the first is done. The wait is there for a paused download that is still stopping when you resume it. Pausing or cancelling stops the queue's joining of segments part way, within 4 MiB; the segments stay, nothing is put at the final name, and the next try joins them from the start. A disk that takes longer than the 10 seconds to finish one write can still make the resumed download fail; retry it. A `-d` that finds the video already complete skips it without taking the lock. The `<name>.lock` is removed when the download ends, whether it succeeded or not. One can be left behind when lobster is killed or interrupted, when the directory can no longer be written, or on Windows when a second download tries the lock at that instant. The lock itself ends with the process, so the next download of that file takes the leftover over and removes it. A symlink, anything else that is not a regular file, or a file that is not empty at that name is not lobster's: the download fails with an error that names it, and it is left in place. A name too long for the suffix is cut short as for the working files. Do not delete a `<name>.lock` while its download runs: a second download could then start. The lock does not cover a lobster version from before it existed, and it covers other machines on a network share only as far as the share passes locks between them. On a filesystem without file locks it still keeps downloads of one lobster process apart, but not those of two.
- **Resuming.** The queue's HTTP download keeps its `.part` when it fails and renames it over the video when it is complete. It resumes by asking the server for the bytes after those already in `.part` and appending them; if the server ignores the range, the `.part` is restarted from zero. The bytes asked for are those after the end of the `.part` as it is when the request is made, and they are written at that end. A partial answer that was not asked for, or whose `Content-Range` is malformed, starts at another byte than the `.part` ends at, ends before it starts or gives a total that is not past its end, is refused and the request tried again. When the answer gives a total and fewer bytes arrive, the download is not finished: the `.part` keeps what arrived and the next try asks for the rest. A `Content-Range` with `*` for the total, or no `Content-Range` at all, is accepted as before. A download the queue starts from the beginning asks for the whole file and empties an existing `.part` only when the server answers with it. Before each request, and again before it empties or appends to the `.part`, the queue's download checks that the `.part` name still holds the file it has open; if it does not (something else has renamed it into place meanwhile), it stops with an error, does not retry and writes nothing. What keeps two downloads of one file apart is the lock described above; this check is for a writer that does not take it. `-d` renames its `.dpart` over the video when ffmpeg has downloaded all of it there. When that ffmpeg run fails, `-d` keeps the `.dpart` for its next attempt only if ffprobe can read a duration from it, and removes it otherwise. `-d` makes three attempts; when the last one fails it removes the `.dpart`, so a `-d` whose download failed three times leaves no working file behind; a `-d` stopped by a refusal leaves the refused entry, its `.dpart` and, when the refusal came at the last rename, a finished `.join.dpart` in place, and still removes the `.rest.dpart` and `.concat.txt` it made itself. A `-d` resumes only within one run: the next attempt downloads the rest to `.rest.dpart`, joins the two into `.join.dpart`, renames that over the video and removes the `.dpart`; if downloading the rest or joining fails, the `.dpart` stays as it was and the other two are removed, except when the two cannot be joined exactly (below). Nothing is resumed from one run to the next, so one video never mixes two selections of stream, quality or subtitle: every `-d` run that does not find the video already complete starts by removing the `.dpart`, `.rest.dpart`, `.join.dpart` and `.concat.txt` an earlier run of the same title left (a killed run, or one whose finished video could not be renamed), and downloads from the start. One of those names that holds a symlink, something else that is not a regular file, a file with another hard link or, on Linux and macOS, a file of another user is not removed, and then none of the four is: the run fails before it downloads anything and leaves them in place. An incomplete video at the final name (older versions of lobster left one after an interrupted download) is not resumed from either: it stays until the new download is complete and replaces it. Without ffprobe nothing is resumed and each attempt starts over. A `-d` download with a subtitle file is not resumed either: each attempt downloads from the beginning, because the seek that resumes the video does not move the captions. The rest is asked for from two seconds before the last packet of whichever of the `.dpart`'s video and audio ends first (an interrupted HLS download can leave them a segment apart) and usually starts at a keyframe before that, so the two overlap. Lobster lists the packets of both with ffprobe and finds, for the video and for each audio stream, the one place where the rest repeats the `.dpart` to its end. The join plays the `.dpart` up to the last packet of each stream and continues with the rest from its copy of that packet, because an interrupted download can cut the last packet short. Before the rename lobster checks that the joined video holds exactly those packets, each within 5 ms of its planned time once a single shift common to all streams is allowed for, so nothing plays twice and nothing is missing at the join. A `.dpart` can be joined when it holds one video stream, with or without audio, and nothing else. When the two cannot be lined up, or the joined video is not as planned, `-d` says `Starting over`, empties the `.dpart` and downloads the whole video in the same attempt. Known cases are: the rest starts after the end of the `.dpart` (keyframes far apart in an MPEG-TS stream); an HLS playlist restarts its timestamps (`EXT-X-DISCONTINUITY`) and the `.dpart` reaches well past that point, where ffmpeg returns an empty rest; fragmented-MP4 HLS with ffmpeg 5.1, which returns an empty rest too; Opus audio with ffmpeg 5.1, which can move the video more than 5 ms against the audio in the join; repeated packets that differ in data or spacing, except that the data of the last packet of a stream may differ when the repeated ones before it all match; and repeated packets that match in more than one place near the expected time. It also starts over, without downloading the rest first, when the `.dpart` holds anything else (a subtitle track inside the stream or a second video stream, for example) or ffprobe cannot list its packets, and with an ffmpeg that cannot leave out packets by number, as before 5.0. When ffmpeg itself fails while joining (a full disk, for example), it does not start over: the `.dpart` is kept, and the next attempt, if one is left, downloads the rest and joins again. Each check reads the whole file from disk, so a join takes longer than a plain copy. On Linux and macOS, a `.part` of your own that lacks the owner read or write bit is given both back and resumed (a file of another user is never changed). When that download completes, the video gets no bit the `.part` lacked before, so a write-only (0200) `.part` becomes a 0200 video, and a 0200 `.part` over a read-only 0444 video becomes a video with no permission bits; the mode the `.part` was found with is remembered only for that one download. If it fails again the `.part` stays readable and writable, and a later resume publishes it with those two bits, still no wider than a video already at the final name: the 0200 `.part` over the 0444 video then becomes a 0400 video. A `.part` with neither bit cannot be opened and is replaced. A `.part` that is a symlink, is not a regular file, has another hard link, belongs to another user or still cannot be opened for writing is not used: lobster removes that name (never the file a link points at) and starts from zero, and the download fails if the name cannot be removed. The same applies to a `.dpart` or `.join.dpart` that changes into one of those between two attempts of a `-d` run, or before an attempt starts over, except when the attempt only retries a rename: then the run fails and leaves it in place. Whatever appears at the `.rest.dpart` or `.concat.txt` name during a run is unlinked without being opened when an attempt needs that name.
- **HLS in the queue.** From a master playlist the queue downloads the variant with the highest `BANDWIDTH` (the last of them when several are equal or none gives one); it does not apply `quality`. It fails these streams with a message that says to play them or use `-d`: one encrypted with plain AES-128, one with a separate init section (`EXT-X-MAP`, as fragmented MP4 has), one whose segments are byte ranges of a larger file (`EXT-X-BYTERANGE`; a range that starts at 0, or gives no start, of a file listed only once is accepted and the whole file is downloaded), and one whose picked variant has its sound only in a separate playlist. Any other encryption (`SAMPLE-AES`, a DRM key format, or a key tag it cannot read) fails with a message to choose another source. It also fails when a playlist request is not answered with a 2xx status or not with a playlist (no `#EXTM3U`), when a playlist is over 10 MiB, and when master playlists are nested more than five deep. A resumed download keeps the segments it has when the stream URL and the variant are the same as before and the segments are still at the same URL paths, so a new token or host in the segment URLs does not matter. In that case it first downloads the last saved segment whose URL changed again, and starts over if its bytes differ from the saved ones or the saved file is missing; if that request fails, the download fails and keeps its segments for the next try. When one of those differs, or the download was started by a version that did not record the variant, it keeps them only if every segment URL is unchanged. Otherwise it downloads all of them again.
- **How ffmpeg gets the file.** On Linux and macOS ffmpeg writes through a descriptor lobster passes it (`/dev/fd/N`), so swapping the working file's name while ffmpeg runs does not redirect the write. Before any rename, and before it joins a downloaded remainder, lobster checks that the working file's name still holds the file it created and fails the download if it does not. When a download fails, it removes a working file only if the name still holds that file, and leaves a name that holds something else. The `.dpart` after a successful join and `.concat.txt` are removed by name, as are all four `-d` working names after a retried rename succeeds. That check and the rename are two steps: something swapped in between them is moved to the target's name (a symlink is moved as a link; the file it points at is not written). On Windows, and where `/dev/fd/N` does not reopen the file (some containers and chroots), ffmpeg opens the working file by name with `-y`: a symlink swapped in at that name after lobster creates it is followed and the file it points at overwritten. After a successful ffmpeg run the check above fails the download; after a failed run nothing checks, so the overwrite goes unreported. The join then reads the remainder by name, so a swap after that check is read into the video.
- **Windows.** The permission and group rules do not apply and file owners are not checked. Hard links are checked as on Linux and macOS.
- **What is still read by name.** ffprobe reads the video, `.dpart`, `.rest.dpart` and `.join.dpart`; ffmpeg reads `.concat.txt` and the two files it lists, and the subtitle file passed to `-d`. The queue does not run ffmpeg and puts no subtitle in the video: it joins an HLS download's segments itself, opens each one and refuses a symlink and a segment that has another hard link. The queue checks once, when it starts, that `.parts` is a real directory. Symlinks in the directories above these files are followed, including the show and season folders and a `.parts` directory swapped after that check, so keep the download directory where other local accounts cannot write.

## Watch History

Lobster saves your watch position. Resume where you left off:

```bash
./lobster history          # pick from watch history
./lobster "show" -c        # auto-resume from last position
```

## JSON Output

For scripting, get stream metadata as JSON:

```bash
./lobster "movie" -j | jq .url
```

Output format:
```json
{
  "title": "Movie Title",
  "url": "https://...",
  "quality": "720",
  "quality_warning": "requested 1080p, this source only has 720p",
  "subtitles": [...]
}
```

`quality` is the stream's height as described under [Quality Selection](#quality-selection), or `""` when the source does not report one. `quality_warning` is present only when a quality you requested is not met, and carries the same text as the stderr line.

When the source's CDN requires an `Origin` header (`vidrock`, and TBCPL's Peak server), the
output also has an `"origin"` key holding it as `scheme://host`; otherwise the
key is absent. The Referer and User-Agent a source needs are not printed.
HLS streams from Peak have their segments wrapped in a fake-PNG header that only
lobster's own proxy removes, so the printed `url` does not play directly even with
that Origin.

## Scripting and Agents

The commands above all use fzf, so they wait for a human. Three commands don't:
`find`, `episodes` and `play`. They never open a picker, never wait for input,
and print a JSON envelope on stdout — including when they fail.

### Finding something

```bash
./lobster find "the matrix"              # every match, as JSON
./lobster find "the bear" --type tv      # only series (movie | tv, case-insensitive)
./lobster find "dune" --limit 5          # cap the result count
```

```json
{
  "schema": 1,
  "results": [
    {"idx": 0, "ref": "eyJpZCI6...", "title": "The Matrix", "year": "1999", "type": "movie"}
  ]
}
```

The `ref` is the handle for everything else. It is opaque — don't build one or
edit one, just pass back what `find` printed. It carries the title, year and
type as well as the ID, plus the base it was found under, so `episodes` and
`play` resolve it against the same source without you passing `--base` again.
`idx` is only meaningful inside the payload it came from; results vary between
runs, so don't hold on to it.

### Listing episodes

```bash
./lobster episodes --ref "$REF"             # first season
./lobster episodes --ref "$REF" --season 2  # a specific one
```

```json
{
  "schema": 1,
  "title": "Some Show",
  "seasons": [1, 2, 3],
  "season": 2,
  "episodes": [{"number": 1, "title": "Pilot"}]
}
```

`seasons` is the full list, so one call tells you both what exists and what is
in the season you asked for.

### Playing

```bash
./lobster play --ref "$REF" --detach                          # a movie
./lobster play --ref "$REF" --season 2 --episode 3 --detach   # an episode
```

```json
{
  "schema": 1,
  "status": "started",
  "pid": 48213,
  "title": "The Matrix",
  "log": "/home/you/.cache/lobster/play-847264193.log",
  "resume_tracking": true
}
```

A series ref needs both `--season` and `--episode` — without them playback would
fall through to the interactive picker and hang, so `play` rejects it instead.

Pass `--detach` from a script. Attached, the player inherits lobster's stdout so
that a human running `play --ref` still sees mpv's output — which means the JSON
envelope is interleaved with progress lines and won't parse. `--detach` sends
the player's output to the `log` file and returns in about a second.

That second is the whole caveat: `"status": "started"` means a player process
exists, not that anything is on screen. Finding a working source usually takes
five to thirty seconds, so most failures land after the envelope was printed.
The `log` path is where they land, and it's randomly named rather than derived
from the pid, so keep it. `resume_tracking` says whether the configured player
reports playback position — only mpv does.

Attached, playing an episode starts the same continuous-playback session
described above: the countdown runs when it ends and the next episode follows.
Detached there is no terminal for that menu, so a detached series play that has an episode list carries on
by itself (`--autoplay` is on by default there). Pass `--autoplay=false` to stop
after the episode you asked for. This changed: scripts and agents that call
`play --detach` on a series used to get one episode and now get the whole run.

`--autoplay` (off by default for attached play and for movies; on by default for
`play --detach` on a series) makes `play` carry on by itself: when an episode
plays to its end, the next one in the season starts, and after a season's last
episode the next season's first. It stops at the end of the series (or of a season whose list may be incomplete), when an
episode fails to resolve, and whenever you close the player before its last ten seconds (the last tenth of the runtime for an episode shorter than 100 seconds).
It also stops when the player cannot report a position (only mpv does), because
an early quit would be indistinguishable from an ending. An episode only counts
as finished when the player reports both a position and a duration; a position
without a duration never does, so the run stops there even if the episode played to its end. It does nothing for a
movie, and does not read `auto_next`, which only controls the attached countdown.
It needs a playlist session, which exists only when the play resolves a season and an episode list. When the primary lists
seasons but not a season's episodes, a fallback provider's episode list is used
instead, and the session moves to that fallback provider and its season list, so autoplay carries on through its episodes and into its following
seasons, unless that fallback's list is itself marked possibly short, in which case it stops at the end of that list as described below. Moving into the next season asks only the provider the session
holds, with no fallback: if it cannot list that season, or marks its list as possibly short and that list does not start at episode 1, autoplay stops with an error rather than skip the missing episodes. A possibly short list that does start at episode 1 is
played as measured with a warning that it may be short, and playback ends cleanly after its last measured episode, or before the first gap in its episode numbers if it has one, with a warning that the season's list may be incomplete, rather than skipping the gap or moving on to the next season (even when later seasons exist). At that point the post-episode menu is not shown and no Next episode is offered. An EZTV list that is short only because EZTV does not carry some episodes (see `eztv` under "Content sources") is the exception: it is complete for what EZTV holds, so it is played past its gaps and on into the next season, with a warning naming the missing episodes, and Previous can step back into it. The same holds for the season list of the provider the session holds: when that list is marked possibly short, playback ends cleanly after a season's last episode, with a warning that the season list may be incomplete, if the next listed season's number does not directly follow it or if it is the last season listed, rather than skipping the gap or reporting the end of the series. When the primary cannot list seasons at
all, when it lists a season you ask for only partially and the chain resolves a stream by number, or when no episode list
can be found but a stream still resolves, lobster plays that single stream with no playlist
session, so there is no autoplay: that play is the one episode you asked for, and
so is a detached play with `--autoplay=false` (nothing can answer the
post-episode menu there).

`--download` is not supported by `play` — batch downloading is a prompt-driven
path. Use the interactive CLI for that.

### Exit codes

Errors are JSON on stdout too, so parse unconditionally:

```json
{"schema": 1, "error": {"code": "no_results", "message": "nothing matched \"the matirx\""}}
```

The exit code is what to branch on:

| Exit | Meaning |
|------|---------|
| **0** | Success |
| **1** | You called it wrong — bad ref, missing `--season`/`--episode`, unknown flag, invalid config value, `--download`. Also internal failures like an unwritable cache dir |
| **2** | Nothing matched. A typo, or a season/episode number the show doesn't have |
| **3** | Every provider failed. The title is fine, the sources aren't — run `./lobster doctor` |
| **4** | The configured player isn't installed or isn't on PATH, or the background process couldn't be started |

One exception to exit 3: from `play --detach` it means the background process
started and then died within a second. That isn't a provider outage report, and
`doctor` won't explain it — the error message names the log file that will.

Check `schema`. If it isn't `1`, the output shape has changed and your script
should say so rather than guess.

## Configuration

Config file: `~/.config/lobster/config.toml`

```toml
# Default player (mpv, vlc, iina, celluloid)
player = "mpv"

# Content source (default: "auto")
#
# "auto" means "no preference", and lets lobster pick per content type: a
# movie is played from YTS where YTS carries it, and a series always goes to
# a scraping source, because YTS has no TV catalogue at all. Series and
# anything YTS does not carry fall back to flixhq.ws, the general-purpose
# source "auto" maps to.
#
# Any other value is an explicit choice and is used for every title of either
# type — lobster never overrides it. Same for `--base` on the command line.
# Set it, and leave torrent_fallback false, if you would rather never join a
# torrent swarm:
#   base = "flixhq.ws"
# Available: auto, flixhq.ws, tbcpl, 1shows.org, animeonsen, animeheaven,
# vidrock, yts, nyaa, eztv, 1337x (the last four are BitTorrent — see "Content sources")
# Retired (replaced with "flixhq.ws" — "auto" under torrent_fallback — with a
# warning here; an error as --base; neither when api_url is set): soap2day,
# moviebox, vidnest, flixhq.to, kimcartoon, allanime, anipub, vaplayer.
# See "Content sources" below for what each one covers.
base = "auto"

# Preferred streaming server (Vidcloud, UpCloud)
provider = "Vidcloud"

# Subtitle language
subs_language = "english"

# External subtitle sources, used when the stream itself carries no track (or
# none in subs_language). SubDL ships with a key; OpenSubtitles needs your own,
# free from an opensubtitles.com account. They are searched in that order and
# the results are merged, so setting both is strictly better than one — the
# catalogues do not overlap, and a current-season title missing from one is
# often complete in the other.
# subdl_api_key = "..."
# opensubtitles_api_key = "..."

# Your own themoviedb.org API key (v3 key or v4 token). With it
# `lobster trending` and `lobster recent` list titles from the TMDB API and
# print TMDB's attribution line; without it, or when TMDB refuses the key, rate
# limits or fails, they list the content source's titles and say so in one
# line. The LOBSTER_TMDB_KEY environment variable overrides this.
# tmdb_api_key = "..."

# Optional opensubtitles.com account, which only affects how many subtitle
# files you may download per day: the API key alone allows 5, the key plus
# these allows 20. Twelve episodes is more than 5, and running out looks like
# an HTTP 403 rather than a quota message, which is the only reason this is
# worth a password sitting in a config file. Leave both unset to stay on the
# 5/day tier — that is the default, and a login that fails falls back to it
# rather than breaking subtitles.
# opensubtitles_username = "..."
# opensubtitles_password = "..."
audio_language = "english"   # preferred audio track on multi-dub releases

# Video quality (360, 480, 720, 1080)
quality = "1080"

# Save watch history
history = true

# Auto-play next episode with countdown (true = countdown, false = menu only)
auto_next = true

# Download directory
download_dir = "~/Videos/lobster"

# Where a streaming torrent's pieces are written while it plays. This is not
# the same thing as download_dir: download_dir is a library of finished files
# you keep, while this holds a partial payload that is deleted when playback
# ends. Unset — the default — means ~/Videos/.lobster/torrent-<random>. See
# "Where torrent data lands".
# torrent_dir = "/mnt/scratch/lobster"

# Fall back to torrents (EZTV for series, Nyaa for anime, YTS for films, 1337x
# for either) when every streaming provider fails.
#
# This is NOT the swarm opt-in, and leaving it false does not keep you out of
# a swarm: the default `base = "auto"` already plays movies from YTS, so a
# default install joins one for films. To never join a swarm, choose an
# explicit non-torrent source instead — `base = "flixhq.ws"` — and leave this
# false. `yts`, `nyaa`, `eztv` and `1337x` are swarms even with this false.
#
# What this setting controls is the other direction: letting a *failed* stream
# resolution end up on a torrent — for a series, for a film YTS does not
# carry, and under a base you chose explicitly. Off by default because a swarm
# reached by choosing "auto" is documented, while one reached because a
# scraper broke is not. `--base yts`, `--base eztv`, `--base nyaa` and `--base 1337x`
# always work without this.
#
# Torrent sources can be downloaded as well as played: lobster serves the
# torrent over loopback and --download fetches from there. Note that
# downloading this way still joins the swarm, so your IP is visible to its
# peers for the whole download.
#
# Two paths refuse a torrent outright. The TUI's download queue is one (it
# also passes over MPEG-DASH and de-obfuscated HLS sources for the next
# one; `-d` handles both). The other is --json: a magnet is not a URL a
# JSON consumer can open, and the loopback URL would die with the process
# that printed it, so the run fails with "resolved to a torrent, which --json
# cannot express as a playable URL".
# Only session playback (a series, or an episode picked in the TUI) tries an
# HTTP source first and fails only when none can serve the title. A single
# title resolved directly, such as `--base yts` with `play --ref --json`,
# refuses the magnet without trying another source. Under `base = "auto"` a
# film is not routed to YTS when --json is set.
# Either way the `play --json` error keeps code providers_failed (exit 3), its
# message is the refusal text, and it carries "torrent_refused": true, plus
# error.providers when streaming sources were tried first.
# Play it without --json, or fetch it first with the interactive CLI, since
# `play` has no --download. The message names the source that fits the title:
# `lobster --base yts "title" --download <dir>` for a film; for an episode,
# `--base eztv` the same way, then pick the season and episode at its prompts,
# or `--base nyaa` for anime, where a sequel is its own "Title Season N" entry.
torrent_fallback = false
```

### Content sources

`base` (and `--base`) names the *primary* source: the one searched first, the
one asked to enumerate a series' seasons and episodes, and the starting point
for stream resolution. It does not pin the stream — every playback path still
falls back to the rest of the chain when the primary cannot serve a title, so
for **playback** naming a source that does not carry something is not fatal,
just slower.

`lobster episodes` is not covered by that. When the primary cannot enumerate a
ref's seasons it re-searches the chain by title, but a fallback's result is
only accepted if its title matches the ref's after normalisation and its
release year, when both are known, is within one year of the ref's. A show the
two spell differently — `Marvel's Agents of S.H.I.E.L.D.` in the ref against
`Agents of S.H.I.E.L.D.` on the fallback — is rejected. With no fallback
admitted, `episodes` exits 3 with `providers_failed` when the primary returned
an error, and the message names that error (`unknown id`, say). It exits 2
with `no_results` and `no seasons found` only when the primary returned no
error and an empty season list. A same-titled remake from another year is rejected the
same way. Playback's fallback applies the same title and year check, so it does
not play such a result either. Both accept a Nyaa season entry whatever its
year when the ref's title names that season: `One Punch Man 2nd Season` accepts
Nyaa's `One Punch Man` season 2. Playback also accepts it for a plain
`One Punch Man` ref played with `--season 2`; `episodes` does not, because its
re-search carries no season. If `episodes` says a ref has no seasons, run
`lobster find --base tbcpl` for the title and pass the new TBCPL ref to
`episodes`; the old ref's ID belongs to the source that found it, and TBCPL
cannot use it.

This table is about **scope** — what a source covers and what it structurally
cannot do. It says nothing about whether a site is up today; that changes week
to week, and `lobster doctor` is the live answer ("Check which providers work,
and where the others break"). Run it before concluding a source is broken.

| `base` | Covers | Worth knowing |
| --- | --- | --- |
| `auto` (default) | Films and series | Automatic routing: you name no source, so lobster picks one per content type. `flixhq.ws` is the general source `auto` maps to, and the primary every `auto` run searches with. A film is then looked up on YTS by title and year and played from there when both agree. A series is not — YTS is never even queried for one, because it has no TV catalogue — so it stays on `flixhq.ws`, and if `flixhq.ws` cannot enumerate its seasons, lobster asks you for the season and episode (only the one you did not already give; season 0 with an episode is a Specials request and is not asked about) and then plays from the chain, which re-searches every source by title; `flixhq.ws` has no stream resolver of its own, so it takes part in that chain itself when it is the primary. With `--json` or without a terminal on stdin there is nobody to ask, so it stops with a hint to run without `--json` in a terminal, or to use `lobster play --ref <ref> --season N --episode M`. Films YTS has no match for stay on `flixhq.ws` too. The YTS lookup covers ordinary playback only: `--download` and `--json` runs stay on `flixhq.ws`, the first so a download you did not ask to make over BitTorrent does not silently join a swarm, the second because a magnet is not a URL a JSON consumer can open. Asking for it outright still works — `--base yts --download <dir>` downloads from YTS perfectly well. An explicit `base`, `--base`, or an `api_url` overrides all of this. |
| `flixhq.ws` | Films and series | Scraper-based. The general source `auto` maps to. Checks its domain at startup and tries known alternates (plus any `domain_overrides`) when it is unreachable. Not to be confused with `flixhq.to`, a different and now retired provider. |
| `tbcpl`, `1shows.org` | Films and series | The same provider against the same site: `tbcpl` resolves to `https://www.1shows.org`, `1shows.org` to `https://1shows.org`. Honours `audio_language` for multi-dub releases. |
| `animeonsen` | Anime | Public API, no key and no DRM, and the only anime source in the automatic fallback chain, except that `torrent_fallback` adds Nyaa after it. Two things to know before naming it. It **carries no subtitles** — the stream is Japanese audio and the source has no text track at all, so you need `subdl_api_key` or `opensubtitles_api_key` set for anything to appear. And it has **one 720p rendition**, so `quality` has nothing to choose: a run under it reports 720 whatever you asked for, rather than claiming a height the stream does not have. Its episode counts are measured by probing the CDN (the catalogue endpoints need a key lobster does not ship), so a series with a gap in its numbering lists short rather than long. |
| `animeheaven` | Anime | Scraper over plain HTTP pages, no key. Used only when you name it, with `--base animeheaven` or `base = "animeheaven"` in the config: it is not in the automatic fallback chain. Every show is one season, and each episode resolves to the first `https` source on the site's gate page (a direct mp4 when probed), sent with no Referer. It carries no subtitles, no trending list and no recent list, and the site gives no quality choice, so `quality` has nothing to pick from. |
| `vidrock` | Films and series | Unofficial third-party API at `vidrock.to`, looked up by TMDB id (titles are searched on TMDB, so a title TMDB does not know is not found). It lists several servers per title, most of them empty; lobster decrypts each URL with the same static AES-256-GCM key the site's own page uses (the constant `vidrockKeyHex` in `internal/provider/vidrock.go`, copied from the site's public JavaScript bundle), probes the playlist of every server except Nova at once (sending `Referer: https://vidrock.to/` and `Origin: https://vidrock.to`), ranks the ones that answer (your `audio_language` first, then the best resolution at or under `quality`, then HLS), and plays the top one. Under a numeric `quality` it plays the rendition's own URL only when the playlist advertises a taller rendition than the one it picks (the best at or under the cap); it checks that rendition first and skips one that does not answer with an HLS playlist, such as an HTML page. When the best rendition under the cap is already the tallest, when none under the cap answers, or when the chosen rendition takes its audio from a separate `EXT-X-MEDIA` audio rendition, it plays the playlist itself so the sound is kept. A server listed as a direct file rather than HLS is dropped if it answers with a web page or error body (an HTML, text, JSON or XML content type, or a body starting with `<`, `{` or `[`) instead of video. The URLs lobster itself validates (the server URLs from the API, the playlist's variant URLs and every redirect) must be `https` and not `localhost`, a scoped IPv6 literal, or a literal private, loopback, link-local, carrier-grade NAT, multicast or unspecified IP (IPv4-mapped IPv6 included). Lobster's own requests also resolve each hostname itself and refuse to connect when it resolves to one of those addresses, on every redirect too; this dial-time check does not apply when an `HTTP_PROXY`/`HTTPS_PROXY` environment proxy carries the request, since the proxy then does the resolving. The segment and key URIs inside an accepted playlist are fetched by mpv during playback and are not checked. The chosen stream carries the same Referer and Origin, and lobster passes both to mpv, to iina and celluloid (as `--mpv-` options), to `-d` (ffmpeg) and to the download queue. The queue cannot join a separate `EXT-X-MEDIA` audio playlist, so it fails a download whose sound is only in one, with a message that says to play it or use `-d`. VLC has no option for an Origin header, so with `--player vlc` lobster prints a warning and plays without it. Lobster never picks the server named Nova (compared ignoring case and surrounding spaces), even when it answers: Nova wraps every HLS segment in a fake-PNG header that players cannot read directly, so it is dropped before probing and the best of the other servers that answer is played; when none answers, Vidrock reports no stream. Needs no login or token. Because the API is unofficial it can change or disappear without notice, and the key changes if the site rotates it; `lobster doctor` shows whether it works today. It cannot list seasons or episodes, so as the primary it relies on the fallback chain for `lobster episodes`. In the automatic fallback chain it is one of the HTTP sources, tried in the order the health store ranks them (recent successes and latency, so it moves up or down with how well it has been working); every torrent source is tried only after all HTTP sources fail. It is plain HTTP streaming, so it joins no swarm. |
| `yts` | Films only | No TV catalogue at all, so a series named under `--base yts` is played from the fallback chain instead — for playback, `--base yts` pins nothing for a series. `lobster episodes` under it can still fail outright, per the note above. Resolves to a **magnet**, so playback joins a BitTorrent swarm and your IP is visible to its peers; lobster serves it over loopback, so `--download` works too, but the swarm is joined either way. If no peer answers within 90 seconds the run gives up with "the swarm may be dead". |
| `eztv` | Series only | TV series torrents, keyed by IMDb id: a title is looked up on TMDB and its IMDb id read from there, so a show TMDB does not know is not found. Seasons and episodes are real (episode IDs are `<season>x<episode>`), and `--quality` and `-q best` pick among the releases on offer; when nothing is at or below the requested quality, the best available release is picked rather than failing. lobster pages through a show's whole release list, stopping at an empty or short page or once EZTV's reported total is reached, but never past 100 pages (10,000 releases) or 20 seconds. When a page fails or either limit cuts the walk short, the season and episode lists come back with what was found together with an incomplete-list error and are not treated as complete (`episodes` adds a `season_list_incomplete` or `episode_list_incomplete` warning), so a season or episode missing from them is not proof it does not exist. EZTV carries only part of many shows, so the same incomplete-list error is also returned when its fully fetched list skips seasons or episodes between 1 and the highest one it lists (a show whose only season is 9 reports seasons 1-8 as not on EZTV), and the error text names them. A season EZTV holds only as a season pack counts as carried in this check and is not reported missing, though it is still left out of the season list because a pack is not searched; a show with packs and no single-episode release lists no seasons and reports no gap. When a season has both a pack and single-episode releases, an episode missing from the latter is reported as having no standalone release rather than as not on EZTV, since the pack may hold it. The check counts from 1, so it is skipped when the highest listed number, or the season's own number, is above 1000 (a year, as date-numbered shows use). The same holds when EZTV is a fallback whose incomplete list was one of those consulted: a season absent from every list, with any of them incomplete, makes `episodes --season N` exit 3 (`providers_failed`) rather than 2, and `play` goes on to ask the fallback chain for it. An interactive run given `--season N` without `--episode` is asked for the episode before the chain is tried, and with `--json` or without a terminal on stdin it stops with the same hint as under `auto`. Resolves to a **magnet** like `yts`: playback joins a swarm and your IP is visible to its peers. Never reached automatically — a series stays on the scraping sources unless you name this base, or set `torrent_fallback`, which tries it only after every streaming source has failed. |
| `nyaa` | Anime only | Anime torrents from the English-translated category. Releases there can be dubbed and carry no usable subtitle track, so you may still need `subdl_api_key` or `opensubtitles_api_key`; playback continues without subtitles when none turn up. Nyaa has no notion of a series: the feed only exposes the **75 newest torrents per query**, so older episodes of a long-running show may be missing, and an entry opened later re-searches by the bare title, so a narrower query's older hits can drop out of its episode list, and a sequel season appears as its own entry ("Title Season N") rather than under the first. A name whose only number is a trailing year (`Show 2010`) is read as a release year, not episode 2010, and a name whose only numbers are a year span (`Show 1990-2010`) is read as a pack; both are skipped. One season per entry; `--quality` and `-q best` pick among the release groups' resolutions; when nothing is at or below the requested quality, the best available release is picked rather than failing. Resolves to a **magnet** like `yts`, with the same swarm and IP exposure, and is never reached automatically: name it, or set `torrent_fallback`, which tries it only after every streaming source, `animeonsen` included, has failed. |
| `1337x` | Films and series | Torrents scraped from 1337x's Movies and TV category searches, with the info hash read from each release's page and the magnet rebuilt from it with lobster's own trackers. Only releases whose name starts with the title you searched for are kept, and the title must be followed by a release year, a season or episode marker, or a quality or source tag (anything after a year is ignored), so a near-miss such as "Lost in Space" is not offered for "Lost". When comparing, accents and punctuation are ignored and `&` is read as "and", so "Law & Order" matches "Law and Order" but not "Law Order"; the end of the name and "Season N" are also accepted right after the title. When 1337x is reached as a fallback, the title searched for is the one the primary source gave, so a differently named release may not be found. A series search gives one entry for the query you typed, not one per title: type the title (and `S02E05` for an episode) as precisely as you can. A film search gives one entry per release year found in the release names when there is more than one. Seasons and episodes are read from the `SxxEyy` in release names, so a series only lists what the first three result pages of each category carry. For the episode or film asked for, the best-seeded release of each quality is offered, and `--quality` and `-q best` pick among them; when nothing is at or below the requested quality, the best available is used. Several mirrors are tried in turn (`1337x.to`, `1337xx.to`, `x1337x.eu`); a mirror that is down or answers with a challenge or block page is skipped. lobster does not solve challenges, so when every mirror challenges, the source fails. Resolves to a **magnet** like `yts`: playback joins a swarm and your IP is visible to its peers. Never reached automatically — only when you name this base, or under `torrent_fallback`, which races it with the other torrent sources, and only after every streaming source has failed. |

**Retired sources.** `soap2day`, `moviebox`, `vidnest`, `flixhq.to`,
`kimcartoon`, `allanime`, `anipub` and `vaplayer` were each verified dead
upstream (the first seven on 2026-11-07, `vaplayer` on 2026-11-13: its stream API
stopped returning stream URLs) with nothing lobster could fix, and are no longer wired in. Naming
one with `--base` is rejected with a message saying which source and why, so
an old script fails loudly instead of quietly searching somewhere else. One
left in the config file is replaced with `flixhq.ws` (`auto` when
`torrent_fallback` is on) with a one-line warning naming it, so no command (least of all `lobster doctor`, which lists what still
works) is locked out by a stale file; a ref stamped with one plays on the
configured source with a one-line warning, since `play` re-searches by title
anyway. When `api_url` is set, `base` is never read: a retired value in the config
file is left alone with no warning, `--base` accepts it, and the API provider is
used. The warning for a retired ref stamp still applies.

**Any other value lobster does not recognise is not an error.** Values are
matched by substring, so anything still containing a known name works —
`flixhq.ws.xx` is read as `flixhq.ws`. Anything else falls through to
`flixhq.ws`, the same source `auto` maps to: `--base sopa2day` searches
FlixHQWS, and `find` reports it under a `base_unknown` warning.

`api_url` is the one way to name a source that does not go through `base` at
all: when it is set it replaces `base` entirely, and the value of `base` is
ignored.

### Changing source loses your resume positions

Watch history is keyed on the provider's own ID, and IDs are not portable
between providers. Changing `base` — including the upgrade that made `auto`
the default, which moved the primary from `flixhq.ws` to `soap2day`, and the
retirement of `soap2day` that moved it on to `vaplayer`, and the
retirement of `vaplayer` that moved it on to `flixhq.ws` — means
in-progress titles are looked up under an ID that is not in your history:
they restart from zero, and finishing one adds a second row for the same
title rather than updating the first.

The old rows are not deleted — they stay in `history.tsv` and are still listed
by `lobster history` — but they are no longer reachable. `lobster history`
re-searches the *current* primary and plays the row whose ID matches the saved
one; under a different `base` no result carries that ID, so it drops you into
the picker for that title and playback starts from the beginning.

To keep existing positions on the source you were using before, pin it:

```toml
base = "flixhq.ws"
```

Resuming *across* sources needs the history file to identify a title by
something portable rather than by provider ID, which is a change of its own.

### Where torrent data lands

A streaming torrent writes its pieces to disk as they arrive, and a film can be
tens of gigabytes — a 4K remux commonly 15-50GB. By default they go to
`~/Videos/.lobster/torrent-<random>`, which is on the same volume as your home
directory. That is deliberate: `/tmp` is frequently a small partition or a
tmpfs sized from RAM, so a single large torrent there can fill the root
filesystem outright, and `/tmp` is also private to a snap-confined process, so
a path written there is not reachable from outside it. (It is the same reason
subtitle staging lives under `~/Videos/.lobster/`.)

Set `torrent_dir` to put the data somewhere else — another drive, say. Whatever
the location, each run gets its own `torrent-<random>` subdirectory inside it
and nothing else in that directory is touched.

The directory is removed when playback ends. The payload is not kept for a
later resume: lobster stores no torrent state, so nothing could resume it, and
a kept directory would instead grow by a film's worth of data per run with
nothing deleting it. A run killed outright — power cut, `kill -9` — cannot
clean up after itself, so a later run sweeps any `torrent-*` directory that has
not been written to for 24 hours.

### Torrent storage backend

The torrent library stores pieces through one of two file backends. The default
memory-maps them, which is faster but has a race: a file can be truncated while
another mapping of it is still live, and reading the truncated tail raises
`SIGBUS` — a signal, not a Go error, so lobster dies mid-playback with no
recoverable failure.

Lobster avoids this for you. When a playback command could open a magnet — the
default `base = "auto"` (which plays movies from YTS), any `base` naming YTS
(`yts`, `yts.mx`, …), or `torrent_fallback = true` — it restarts itself once at
startup with the safer backend selected:

Under `auto` the restart follows the route, so the cases that suppress the YTS
lookup suppress the restart too: `--json`, `--download`, and a configured
`api_url` (which overrides `base` entirely) all stay on the default backend,
because none of them can reach a magnet. `torrent_fallback = true` is
independent of all three — it puts YTS in the fallback chain whatever source
you named — so it always restarts.

```sh
TORRENT_STORAGE_DEFAULT_FILE_IO=classic
```

The library reads that variable in its own package initialisation, before any
lobster code runs, so it can only be chosen before the process starts; that is
why lobster restarts rather than setting it in place. The restart replaces the
process (same pid, terminal and exit status) and happens before any search or
output, so it is not observable in normal use.

Two things worth knowing:

- **Setting it yourself is respected**, including `mmap`. If you would rather
  have the throughput and accept the race, set it and lobster leaves it alone.
- **On Windows there is no way to restart in place**, so lobster prints a
  warning instead. Set the variable in your environment before launching to get
  the safe backend there.
- **Commands that cannot play do not restart.** `version`, `find`, `episodes`,
  `doctor` and `channels` never reach playback, so they neither restart nor
  print the Windows warning.
- **A ref can name a torrent source too late.** `play --ref` adopts the base
  the ref was found under, and that happens after the backend has been chosen,
  so a ref minted under `--base yts` played from a config with an explicit
  non-torrent base streams on whichever backend that run was given. Restarting
  at that point would replay the command, so lobster prints the same warning
  instead. Pass `--base yts` explicitly, or set the variable, to get the safe
  backend for those runs.

Set it to anything other than `classic` or `mmap` and the library panics during
startup, before lobster can report it — the message will be a bare Go panic
naming the value you typed.

### TBCPL catalog feed

Lobster can pull site metadata from [tbcpl.lol](https://tbcpl.lol), a directory of streaming sites, to keep mirror domains fresh, add a best-effort fallback embed provider, and feed additional live-TV/sports channels. Lobster reads the global list from tbcpl.lol and caches it for 12 hours; a region list is never cached. Fetching one list takes at most 8 seconds. With `tbcpl_region` set, the region list is fetched after the global one in its own 8-second window, so a refresh can take up to 16 seconds. `channels` and a live `play --ref` also cap it at their 15-second load budget, which the refresh shares with loading the playlists. A response counts as a list only if it is an HTTP 200, is not an HTML page, is at most 1 MiB, parses as JSON and names at least one site; anything else is a failed refresh and is never cached. The cache, the built-in fallback and the warnings described next apply to the global list only. If its refresh fails, a cached list up to 30 days old is used. An older cache is set aside for the snapshot built into lobster, with one warning on stderr: `TBCPL list is N days old; refresh failed: …`. A cached list that names no sites is set aside the same way whatever its age, with `TBCPL cache names no sites; refresh failed: …` on stderr. When the refresh itself returns a list that names no sites and there is no readable cache, the built-in list is used with `TBCPL refresh failed: …; no cached list, using the built-in list`; any other failed refresh with no cache falls back to the built-in list without a warning. If a refreshed list cannot be moved into the cache file after three tries (for example while another lobster process holds the file open on Windows), the list is still used for this run, the old cache is kept, and stderr gets `TBCPL cache could not be updated: …` once; that warning is stderr only and is not reported as `tbcpl_list_outdated`. A new cache file is created with mode 0600 (your umask is not consulted to widen it; the file holds only the downloaded public list), and a refresh keeps the permissions of the regular cache file it replaces, adding read and write for its owner if they were missing. If the cache path is a symlink, the refresh replaces the link with a new 0600 file and leaves the link's target and its permissions alone. When the refresh of a region list fails, the global list is used on its own: no cached region list, no warning and no `tbcpl_list_outdated`. `lobster channels` reports each warned fallback to the built-in list as a `tbcpl_list_outdated` entry, with `cache_age_days` and a message naming the refresh error, in a top-level `warnings` array (inside `error` when the command fails); a live `play --ref` that fails with `not_configured` or `no_results` carries it inside `error` too, and so does a live `play --ref --detach`: inside `error` when the background process dies at once (exit 3 or 4, or `not_configured` at exit 1 when it finds no live source itself), top-level on its `started` or `pending` result. With `--detach` the entry reflects the list as the command you ran read it; the background process reads the list again, and a warning from that read goes only to the log file. An error returned because the background process exited at once gives that file's path in `error.log`.

Only `http://` and `https://` playlist URLs with a host and no user name are taken from the catalog's live-TV entries; an entry naming a local file or any other scheme is ignored. A catalog playlist is fetched only from a public address: one whose host, or any redirect's host, resolves to an address in any of these ranges is refused (an IPv4-mapped IPv6 address `::ffff:a.b.c.d` is checked as the IPv4 address it carries), and so is a malformed IPv4 address such as `0177.0.0.1` or `127.1`. Behind an `HTTP_PROXY`/`HTTPS_PROXY` the host is checked with your own DNS before the request goes to the proxy, but the proxy resolves it again itself, so the check there is only as good as the proxy's DNS agreeing with yours. Every source `[live_tv]` turns on skips this check, and so does every redirect it follows: your `playlists`, the `[live_tv.xtream]` URL, and the built-in iptv-org playlist and 1ball.pk feed, which are on by default (`iptv_org` and `oneball`) whether or not you list their URLs, so any of these can reach a local-network address. Only `playlists` entries are ever read from disk.

| Range | What it is |
|-------|------------|
| `0.0.0.0/8` | "This network", including the unspecified `0.0.0.0` |
| `10.0.0.0/8` | Private |
| `100.64.0.0/10` | Carrier-grade NAT |
| `127.0.0.0/8` | Loopback |
| `169.254.0.0/16` | Link-local, including cloud metadata `169.254.169.254` |
| `172.16.0.0/12` | Private |
| `192.0.0.0/24` | IETF protocol assignments, including the globally reachable anycast `192.0.0.9` and `192.0.0.10`, which serve no playlists |
| `192.0.2.0/24` | Documentation (TEST-NET-1) |
| `192.88.99.0/24` | Deprecated 6to4 relay anycast |
| `192.168.0.0/16` | Private |
| `198.18.0.0/15` | Benchmarking |
| `198.51.100.0/24` | Documentation (TEST-NET-2) |
| `203.0.113.0/24` | Documentation (TEST-NET-3) |
| `224.0.0.0/4` | Multicast |
| `240.0.0.0/4` | Reserved, including the broadcast address `255.255.255.255` |
| `::/128` | Unspecified |
| `::1/128` | Loopback |
| `::/96` | Deprecated IPv4-compatible addresses (`::a.b.c.d`) |
| `::ffff:0:0:0/96` | IPv4-translated addresses (`::ffff:0:a.b.c.d`) |
| `64:ff9b::/96` | NAT64 well-known prefix: refused only when the IPv4 address in its last 32 bits is in this table |
| `64:ff9b:1::/48` | Local-use NAT64 |
| `100::/64` | Discard-only |
| `100:0:0:1::/64` | Dummy IPv6 prefix |
| `2001:2::/48` | Benchmarking |
| `2001:10::/28` | Deprecated ORCHID |
| `2001:db8::/32` | Documentation |
| `2002::/16` | 6to4: refused only when the IPv4 address in bits 16 to 47 is in this table |
| `3fff::/20` | Documentation |
| `5f00::/16` | Segment Routing (SRv6) SIDs |
| `fc00::/7` | Unique local |
| `fe80::/10` | Link-local |
| `fec0::/10` | Deprecated site-local |
| `ff00::/8` | Multicast |

```toml
# Participate in the TBCPL catalog feed (default: true)
tbcpl_feed = true

# Country overlay to add on top of the global list (default: "", global only)
# Valid values: BRAZIL, EGYPT, FINLAND, FRANCE, GERMANY, INDIA, ITALY, JAPAN,
# KURDISTAN, NETHERLANDS, POLAND, PORTUGAL, RUSSIA, SOUTHKOREA, SPAIN
tbcpl_region = ""

# Let sites not flagged "trusted" also participate in the generic-embed
# fallback race and live-TV feed (default: false)
tbcpl_include_untrusted = false
```

- `tbcpl_feed` — master switch for the feature. When `false`, lobster skips fetching the catalog entirely and none of the TBCPL-derived behavior (mirror refresh, fallback embeds, live-TV feed) is active.
- `tbcpl_region` — set to one of the values above to overlay that country's sites on top of the global list. Leave blank for the global list only. A value that is not 1 to 32 capital letters A-Z is ignored with a warning, and the global list is used. A site the region list marks disabled (`enabled` false or left out) is turned off in the merged list, and a region entry cannot turn on a site the global list marks disabled; entries of the global list are otherwise kept as the global list has them. That match ignores the scheme, the case of the host, the scheme's default port (80 for http, 443 for https), trailing slashes and the fragment; a different host, port, path, query or user name and password is a different site.
- `tbcpl_include_untrusted` — by default only sites TBCPL flags as "trusted" participate in the generic TMDB-id embed fallback and the live-TV/IPTV feed. Set to `true` to widen that pool to all listed sites (lower confidence, more coverage).

### TMDB key for title search

`tbcpl`, `vidrock`, `eztv` and the TBCPL embed fallback look titles up on TMDB. Without a key they use the keyless `www.themoviedb.org` search, which TMDB now answers with HTTP 403, so their search fails. Set your own key (a v3 API key or a v4 read access token, free from a themoviedb.org account) in the `LOBSTER_TMDB_KEY` environment variable. Title search does not read `tmdb_api_key` from `config.toml`; that setting feeds the `trending` and `recent` lists and the release-year lookup for a catalogue title before it plays, resumes or downloads.

- With the key set, search uses `api.themoviedb.org/3/search/multi`, and `eztv` reads IMDb ids from `/tv/{id}/external_ids` instead of the TMDB show page. A v4 token (it starts with `eyJ`) is sent as a `Bearer` header, a v3 key as the `api_key` parameter.
- A refused key (HTTP 401 or 403) fails the search with `TMDB API rejected the key in LOBSTER_TMDB_KEY`, and HTTP 429 with a rate-limit error. Lobster does not fall back to the keyless search when a key is set, so a bad key shows up instead of being masked. When no show resolved to an IMDb id and at least one IMDb id lookup failed, `eztv` fails the search with those lookups' errors (any error, not only these two) rather than reporting no results; shows that did resolve are returned and the failed lookups dropped.
- The key is sent only to `api.themoviedb.org`; redirects from it are not followed, and error messages never include the key or the request URL.

## All Flags

```
-c, --continue[=false]      Resume from watch history (on by default)
-a, --audio-language <lang> Preferred audio track language (default: english)
-d, --download <path>       Download to path instead of streaming
-j, --json                  Output stream metadata as JSON
-l, --language <lang>       Subtitle language (default: english)
-n, --no-subs               Disable subtitles
-p, --provider <name>       Server: Vidcloud | UpCloud
-q, --quality <quality>     Video quality: 360 | 480 | 720 | 1080 | best
    --player <player>       Player: mpv | vlc | iina | celluloid
-x, --debug                 Debug logging to stderr
    --base <source>         Content source (default: auto — YTS for movies,
                            a scraping source for series). An explicit value
                            is used for both types; nyaa (anime), eztv
                            (series) and 1337x are torrent sources only ever used by
                            name or under torrent_fallback. See "Content
                            sources" above for what each value covers.
```

## Troubleshooting

**fzf not found**: Install fzf (`brew install fzf` / `apt install fzf`)

**No servers found**: The content may be unavailable. Try a different title or use `-p UpCloud` to switch servers.

**Subtitles not showing**: Check your player supports VTT subtitles. mpv handles this natively.

**Quality not changing**: Run with `-x` to see debug output. The `-q` flag selects the closest available HLS variant — if only one quality is offered by the server, that's what you get. When you asked for a specific height with `-q` or the config file and the stream is lower or reports none, lobster says so on stderr (see [Quality Selection](#quality-selection)).

**libncursesw warnings with mpv**: Harmless library version mismatch. Does not affect playback.
