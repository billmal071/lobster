// Package config handles TOML-based configuration loading and validation.
// Unlike the original shell script which executed config as shell code,
// TOML is parsed as data only — no code execution is possible.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
)

// BaseAuto is the Base value meaning "let lobster choose the source".
//
// It is the default because no single source serves both content types:
// YTS carries films only and has no TV catalogue, while the scraping source
// "auto" maps to (cmd/provider.go) carries both. Naming the absence of a
// choice lets the per-type routing apply (films to YTS where it has them,
// series to the scraper) without ever second-guessing a base the user did
// pick.
const BaseAuto = "auto"

// BaseFlixHQWS names the streaming source a retired base is downgraded to
// when torrent_fallback is off (Load). "auto" would route every movie to YTS
// (cmd/typeroute.go), a swarm the file never opted into.
const BaseFlixHQWS = "flixhq.ws"

// Config holds all application configuration.
type Config struct {
	// Base names the content source. The default is the sentinel "auto",
	// which means "no preference": lobster maps it to a live general-purpose
	// source and is free to pick a different one per content type (see
	// cmd/typeroute.go). Any other value is an explicit choice and is used
	// verbatim for every title, whatever its type. A non-empty APIURL is an
	// explicit choice too, and overrides this field entirely (newProvider,
	// cmd/provider.go).
	Base                   string              `toml:"base"`
	APIURL                 string              `toml:"api_url"`
	Player                 string              `toml:"player"`
	Provider               string              `toml:"provider"`
	SubsLanguage           string              `toml:"subs_language"`
	AudioLanguage          string              `toml:"audio_language"`
	Quality                string              `toml:"quality"`
	QualitySet             bool                `toml:"-"`
	History                bool                `toml:"history"`
	AutoNext               bool                `toml:"auto_next"`
	DownloadDir            string              `toml:"download_dir"`
	OSAPIKey               string              `toml:"opensubtitles_api_key"`
	SubDLAPIKey            string              `toml:"subdl_api_key"`
	Debug                  bool                `toml:"debug"`
	MaxConcurrentDownloads int                 `toml:"max_concurrent_downloads"`
	StallTimeout           int                 `toml:"stall_timeout"`    // seconds before a stalled download is recovered
	MaxRetries             int                 `toml:"max_retries"`      // retry count for segment/file downloads
	DomainOverrides        map[string][]string `toml:"domain_overrides"` // provider name -> fallback domains
	AnimeDub               bool                `toml:"anime_dub"`
	TBCPLFeed              bool                `toml:"tbcpl_feed"`
	TBCPLRegion            string              `toml:"tbcpl_region"`
	TBCPLIncludeUntrusted  bool                `toml:"tbcpl_include_untrusted"`
	// AllowAdultAnime lifted AllAnime's adult filter on search. Inert since
	// AllAnime's retirement (retiredBases); kept so existing config files parse.
	AllowAdultAnime bool `toml:"allow_adult_anime"`
	// TorrentFallback lets the resolver fall back to the torrent sources (YTS,
	// EZTV, Nyaa, 1337x) when the streaming providers fail. Off by default and
	// deliberately so: they resolve to a magnet, so falling back to one joins a BitTorrent swarm and exposes the
	// user's IP to its peers. That is worth doing on request, not silently
	// because a scraper broke.
	//
	// It is not the swarm opt-in, and must not be read as one: the default
	// Base of "auto" already routes every movie to YTS (cmd/typeroute.go), so
	// a default install swarms for films whatever this is set to. Naming a
	// source is what stops the *route* reaching YTS — an explicit non-YTS
	// Base, or an APIURL, which overrides Base entirely — but it is not on its
	// own an opt-out either: fallbackProviders appends YTS whenever this is
	// true, regardless of Base or APIURL (cmd/fallback.go). Staying out of a
	// swarm takes both — a named source and this left false.
	TorrentFallback bool `toml:"torrent_fallback"`
	// TorrentDir is where a torrent's pieces are written while it streams.
	// Empty — the default — means lobster chooses (see
	// internal/torrentstream.newDataDir).
	TorrentDir string       `toml:"torrent_dir"`
	LiveTV     LiveTVConfig `toml:"live_tv"`
	// OSUsername and OSPassword are an optional opensubtitles.com account,
	// used alongside OSAPIKey.
	//
	// They exist for one reason: OpenSubtitles meters *downloads* by whether
	// the request carries a user token. An API key on its own gets 5
	// downloads per 24h; the same key plus a logged-in free account gets 20.
	// Five is less than half a season, and hitting the wall surfaces as a
	// bare HTTP 403 that is indistinguishable from having no key at all.
	//
	// Both empty is the default and means "stay anonymous" — the 5/day tier,
	// which is what lobster has always used. Setting only one of the two is
	// the same thing: a login needs both, so a half-filled pair is treated as
	// absent rather than as a misconfiguration to complain about. A login
	// that is refused also degrades to anonymous rather than failing the
	// download (internal/subtitle.OpenSubtitlesClient.bearerToken).
	//
	// This is a password in a plaintext config file, which is a real cost for
	// 15 extra downloads a day; it is opt-in and absent by default so that
	// cost is only paid by someone who chose it. (live_tv.xtream already
	// stores account credentials the same way.)
	OSUsername string `toml:"opensubtitles_username"`
	OSPassword string `toml:"opensubtitles_password"`
	TMDBAPIKey string `toml:"tmdb_api_key"`
}

