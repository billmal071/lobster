package cmd

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func unkeyedLiveRef(t *testing.T, r playRef) string {
	t.Helper()
	r.ID, r.Type, r.SrcKey = "x", liveRefType, ""
	ref, err := encodeRef(r)
	if err != nil {
		t.Fatalf("encoding ref: %v", err)
	}
	return ref
}

func assertStaleRefRefusal(t *testing.T, err error) {
	t.Helper()
	assertExit(t, err, exitUsage)
	assertErrCode(t, "bad_ref")
	if !strings.Contains(lastAgentBuf.String(), "lobster channels --search") {
		t.Fatalf("refusal does not say how to get a fresh ref: %s", lastAgentBuf.String())
	}
}

func TestPlayLiveRefRefusesSourceOnlyRefRatherThanPickAnotherPlaylist(t *testing.T) {
	const withChannel = "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/news.m3u8\n"
	const withoutChannel = "#EXTM3U\n#EXTINF:-1 tvg-id=\"other.hd\",Other HD\nhttp://example.invalid/other.m3u8\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("list") == "A" {
			_, _ = io.WriteString(w, withoutChannel)
			return
		}
		_, _ = io.WriteString(w, withChannel)
	}))
	t.Cleanup(srv.Close)
	listA, listB := srv.URL+"/get.php?list=A", srv.URL+"/get.php?list=B"

	useSources(t, listA, listB)
	var played string
	stubLivePlayer(t, &played)

	ref := unkeyedLiveRef(t, playRef{Title: "News HD", TVGID: "news.hd", Source: displaySource(listA)})
	assertStaleRefRefusal(t, runAgentCmdErr(t, playCmd, "--ref", ref))
	if played != "" {
		t.Fatalf("played %q from another playlist for a ref that cannot name its own", played)
	}
}

func TestPlayLiveRefRefusesRefWithNoPlaylistIdentity(t *testing.T) {
	var played string
	stubLivePlayer(t, &played)
	usePlaylist(t, "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/news.m3u8\n")

	ref := unkeyedLiveRef(t, playRef{Title: "News HD", TVGID: "news.hd"})
	assertStaleRefRefusal(t, runAgentCmdErr(t, playCmd, "--ref", ref))
	if played != "" {
		t.Fatalf("played %q for a ref with no playlist identity", played)
	}
}

func TestPlayLiveRefRefusesSourceOnlyRefBeforeDetaching(t *testing.T) {
	usePlaylist(t, "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/news.m3u8\n")
	forked := false
	prev := detachExecutable
	detachExecutable = func() (string, error) {
		forked = true
		return "", errors.New("detach must not be reached")
	}
	t.Cleanup(func() { detachExecutable = prev })

	ref := unkeyedLiveRef(t, playRef{Title: "News HD", TVGID: "news.hd", Source: displaySource(liveTestFile(t))})
	assertStaleRefRefusal(t, runAgentCmdErr(t, playCmd, "--ref", ref, "--detach"))
	if forked {
		t.Fatal("forked a background player for a ref that is refused")
	}
}

func TestPlayLiveRefSourceOnlyRefStillPlaysWhenNoRefKeyCanBePersisted(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatalf("writing blocker: %v", err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(blocked, "lobster"))
	t.Setenv("LOCALAPPDATA", filepath.Join(blocked, "lobster"))
	resetRefKey(t)

	body := "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/news.m3u8\n"
	ref := refFromPlaylist(t, body, "News HD")
	decoded, err := decodeRef(ref)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.SrcKey != "" || decoded.Source == "" {
		t.Fatalf("fixture is broken: want a source-only ref, got %+v", decoded)
	}
	usePlaylist(t, body)
	var played string
	stubLivePlayer(t, &played)

	_ = runAgentCmd(t, playCmd, "--ref", ref)
	if played != "http://example.invalid/news.m3u8" {
		t.Fatalf("played %q, want the channel's own stream", played)
	}
}

func blockRefKey(t *testing.T) {
	t.Helper()
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatalf("writing blocker: %v", err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(blocked, "lobster"))
	t.Setenv("LOCALAPPDATA", filepath.Join(blocked, "lobster"))
	resetRefKey(t)
	if sourceKey("") != "" {
		t.Fatal("fixture is broken: a ref key was persisted")
	}
}

func TestSupervisedPlayRefusesSourceOnlyRefWithTheStaleRefExit(t *testing.T) {
	usePlaylist(t, "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/news.m3u8\n")
	var played string
	stubLivePlayer(t, &played)

	ref := unkeyedLiveRef(t, playRef{Title: "News HD", TVGID: "news.hd", Source: displaySource(liveTestFile(t))})
	err := runAgentCmdErr(t, playCmd, "--ref", ref, "--supervised")
	assertExit(t, err, exitStaleLiveRef)
	assertErrCode(t, "bad_ref")
	if played != "" {
		t.Fatalf("supervised child played %q for a ref it must refuse", played)
	}
}

func TestPlayLiveRefDetachedReportsTheChildsStaleRefRefusalAsBadRef(t *testing.T) {
	blockRefKey(t)
	hermeticCacheDir(t)
	usePlaylist(t, "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/news.m3u8\n")
	exitingSupervisor(t, strconv.Itoa(exitStaleLiveRef))

	ref := unkeyedLiveRef(t, playRef{Title: "News HD", TVGID: "news.hd", Source: displaySource(liveTestFile(t))})
	assertStaleRefRefusal(t, runAgentCmdErr(t, playCmd, "--ref", ref, "--detach"))
}

