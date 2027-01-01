package tbcpl

import (
	"reflect"
	"testing"
)

func TestProviderFor(t *testing.T) {
	cases := map[string]string{
		"flixhq.ws":          "flixhqws",
		"www.flixhq.to":      "flixhq",
		"www.1shows.org":     "",
		"1flex.org":          "",
		"soap2day.example":   "",
		"kimcartoon.com.rs":  "kimcartoon",
		"allanime.to":        "",
		"totallyunknown.xyz": "",
		// Lookalike hosts must NOT match on embedded substrings.
		"evil-flixhq.ws.example": "",
		"notflixhq.example":      "",
		"flixhq.dad":             "flixhq",
	}
	for host, want := range cases {
		got, ok := ProviderFor(host)
		if want == "" && ok {
			t.Errorf("%s: expected no match, got %q", host, got)
		}
		if want != "" && got != want {
			t.Errorf("%s: got %q, want %q", host, got, want)
		}
	}
}

func TestMirrorDomains(t *testing.T) {
	sites := []Site{
		{URL: "https://flixhq.dad/", Category: "movies"},
		{URL: "https://www.1shows.org/", Category: "movies"},
		{URL: "https://randomsite.xyz/", Category: "movies"},
	}
	got := MirrorDomains(sites)
	want := map[string][]string{
		"flixhq": {"flixhq.dad"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MirrorDomains = %+v, want %+v", got, want)
	}
}

// A port in the URL must not defeat provider matching: the mirror has to land
// under "flixhqws", not "flixhq", or ResolveDomain("flixhqws") never sees it.
func TestMirrorDomainsIgnoresPort(t *testing.T) {
	sites := []Site{
		{URL: "https://flixhq.ws:8443/", Category: "movies"},
	}
	got := MirrorDomains(sites)
	want := map[string][]string{
		"flixhqws": {"flixhq.ws:8443"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MirrorDomains = %+v, want %+v", got, want)
	}
}

func TestLivePlaylists(t *testing.T) {
	c := &Catalog{Sites: []Site{
		{URL: "https://a.example/list.m3u8", Category: "livetv", Enabled: true, Status: "trusted"},
		{URL: "https://b.example/get.php?type=m3u_plus", Category: "livetv", Enabled: true, Status: "trusted"},
		{URL: "https://c.example/watch", Category: "livetv", Enabled: true, Status: "trusted"},     // not a playlist
		{URL: "https://d.example/list.m3u8", Category: "livetv", Enabled: true, Status: ""},        // untrusted
		{URL: "https://e.example/list.m3u8", Category: "movies", Enabled: true, Status: "trusted"}, // wrong category
	}}
	got := c.LivePlaylists(false)
	want := []string{"https://a.example/list.m3u8", "https://b.example/get.php?type=m3u_plus"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LivePlaylists(false) = %v, want %v", got, want)
	}
	if len(c.LivePlaylists(true)) != 3 {
		t.Fatalf("LivePlaylists(true) want 3 (adds untrusted d)")
	}
}

// The catalog is remote data, so a schemeless entry is realistic. url.Parse
// gives it an empty Host, and the raw fallback must still yield a bare host —
// ResolveDomain consumers cannot use "flixhq.to/path" as a domain override.
func TestMirrorDomainsSchemelessURL(t *testing.T) {
	sites := []Site{
		{URL: "flixhq.to/path", Category: "movies"},
	}
	got := MirrorDomains(sites)
	want := map[string][]string{"flixhq": {"flixhq.to"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MirrorDomains = %+v, want %+v", got, want)
	}
}

func TestLivePlaylistsAcceptsOnlyRemoteHTTPURLs(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"/home/u/secret.m3u", ""},
		{`C:\Users\u\secret.m3u`, ""},
		{"file:///home/u/secret.m3u", ""},
		{"file:/home/u/secret.m3u", ""},
		{"ftp://host.example/list.m3u", ""},
		{"https://user@host.example/list.m3u", ""},
		{"https://user:pw@host.example/list.m3u", ""},
		{"//host.example/list.m3u", ""},
		{"host.example/list.m3u", ""},
		{"https:///list.m3u", ""},
		{"https://:8080/list.m3u", ""},
		{"https://host.example/li st.m3u", ""},
		{" https://host.example/list.m3u", ""},
		{"https://host.example/list.m3u\n", ""},
		{"https://host.example/\x7flist.m3u", ""},
		{"https://host.example/li\u00a0st.m3u", ""},
		{"https://host.example/li\u2028st.m3u", ""},
		{"https://host.example/li\u2029st.m3u", ""},
		{"https://host.example/li\u0085st.m3u", ""},
		{"https://host.example/li\u009bst.m3u", ""},
		{"https://host.example/li\u3000st.m3u", ""},
		{"https://host.example/li\u200bst.m3u", ""},
		{"https://host.example/li\ufeffst.m3u", ""},
		{"https://host.example/li\u200est.m3u", ""},
		{"https://host.example/li\u200fst.m3u", ""},
		{"https://host.example/\u202egpj.m3u", ""},
		{"https://host.example/\u2066list.m3u", ""},
		{"https://host.example/li\xffst.m3u", ""},
		{"https://host.example/li\xc3st.m3u", ""},
		{"https://host.example/li\xed\xa0\x80st.m3u", ""},
		{"https://host.example/list\xc3.m3u", ""},
		{"https://host.example/li\ufffdst.m3u", "https://host.example/li\ufffdst.m3u"},
		{"https://host.example/li\xef\xbf\xbdst.m3u", "https://host.example/li\ufffdst.m3u"},
		{"https://host.example/k\u00fcche.m3u", "https://host.example/k\u00fcche.m3u"},
		{"https://host.example/list.m3u", "https://host.example/list.m3u"},
		{"http://host.example:8080/get.php?type=m3u", "http://host.example:8080/get.php?type=m3u"},
		{"HTTP://host.example/list.m3u8", "http://host.example/list.m3u8"},
		{"HttpS://host.example/list.m3u8", "https://host.example/list.m3u8"},
	}
	for _, tc := range cases {
		c := &Catalog{Sites: []Site{{URL: tc.url, Category: "livetv", Enabled: true, Status: "trusted"}}}
		got := c.LivePlaylists(false)
		if tc.want == "" {
			if len(got) != 0 {
				t.Errorf("LivePlaylists kept %q as %q, want it refused", tc.url, got)
			}
			continue
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("LivePlaylists(%q) = %q, want [%q]", tc.url, got, tc.want)
		}
	}
}

func TestLivePlaylistsDropsAnEntryWhoseRawBytesAreNotUTF8(t *testing.T) {
	data := []byte(`{"categories":[{"id":"livetv","sites":[
{"name":"bad","url":"https://a.example/` + "\xff" + `/list.m3u8","status":"trusted","enabled":true},
{"name":"good","url":"https://b.example/lista/café/list.m3u8","status":"trusted","enabled":true},
{"name":"raw","url":"https://münchen.example/ü/list.m3u8","status":"trusted","enabled":true}
]}]}`)
	c, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got := c.LivePlaylists(false)
	want := []string{"https://b.example/lista/café/list.m3u8", "https://münchen.example/ü/list.m3u8"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LivePlaylists = %q, want %q", got, want)
	}
}