func (c Config) String() string   { return "lobster config (fields not printed)" }
func (c Config) GoString() string { return c.String() }

// XtreamConfig holds optional Xtream-codes credentials for a paid IPTV sub.
type XtreamConfig struct {
	// Server is host:port, optionally with a scheme. A bare IPv6 address
	// must be bracketed when it is written with a port ("[::1]:8080"); see
	// bracketIPv6Authority for the shapes Sources can bracket on the user's
	// behalf and the one shape it refuses to guess at.
	Server   string `toml:"server"`
	Username string `toml:"username"`
	Password string `toml:"password"`
}

// LiveTVConfig configures the Live TV tab's playlist sources.
type LiveTVConfig struct {
	IPTVOrg   bool         `toml:"iptv_org"`  // include the built-in iptv-org playlist (default true)
	OneBall   bool         `toml:"oneball"`   // include 1ball.pk live sports (default true)
	Playlists []string     `toml:"playlists"` // extra M3U URLs or local file paths
	Xtream    XtreamConfig `toml:"xtream"`    // optional Xtream-codes subscription
}

const iptvOrgPlaylist = "https://iptv-org.github.io/iptv/index.category.m3u"
const oneBallMatchesURL = "https://1ball.pk/api/matches"

// Sources returns the resolved playlist URLs/paths in priority order:
// iptv-org, 1ball.pk, custom playlists, then a templated Xtream URL, omitting
// either built-in feed when its corresponding setting is disabled.
func (c LiveTVConfig) Sources() []string {
	var s []string
	if c.IPTVOrg {
		s = append(s, iptvOrgPlaylist)
	}
	if c.OneBall {
		s = append(s, oneBallMatchesURL)
	}
	for _, pl := range c.Playlists {
		s = append(s, expandTilde(pl))
	}
	if c.Xtream.Server != "" {
		server := c.Xtream.Server
		if !strings.HasPrefix(server, "http://") && !strings.HasPrefix(server, "https://") {
			// The authority is ours to assemble into a URL here, so it is
			// ours to get right. A scheme the user wrote themselves is
			// their URL and is left alone.
			server = "http://" + bracketIPv6Authority(server)
		}
		s = append(s, fmt.Sprintf(
			"%s/get.php?username=%s&password=%s&type=m3u_plus&output=m3u8",
			server,
			url.QueryEscape(c.Xtream.Username),
			url.QueryEscape(c.Xtream.Password),
		))
	}
	return s
}