func TestPlayLiveRefDetachedKeepsOtherChildUsageExitsAsProvidersFailed(t *testing.T) {
	blockRefKey(t)
	hermeticCacheDir(t)
	usePlaylist(t, "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/news.m3u8\n")
	exitingSupervisor(t, strconv.Itoa(exitUsage))

	ref := unkeyedLiveRef(t, playRef{Title: "News HD", TVGID: "news.hd", Source: displaySource(liveTestFile(t))})
	assertExit(t, runAgentCmdErr(t, playCmd, "--ref", ref, "--detach"), exitProvidersFailed)
	assertErrCode(t, "providers_failed")
}

const sameIDOtherTitle = "#EXTM3U\n#EXTINF:-1 tvg-id=\"x.1\",Other Channel\nhttp://example.invalid/other.m3u8\n"

func TestPlayKeylessLiveRefRefusesASoleChannelWithAnotherTitle(t *testing.T) {
	blockRefKey(t)
	usePlaylist(t, sameIDOtherTitle)
	var played string
	stubLivePlayer(t, &played)

	ref := unkeyedLiveRef(t, playRef{Title: "Intended Channel", TVGID: "x.1", Source: displaySource(liveTestFile(t))})
	assertExit(t, runAgentCmdErr(t, playCmd, "--ref", ref), exitNoResults)
	assertErrCode(t, "no_results")
	if played != "" {
		t.Fatalf("played %q for a keyless ref that names another channel", played)
	}
}

func TestPlayKeylessLiveRefMatchesItsTitleWhateverTheCaseOrSpacing(t *testing.T) {
	blockRefKey(t)
	usePlaylist(t, sameIDOtherTitle)
	var played string
	stubLivePlayer(t, &played)

	ref := unkeyedLiveRef(t, playRef{Title: "  other CHANNEL ", TVGID: "x.1", Source: displaySource(liveTestFile(t))})
	_ = runAgentCmd(t, playCmd, "--ref", ref)
	if played != "http://example.invalid/other.m3u8" {
		t.Fatalf("played %q, want the channel the ref names", played)
	}
}

func TestPlayKeylessLiveRefWithoutATitleIsRejectedAsMalformed(t *testing.T) {
	blockRefKey(t)
	usePlaylist(t, sameIDOtherTitle)
	var played string
	stubLivePlayer(t, &played)

	ref := unkeyedLiveRef(t, playRef{TVGID: "x.1", Source: displaySource(liveTestFile(t))})
	assertExit(t, runAgentCmdErr(t, playCmd, "--ref", ref), exitUsage)
	if played != "" {
		t.Fatalf("played %q for a ref with no title", played)
	}
}

func TestPlayKeyedLiveRefStillMatchesARenamedChannel(t *testing.T) {
	useTempRefKey(t)
	ref := refFromPlaylist(t, "#EXTM3U\n#EXTINF:-1 tvg-id=\"x.1\",Intended Channel\nhttp://example.invalid/other.m3u8\n", "Intended Channel")
	if decoded, err := decodeRef(ref); err != nil || decoded.SrcKey == "" {
		t.Fatalf("fixture is broken: want a keyed ref, got %+v (%v)", decoded, err)
	}
	usePlaylist(t, sameIDOtherTitle)
	var played string
	stubLivePlayer(t, &played)

	_ = runAgentCmd(t, playCmd, "--ref", ref)
	if played != "http://example.invalid/other.m3u8" {
		t.Fatalf("played %q, want the renamed channel a keyed ref still identifies", played)
	}
}

func TestPlayKeylessLiveRefFromADroppedSourceSpellingIsStillCheckedByTitle(t *testing.T) {
	blockRefKey(t)
	usePlaylist(t, sameIDOtherTitle)
	const droppedSpelling = "http://Lan.example/list.m3u"
	setLiveSourceAliases(map[string][]string{liveTestFile(t): {droppedSpelling}})
	t.Cleanup(func() { setLiveSourceAliases(nil) })

	var played string
	stubLivePlayer(t, &played)
	ref := unkeyedLiveRef(t, playRef{Title: "Other Channel", TVGID: "x.1", Source: displaySource(droppedSpelling)})
	_ = runAgentCmd(t, playCmd, "--ref", ref)
	if played != "http://example.invalid/other.m3u8" {
		t.Fatalf("played %q, want the channel reached through the dropped spelling", played)
	}

	for name, r := range map[string]playRef{
		"another title":  {Title: "Intended Channel", TVGID: "x.1", Source: displaySource(droppedSpelling)},
		"another source": {Title: "Other Channel", TVGID: "x.1", Source: "http://elsewhere.example/list.m3u"},
	} {
		t.Run(name, func(t *testing.T) {
			played = ""
			assertExit(t, runAgentCmdErr(t, playCmd, "--ref", unkeyedLiveRef(t, r)), exitNoResults)
			assertErrCode(t, "no_results")
			if played != "" {
				t.Fatalf("played %q for a keyless ref that names something else", played)
			}
		})
	}
}
