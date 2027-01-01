package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lobster/internal/tbcpl"
)

func configuredPlaylistTOML(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mine.m3u")
	if err := os.WriteFile(path, []byte(liveFixtureBody), 0o600); err != nil {
		t.Fatal(err)
	}
	return "tbcpl_feed = true\n[live_tv]\niptv_org = false\noneball = false\nplaylists = ['" + path + "']\n"
}

func partialPlaylistTOML(t *testing.T, body, missing string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mine.m3u")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return "[live_tv]\niptv_org = false\noneball = false\nplaylists = ['" + path + "', '" + missing + "']\n"
}

func droppedCatalog() *tbcpl.Catalog {
	return &tbcpl.Catalog{DroppedCache: &tbcpl.DroppedCache{AgeDays: 31, Err: "https://tbcpl.lol/links.json: http 503"}}
}

func decodeEnvelope(t *testing.T, r cliRun) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(r.stdout.Bytes(), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v (%q)", err, r.stdout.String())
	}
	return got
}

func assertOutageWarning(t *testing.T, holder map[string]any) {
	t.Helper()
	ws, ok := holder["warnings"].([]any)
	if !ok || len(ws) != 1 {
		t.Fatalf("warnings = %v, want one TBCPL outage entry", holder["warnings"])
	}
	w := ws[0].(map[string]any)
	if w["code"] != "tbcpl_list_outdated" || w["cache_age_days"] != float64(31) {
		t.Fatalf("warning = %v", w)
	}
	if msg, _ := w["message"].(string); !strings.Contains(msg, "http 503") || !strings.Contains(msg, "its 31-day-old cache was set aside") {
		t.Fatalf("warning message does not name the refresh failure: %q", msg)
	}
}

func TestChannelsWarnsWhenTheOverAgeTBCPLCacheWasDropped(t *testing.T) {
	for _, args := range [][]string{{"channels"}, {"channels", "--search", "bbc"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			seedTBCPLCatalog(t, nil, droppedCatalog())
			r := runCLIWithConfig(t, configuredPlaylistTOML(t), args...)
			if r.err != nil {
				t.Fatalf("%v: %v (stdout=%s)", args, r.err, r.stdout.String())
			}
			assertOutageWarning(t, decodeEnvelope(t, r))
		})
	}
}

func TestChannelsNotConfiguredNamesTheTBCPLOutage(t *testing.T) {
	seedTBCPLCatalog(t, nil, droppedCatalog())
	r := runCLIWithConfig(t, "tbcpl_feed = true\n[live_tv]\niptv_org = false\noneball = false\n", "channels")
	assertExit(t, r.err, exitUsage)
	e, _ := decodeEnvelope(t, r)["error"].(map[string]any)
	if e["code"] != "not_configured" {
		t.Fatalf("error = %v, want not_configured", e)
	}
	assertOutageWarning(t, e)
}

func TestChannelsHasNoOutageWarningWithAFreshTBCPLList(t *testing.T) {
	seedTBCPLCatalog(t, nil, &tbcpl.Catalog{})
	r := runCLIWithConfig(t, configuredPlaylistTOML(t), "channels")
	if r.err != nil {
		t.Fatalf("channels: %v (stdout=%s)", r.err, r.stdout.String())
	}
	if w, ok := decodeEnvelope(t, r)["warnings"]; ok {
		t.Fatalf("warnings = %v, want none", w)
	}
}

func TestChannelsErrorsCarryTheTBCPLOutage(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone.m3u")
	cases := []struct {
		name, toml string
		args       []string
		code       string
		exit       int
	}{
		{"every source failed", "[live_tv]\niptv_org = false\noneball = false\nplaylists = ['" + missing + "']\n",
			[]string{"channels"}, "providers_failed", exitProvidersFailed},
		{"no channel matched", configuredPlaylistTOML(t),
			[]string{"channels", "--search", "no such channel"}, "no_results", exitNoResults},
		{"no channel loaded and a source failed", partialPlaylistTOML(t, "#EXTM3U\n", missing),
			[]string{"channels"}, "providers_failed", exitProvidersFailed},
		{"no channel matched and a source failed", partialPlaylistTOML(t, liveFixtureBody, missing),
			[]string{"channels", "--search", "no such channel"}, "providers_failed", exitProvidersFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seedTBCPLCatalog(t, nil, droppedCatalog())
			r := runCLIWithConfig(t, tc.toml, tc.args...)
			assertExit(t, r.err, tc.exit)
			e, _ := decodeEnvelope(t, r)["error"].(map[string]any)
			if e["code"] != tc.code {
				t.Fatalf("error = %v, want %s", e, tc.code)
			}
			assertOutageWarning(t, e)
		})
	}
}

func TestChannelsHasNoTBCPLOutageWarningWithTheFeedOff(t *testing.T) {
	seedTBCPLCatalog(t, nil, droppedCatalog())
	toml := strings.Replace(configuredPlaylistTOML(t), "tbcpl_feed = true", "tbcpl_feed = false", 1)
	r := runCLIWithConfig(t, toml, "channels")
	if r.err != nil {
		t.Fatalf("channels: %v (stdout=%s)", r.err, r.stdout.String())
	}
	if w, ok := decodeEnvelope(t, r)["warnings"]; ok {
		t.Fatalf("warnings = %v, want none with tbcpl_feed off", w)
	}
}

func TestChannelsOutageWarningSaysNoCachedListNamedASite(t *testing.T) {
	seedTBCPLCatalog(t, nil, &tbcpl.Catalog{DroppedCache: &tbcpl.DroppedCache{NoSites: true, Err: "https://tbcpl.lol/links.json: http 503"}})
	r := runCLIWithConfig(t, configuredPlaylistTOML(t), "channels")
	if r.err != nil {
		t.Fatalf("channels: %v (stdout=%s)", r.err, r.stdout.String())
	}
	ws, _ := decodeEnvelope(t, r)["warnings"].([]any)
	if len(ws) != 1 {
		t.Fatalf("warnings = %v, want one TBCPL outage entry", ws)
	}
	w := ws[0].(map[string]any)
	if w["code"] != "tbcpl_list_outdated" || w["cache_age_days"] != float64(0) {
		t.Fatalf("warning = %v", w)
	}
	msg, _ := w["message"].(string)
	if !strings.Contains(msg, "http 503") || !strings.Contains(msg, "no cached list that names a site was left, so the built-in list is used") || strings.Contains(msg, "day-old") {
		t.Fatalf("message does not say no cached list named a site: %q", msg)
	}
}