// bracketIPv6Authority brackets a bare IPv6 address so "host:port" becomes a
// legal URL authority.
//
// [live_tv.xtream].server is documented host:port and Sources prepends a
// scheme to it, so "2001:db8::1" there becomes the URL "http://2001:db8::1/…".
// Go 1.26 made url.Parse reject an unbracketed IPv6 authority (GODEBUG
// urlstrictcolons), and the lenient parse it replaced was not quietly working:
// it split on the *last* colon, so that URL came out as host "2001:db8:" with
// port 1 and dialled nothing that exists. RFC 3986 requires the brackets;
// adding them fixes the parse and the dial together.
//
// Four authority shapes have to be told apart, and net.SplitHostPort and
// net.ParseIP do it — a colon count cannot:
//
//   - already bracketed ("[::1]", "[::1]:8080") — returned untouched, and no
//     special case is needed for it: SplitHostPort accepts "[::1]:8080", and
//     for "[::1]" neither the whole string nor the text before its last colon
//     is an address ParseIP will accept, so it falls through. Bracketing twice
//     would produce "[[::1]]", so the tests pin this.
//   - host:port with a single colon ("tv.example.com:8080", "1.2.3.4:8080") —
//     SplitHostPort accepts it and the host cannot be an IPv6 literal, which
//     needs at least two colons. Untouched.
//   - a bare IPv6 address, with or without a port, where only one reading is
//     possible ("2001:db8::1", "2001:db8:1:2:3:4:5:6:8080") — bracketed.
//   - genuinely ambiguous ("::1:8080", which is both a valid address on its
//     own and a valid address plus port) — returned untouched so url.Parse
//     rejects it. Either guess would dial a host the user did not write; a
//     source that fails with the host named in the error is the honest
//     outcome, and "[::1]:8080" is the one-character fix.
//
// Anything else (a hostname with a stray colon, say) is returned untouched and
// fails at url.Parse exactly as it did before.
func bracketIPv6Authority(authority string) string {
	if _, _, err := net.SplitHostPort(authority); err == nil {
		return authority
	}
	whole := net.ParseIP(authority) != nil
	var host, port string
	var hostPort bool
	if i := strings.LastIndexByte(authority, ':'); i >= 0 {
		host, port = authority[:i], authority[i+1:]
		hostPort = net.ParseIP(host) != nil && validPort(port)
	}
	switch {
	case whole && hostPort:
		return authority // ambiguous — see above
	case whole:
		return "[" + authority + "]"
	case hostPort:
		return "[" + host + "]:" + port
	default:
		return authority
	}
}

// validPort reports whether s is a decimal TCP port. url.Parse itself only
// checks that the characters are digits, but accepting "99999" here would mean
// bracketing an address on the strength of a port that cannot exist.
func validPort(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n <= 65535
}

// Default returns the default configuration.
func Default() *Config {
	return &Config{
		Base:                   BaseAuto,
		Player:                 "mpv",
		Provider:               "Default",
		SubsLanguage:           "english",
		AudioLanguage:          "english",
		Quality:                "1080",
		History:                true,
		AutoNext:               true,
		DownloadDir:            "~/Videos/lobster",
		Debug:                  false,
		MaxConcurrentDownloads: 2,
		StallTimeout:           60,
		MaxRetries:             3,
		SubDLAPIKey:            "KCCm2v2q5ZObZOPQgQX8jpQ3-07IEY2c",
		TBCPLFeed:              true,
		LiveTV:                 LiveTVConfig{IPTVOrg: true, OneBall: true},
	}
}

// configDir is defined in paths_unix.go / paths_windows.go.

// ConfigPath returns the path to the config file.
func ConfigPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.toml"), nil
}

// Load reads the config file and merges with defaults.
// If the config file doesn't exist, defaults are returned.
func Load() (*Config, error) {
	cfg, err := loadFile()
	if err != nil {
		return nil, err
	}
	if k := TMDBKeyFromEnv(); k != "" {
		cfg.TMDBAPIKey = k
	}
	cfg.TMDBAPIKey = strings.TrimSpace(cfg.TMDBAPIKey)
	return cfg, nil
}

// The decoder matches keys case-insensitively; meta.IsDefined does not.
func definesTopLevelQuality(meta toml.MetaData) bool {
	for _, key := range meta.Keys() {
		if len(key) == 1 && strings.EqualFold(key[0], "quality") {
			return true
		}
	}
	return false
}

func loadFile() (*Config, error) {
	cfg := Default()

	path, err := ConfigPath()
	if err != nil {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("reading config: %w", err)
	}

	meta, err := toml.Decode(string(data), cfg)
	if err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	cfg.QualitySet = definesTopLevelQuality(meta)

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	// A retired base in the file is downgraded, not refused: refusing it
	// here failed every command, including the `lobster doctor` that says
	// what to switch to, and `--base` could not override a value Load had
	// already rejected (the flag is applied after Load, cmd.applyConfig).
	// The flag keeps the loud error; the file gets one warning and a working
	// base: "auto" when torrent_fallback is on, otherwise "flixhq.ws", since
	// "auto" routes movies to YTS and the file never opted into a swarm.
	// With api_url set the base is never read, so it is left alone.
	if cfg.APIURL == "" {
		if name, reason, ok := RetiredBase(cfg.Base); ok {
			to := BaseFlixHQWS
			if cfg.TorrentFallback {
				to = BaseAuto
			}
			Warn("config: base %q names %s, which no longer works (%s); using %q instead — `lobster doctor` lists the sources that do", cfg.Base, name, reason, to)
			cfg.Base = to
		}
	}

	return cfg, nil
}

