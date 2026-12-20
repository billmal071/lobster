package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPlayLiveRefErrorsCarryTheTBCPLOutage(t *testing.T) {
	cases := []struct {
		name, toml, code string
		exit             int
	}{
		{"no live source left", "tbcpl_feed = true\n[live_tv]\niptv_org = false\noneball = false\n",
			"not_configured", exitUsage},
		{"channel not in the playlists", configuredPlaylistTOML(t), "no_results", exitNoResults},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seedTBCPLCatalog(t, nil, droppedCatalog())
			ref := liveRefFor(t, "", "No Such Channel", "gone.m3u")
			r := runCLIWithConfig(t, tc.toml, "play", "--ref", ref)
			assertExit(t, r.err, tc.exit)
			e, _ := decodeEnvelope(t, r)["error"].(map[string]any)
			if e["code"] != tc.code {
				t.Fatalf("error = %v, want %s", e, tc.code)
			}
			assertOutageWarning(t, e)
		})
	}
}

func exitingSupervisor(t *testing.T, code string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake supervisor is a POSIX shell script")
	}
	exe := filepath.Join(t.TempDir(), "lobster-fake")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit "+code+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := detachExecutable
	detachExecutable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { detachExecutable = prev })
}

func TestPlayLiveRefDetachedFailureCarriesTheTBCPLOutage(t *testing.T) {
	cases := []struct {
		childExit, code string
		exit            int
	}{
		{"2", "providers_failed", exitProvidersFailed},
		{"4", "player_unavailable", exitPlayerUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			seedTBCPLCatalog(t, nil, droppedCatalog())
			exitingSupervisor(t, tc.childExit)
			r := runCLIWithConfig(t, configuredPlaylistTOML(t),
				"play", "--ref", liveRefFor(t, "", "No Such Channel", "gone.m3u"), "--detach")
			assertExit(t, r.err, tc.exit)
			e, _ := decodeEnvelope(t, r)["error"].(map[string]any)
			if e["code"] != tc.code {
				t.Fatalf("error = %v, want %s", e, tc.code)
			}
			assertOutageWarning(t, e)
		})
	}
}

func TestPlayLiveRefDetachedFailureHasNoWarningWithAFreshTBCPLList(t *testing.T) {
	seedTBCPLCatalog(t, nil, droppedCatalog())
	tbcplCatVal.DroppedCache = nil
	exitingSupervisor(t, "2")
	r := runCLIWithConfig(t, configuredPlaylistTOML(t),
		"play", "--ref", liveRefFor(t, "", "No Such Channel", "gone.m3u"), "--detach")
	assertExit(t, r.err, exitProvidersFailed)
	e, _ := decodeEnvelope(t, r)["error"].(map[string]any)
	if w, ok := e["warnings"]; ok {
		t.Fatalf("warnings = %v, want none", w)
	}
}

func TestPlayLiveRefNotConfiguredHasNoWarningWithAFreshTBCPLList(t *testing.T) {
	seedTBCPLCatalog(t, nil, droppedCatalog())
	tbcplCatVal.DroppedCache = nil
	r := runCLIWithConfig(t, "tbcpl_feed = true\n[live_tv]\niptv_org = false\noneball = false\n",
		"play", "--ref", liveRefFor(t, "", "No Such Channel", "gone.m3u"))
	assertExit(t, r.err, exitUsage)
	e, _ := decodeEnvelope(t, r)["error"].(map[string]any)
	if e["code"] != "not_configured" {
		t.Fatalf("error = %v, want not_configured", e)
	}
	if w, ok := e["warnings"]; ok {
		t.Fatalf("warnings = %v, want none", w)
	}
}
