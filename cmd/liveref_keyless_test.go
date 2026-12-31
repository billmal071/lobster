package cmd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lobster/internal/provider"
)

func keylessRefFrom(t *testing.T, source, title string) string {
	t.Helper()
	p := provider.NewLiveTV([]string{source})
	if err := p.LoadContext(context.Background()); err != nil {
		t.Fatalf("loading %s: %v", source, err)
	}
	for _, ch := range p.AllChannels() {
		if ch.Name != title {
			continue
		}
		r := playRef{ID: ch.ID, Title: ch.Name, Type: liveRefType, TVGID: ch.TVGID, Source: displaySource(ch.Source)}
		ref, err := encodeRef(r)
		if err != nil {
			t.Fatalf("encoding ref: %v", err)
		}
		return ref
	}
	t.Fatalf("no channel %q in %s", title, source)
	return ""
}

func sameEndpointPlaylists(t *testing.T) (alice, bob string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := "News HD"
		if r.URL.Query().Get("username") == "bob" {
			name = "News HD (backup)"
		}
		_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\","+name+"\nhttp://example.invalid/"+r.URL.Query().Get("username")+".m3u8\n")
	}))
	t.Cleanup(srv.Close)
	alice = srv.URL + "/get.php?username=alice&password=a1"
	bob = srv.URL + "/get.php?username=bob&password=b2"
	if displaySource(alice) != displaySource(bob) {
		t.Fatalf("fixture is broken: %q and %q must share a display source", alice, bob)
	}
	return alice, bob
}

func assertStaleRefRefused(t *testing.T, err error, played string) {
	t.Helper()
	assertExit(t, err, exitNoResults)
	assertErrCode(t, "no_results")
	if !strings.Contains(lastAgentBuf.String(), "stale") {
		t.Errorf("error %s does not say the ref is stale", lastAgentBuf.String())
	}
	if played != "" {
		t.Fatalf("played %q, want nothing", played)
	}
}

func TestPlayLiveKeylessRefRefusesWhenItsPlaylistIsDropped(t *testing.T) {
	useTempRefKey(t)
	alice, bob := sameEndpointPlaylists(t)
	ref := keylessRefFrom(t, alice, "News HD")
	useSources(t, bob)
	var played string
	stubLivePlayer(t, &played)

	err := runAgentCmdErr(t, playCmd, "--ref", ref)
	assertStaleRefRefused(t, err, played)
}

func TestPlayLiveKeylessRefRefusesWhenTwoPlaylistsShareItsSource(t *testing.T) {
	useTempRefKey(t)
	alice, bob := sameEndpointPlaylists(t)
	ref := keylessRefFrom(t, alice, "News HD")
	useSources(t, alice, bob)
	var played string
	stubLivePlayer(t, &played)

	err := runAgentCmdErr(t, playCmd, "--ref", ref)
	assertStaleRefRefused(t, err, played)
}

func TestPlayLiveKeylessRefResolvesAnExactlyNamedPlaylist(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "mine.m3u")
	other := filepath.Join(dir, "other.m3u")
	if err := os.WriteFile(mine, []byte("#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/mine.m3u8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttp://example.invalid/other.m3u8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:-1,Plain\nhttp://example.invalid/plain.m3u8\n")
	}))
	t.Cleanup(srv.Close)
	plain := srv.URL + "/list.m3u"

	for _, tc := range []struct{ source, title, want string }{
		{mine, "News HD", "http://example.invalid/mine.m3u8"},
		{plain, "Plain", "http://example.invalid/plain.m3u8"},
	} {
		ref := keylessRefFrom(t, tc.source, tc.title)
		useSources(t, mine, other, plain)
		var played string
		stubLivePlayer(t, &played)

		_ = runAgentCmd(t, playCmd, "--ref", ref)
		if played != tc.want {
			t.Errorf("keyless ref from %s played %q, want %q", tc.source, played, tc.want)
		}
	}
}

func TestPlayLiveKeyedRefResolvesAmongPlaylistsSharingItsSource(t *testing.T) {
	useTempRefKey(t)
	alice, bob := sameEndpointPlaylists(t)
	p := provider.NewLiveTV([]string{alice})
	if err := p.LoadContext(context.Background()); err != nil {
		t.Fatalf("loading %s: %v", alice, err)
	}
	ref, err := liveChannelRef(p.AllChannels()[0])
	if err != nil {
		t.Fatalf("encoding ref: %v", err)
	}
	useSources(t, alice, bob)
	var played string
	stubLivePlayer(t, &played)

	_ = runAgentCmd(t, playCmd, "--ref", ref)
	if played != "http://example.invalid/alice.m3u8" {
		t.Fatalf("keyed ref played %q, want alice's stream", played)
	}
}

func TestPlayLiveKeylessRefKeepsDisplaySourceMatchingWhenNoRefKeyCanBePersisted(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(blocked, "lobster"))
	t.Setenv("LOCALAPPDATA", filepath.Join(blocked, "lobster"))
	resetRefKey(t)
	if len(refSourceSecret()) != 0 {
		t.Fatal("fixture is broken: a ref key was persisted")
	}

	alice, _ := sameEndpointPlaylists(t)
	ref := keylessRefFrom(t, alice, "News HD")
	useSources(t, alice)
	var played string
	stubLivePlayer(t, &played)

	_ = runAgentCmd(t, playCmd, "--ref", ref)
	if played != "http://example.invalid/alice.m3u8" {
		t.Fatalf("keyless ref with no persistable ref key played %q, want alice's stream", played)
	}
}