// Warn is where Load's one-line notices go. A package var so a test can
// observe them without capturing os.Stderr.
var Warn = func(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "lobster: "+format+"\n", a...)
}

// NormalizeBase returns the canonical spelling of a base value.
//
// Base has three readers that do not compare it the same way —
// mayStreamTorrent case-insensitively, baseIsAuto exactly, and newProvider by
// substring (cmd/root.go, cmd/typeroute.go, cmd/provider.go) — so an
// un-normalized value can be "auto" for one of them and unrecognized for the
// rest. `base = "AUTO"` was read as auto by mayStreamTorrent, refused the
// per-type route at baseIsAuto, and fell through newProvider's chain to
// MovieBox, the provider that answers a 22-episode season with 10 fabricated
// rows. A ref stamped " yts " was worse: newProvider's substring match handed
// the run real YTS and a magnet while mayStreamTorrent answered false, so the
// late-storage warning stayed silent and the magnet was served on the
// memory-mapped backend.
//
// Exported so every entry point for a base value can canonicalize through the
// same routine. Callers that reject an empty base must test the result, not
// the input: a whitespace-only base normalizes to "".
func NormalizeBase(base string) string {
	return strings.ToLower(strings.TrimSpace(base))
}

// IsYTSBase reports whether a base value names YTS, the one source that
// resolves to a magnet rather than an HTTP stream.
//
// One predicate, because two readers disagreeing about the spelling of a base
// is the bug NormalizeBase was written for, one level up. cmd.newProvider
// selects YTS by substring (a base is allowed to be a domain: the note under
// GUIDE.md's source table promises that "values are matched by substring, so
// anything still containing a known name works", giving `yts.mx` the same
// standing it gives `flixhq.xx`), while cmd.mayStreamTorrent tested it for
// equality with "yts" — so `base = "yts.mx"` got the real YTS provider and a
// magnet while mayStreamTorrent answered false, which skips the re-exec onto
// the storage backend that cannot SIGBUS and silences applyRefBase's late-ref
// warning.
// Both call this now, so a new YTS spelling cannot be known to one and not the
// other.
//
// Substring, not equality, to match what newProvider actually does. It agrees
// with newProvider exactly for every value that reaches it today — no base
// newProvider matches ahead of YTS contains "yts", which
// TestEveryReaderOfBaseAgreesAboutYTS pins against the whole documented table. A
// hypothetical future base that contained both would get the other provider
// and a true answer here, which costs one needless re-exec: the direction this
// function is documented to fail in (cmd.mayStreamTorrent).
//
// The input is normalized here rather than assumed, because callers see Base
// at different points: cmd.newProvider reads a cfg.Base that Validate has
// already canonicalised, while cmd.mayStreamTorrent is handed a *Config
// directly and is asked before some of them are validated.
func IsYTSBase(base string) bool {
	return strings.Contains(NormalizeBase(base), "yts")
}

// IsTorrentBase reports whether a base value names any source that resolves
// to a magnet rather than an HTTP stream: YTS (films), Nyaa (anime), EZTV
// (TV series) or 1337x (films and series). It is the predicate cmd.mayStreamTorrent reads, so a run whose
// primary can only ever answer with a magnet is put on the storage backend
// that cannot SIGBUS — the same guarantee IsYTSBase gives YTS alone.
//
// Substring, like IsYTSBase and for the same reason: cmd.newProvider selects
// each of these by substring, and the two readers must agree. None of the
// other documented bases contains "nyaa", "eztv" or "1337x".
func IsTorrentBase(base string) bool {
	b := NormalizeBase(base)
	return IsYTSBase(b) || strings.Contains(b, "nyaa") || strings.Contains(b, "eztv") || strings.Contains(b, "1337x")
}

// retiredBases lists the sources lobster no longer wires in, each verified
// dead upstream (VaPlayer on 2026-11-13, the rest on 2026-11-07) with no fix
// available on lobster's side. Their provider code stays under
// internal/provider; what is gone is every path that could select them
// (cmd.newProvider, cmd.fallbackProviders, the doctor table, the TUI). A base
// naming one is not silently routed elsewhere: a config file's value is
// downgraded to "flixhq.ws" — "auto" under torrent_fallback — with a warning
// (Load), an explicit --base is an error (cmd.applyConfig), and a ref stamped
// with one is ignored with a warning (cmd.applyRefBase).
//
// Matching is by substring, the same way cmd.newProvider selects a provider,
// so `base = "soap2days"` is caught like `base = "soap2day"` was accepted.
// "flixhq" is the one token that needs care: flixhq.ws is a different,
// working provider, so any spelling with "ws" after "flixhq" ("flixhq.ws",
// "flixhqws", "flixhq-ws") is never retired.
var retiredBases = []struct{ token, name, reason string }{
	{"soap2day", "Soap2Day", "its moviesapi.to backend was retired"},
	{"moviebox", "MovieBox", "its API now requires app attestation"},
	{"vidnest", "VidNest", "its API moved to a nonce-and-encryption protocol"},
	{"kimcartoon", "KimCartoon", "the site re-platformed onto an encrypted anime-only backend"},
	{"allanime", "AllAnime", "its sources endpoint is crypto-gated"},
	{"anipub", "AniPub", "the domain was dropped and now serves spam"},
	{"flixhq", "FlixHQ (flixhq.to)", "its origin has been down since August 2026"},
	{"vaplayer", "VaPlayer", "its stream API no longer returns stream URLs (streams moved behind a session-bound browser player)"},
}

// IsFlixHQWSBase reports whether base names FlixHQWS: any spelling with "ws"
// after "flixhq". Shared by RetiredBase and cmd.newProvider so a spelling the
// one accepts is a spelling the other selects.
func IsFlixHQWSBase(base string) bool {
	b := NormalizeBase(base)
	i := strings.Index(b, "flixhq")
	return i >= 0 && strings.Contains(b[i:], "ws")
}

// RetiredBase reports whether base names a retired source, and if so which
// one and why. The input is normalized here for the same reason IsYTSBase
// normalizes its own: callers see Base at different points.
func RetiredBase(base string) (name, reason string, ok bool) {
	b := NormalizeBase(base)
	if IsFlixHQWSBase(b) {
		return "", "", false
	}
	for _, r := range retiredBases {
		if strings.Contains(b, r.token) {
			return r.name, r.reason, true
		}
	}
	return "", "", false
}

// RetiredBaseError is the error for a retired base named explicitly, worded
// once here so --base (cmd.applyConfig) and a ref's stamped base
// (cmd.applyRefBase) say the same thing.
func RetiredBaseError(base string) error {
	name, reason, ok := RetiredBase(base)
	if !ok {
		return nil
	}
	return fmt.Errorf("base %q names %s, which no longer works (%s); choose another source — `lobster doctor` lists the ones that do", NormalizeBase(base), name, reason)
}

// Validate checks config values are within acceptable bounds.
func (c *Config) Validate() error {
	validPlayers := map[string]bool{
		"mpv": true, "vlc": true, "iina": true, "celluloid": true,
	}
	if !validPlayers[strings.ToLower(c.Player)] {
		return fmt.Errorf("unsupported player %q (valid: mpv, vlc, iina, celluloid)", c.Player)
	}

	validProviders := map[string]bool{
		"vidcloud": true, "upcloud": true, "default": true,
	}
	if !validProviders[strings.ToLower(c.Provider)] {
		return fmt.Errorf("unsupported provider %q (valid: Default, Vidcloud, UpCloud)", c.Provider)
	}

	validQualities := map[string]bool{
		"360": true, "480": true, "720": true, "1080": true,
		// "best" takes the highest rung the source offers, uncapped — the
		// numeric values stop at their own height, so 1440p/2160p sources
		// are otherwise unreachable. One spelling only: an undocumented
		// alias is a contract nobody can discover.
		"best": true,
	}
	// Normalize, don't just tolerate: the stored value is passed verbatim to the
	// extractors, where strconv.Atoi(" 720 ") fails and quality selection
	// silently degrades. Validate runs after flag overrides, so this covers -q
	// as well as the config file.
	quality := strings.ToLower(strings.TrimSpace(c.Quality))
	if !validQualities[quality] {
		return fmt.Errorf("unsupported quality %q (valid: 360, 480, 720, 1080, best)", c.Quality)
	}
	c.Quality = quality

	// Normalize, don't just tolerate — see NormalizeBase for why. Validate
	// covers two of the three inputs: the file at Load, and --base at
	// applyConfig's re-validation. The third, a ref's stamped base, never
	// reaches Validate at all and calls NormalizeBase itself (applyRefBase,
	// cmd/play.go).
	c.Base = NormalizeBase(c.Base)
	if c.Base == "" {
		return fmt.Errorf("base URL cannot be empty")
	}

	if c.MaxConcurrentDownloads < 1 || c.MaxConcurrentDownloads > 5 {
		return fmt.Errorf("max_concurrent_downloads must be 1-5, got %d", c.MaxConcurrentDownloads)
	}

	if c.StallTimeout < 10 || c.StallTimeout > 600 {
		return fmt.Errorf("stall_timeout must be 10-600 seconds, got %d", c.StallTimeout)
	}

	if c.MaxRetries < 1 || c.MaxRetries > 20 {
		return fmt.Errorf("max_retries must be 1-20, got %d", c.MaxRetries)
	}

	return nil
}

// expandTilde resolves a leading "~/" (or `~\` on Windows) to the user's home
// directory, leaving anything else — URLs, absolute paths, and "~user" forms we
// cannot resolve — untouched. On failure it returns the input unchanged so the
// caller reports the original path rather than a surprising one.
//
// The backslash form is gated on Windows deliberately. Everywhere else a
// backslash is an ordinary filename character, so `~\playlists\mine.m3u` names
// a real relative path; expanding it there would quietly load a different file
// than the one written in the config.
func expandTilde(p string) string {
	expanded, err := expandTildeErr(p)
	if err != nil {
		return p
	}
	return expanded
}

// expandTildeErr is expandTilde for callers that turn the result into a
// directory they are about to create and write to. Those cannot take the silent
// passthrough: filepath.Abs resolves an unexpanded "~/torrents" to
// "<working dir>/~/torrents", so the caller would create a literal "~"
// directory wherever the process happens to have been started rather than
// reporting that it never found the home directory at all.
func expandTildeErr(p string) (string, error) {
	if !strings.HasPrefix(p, "~/") &&
		!(runtime.GOOS == "windows" && strings.HasPrefix(p, `~\`)) {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("expanding home dir in %q: %w", p, err)
	}
	return filepath.Join(home, p[2:]), nil
}

// ExpandDownloadDir resolves ~ in the download directory path.
func (c *Config) ExpandDownloadDir() (string, error) {
	dir := c.DownloadDir
	if strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expanding home dir: %w", err)
		}
		dir = filepath.Join(home, dir[2:])
	}
	return filepath.Abs(dir)
}

// ExpandTorrentDir resolves the configured torrent data directory, leaving the
// unset sentinel alone.
//
// Empty must stay empty: it is what tells torrentstream to choose the location
// itself, and filepath.Abs would turn it into the process's working directory —
// a plausible-looking path that would silently become a user-chosen one.
//
// Unlike ExpandDownloadDir this gates the `~\` form on Windows, so off Windows
// a backslash stays the ordinary filename character it is there. Both agree on
// the failure: a home directory that cannot be resolved is an error, not a path
// with a literal "~" left in it, because this one names a directory lobster is
// about to create and fill with tens of gigabytes.
func (c *Config) ExpandTorrentDir() (string, error) {
	if c.TorrentDir == "" {
		return "", nil
	}
	dir, err := expandTildeErr(c.TorrentDir)
	if err != nil {
		return "", err
	}
	return filepath.Abs(dir)
}

// HistoryPath returns the path to the history file.
func HistoryPath() (string, error) {
	dir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "history.tsv"), nil
}

// HealthPath returns the path to the provider-health state file.
func HealthPath() (string, error) {
	dir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "health.json"), nil
}

// TBCPLCachePath returns the path to the cached TBCPL catalog JSON.
// Older binaries trust tbcpl-cache.json and may open a local path listed in it, so this file must keep a different name.
func TBCPLCachePath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tbcpl-cache-v2.json"), nil
}

// RefKeyPath returns the path to the per-installation secret that keys live
// ref source digests. It lives in the data directory alongside health.json
// rather than in the config directory: it is machine-local state a user never
// edits, and unlike the config it must not be copied between machines or
// checked into dotfiles.
func RefKeyPath() (string, error) {
	dir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "refkey"), nil
}

// DownloadsDBPath returns the path to the downloads SQLite database.
func DownloadsDBPath() (string, error) {
	dir, err := dataDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("creating data directory: %w", err)
	}
	return filepath.Join(dir, "downloads.db"), nil
}
