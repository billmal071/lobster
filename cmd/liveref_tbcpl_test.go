package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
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
			if tc.code == "no_results" {
				if msg, _ := e["message"].(string); !strings.Contains(msg, "lobster channels --search") {
					t.Fatalf("message does not name a command that returns refs: %q", msg)
				}
			}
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

func runningSupervisor(t *testing.T, mode string, handoffWait time.Duration) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake supervisor is a POSIX shell script")
	}
	script := "#!/bin/sh\n"
	if mode != "" {
		script += "echo " + mode + " > \"$" + detachModeFileEnv + "\"\n"
	}
	script += "exec sleep 5\n"
	exe := filepath.Join(t.TempDir(), "lobster-fake")
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExe, prevLive, prevWait := detachExecutable, detachLiveness, browserHandoffWait
	detachExecutable = func() (string, error) { return exe, nil }
	detachLiveness = 50 * time.Millisecond
	browserHandoffWait = handoffWait
	t.Cleanup(func() { detachExecutable, detachLiveness, browserHandoffWait = prevExe, prevLive, prevWait })
}

func detachedEnvelope(t *testing.T, r cliRun) map[string]any {
	t.Helper()
	if r.err != nil {
		t.Fatalf("play --detach: %v", r.err)
	}
	env := decodeEnvelope(t, r)
	if pid, ok := env["pid"].(float64); ok {
		t.Cleanup(func() {
			if p, err := os.FindProcess(int(pid)); err == nil {
				_ = p.Kill()
			}
		})
	}
	return env
}

func browserLiveRef(t *testing.T) string {
	t.Helper()
	ref, err := encodeRef(playRef{ID: "x", Title: "No Such Channel", Type: liveRefType,
		Source: "gone.m3u", SrcKey: sourceKey("gone.m3u"), BrowserBacked: true})
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestPlayLiveRefDetachedPendingCarriesTheTBCPLOutage(t *testing.T) {
	cases := []struct {
		name, mode, playbackMode string
		wait                     time.Duration
	}{
		{"browser page opening", "browser", "", 2 * time.Second},
		{"channel still resolving", "", "resolving", 300 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seedTBCPLCatalog(t, nil, droppedCatalog())
			runningSupervisor(t, tc.mode, tc.wait)
			r := runCLIWithConfig(t, configuredPlaylistTOML(t), "play", "--ref", browserLiveRef(t), "--detach")
			env := detachedEnvelope(t, r)
			if env["status"] != "pending" {
				t.Fatalf("status = %v, want pending", env["status"])
			}
			if pm, _ := env["playback_mode"].(string); pm != tc.playbackMode {
				t.Fatalf("playback_mode = %q, want %q", pm, tc.playbackMode)
			}
			assertOutageWarning(t, env)
		})
	}
}

func TestPlayLiveRefDetachedStartCarriesTheTBCPLOutage(t *testing.T) {
	seedTBCPLCatalog(t, nil, droppedCatalog())
	runningSupervisor(t, "", browserHandoffWait)
	r := runCLIWithConfig(t, configuredPlaylistTOML(t),
		"play", "--ref", liveRefFor(t, "", "No Such Channel", "gone.m3u"), "--detach")
	env := detachedEnvelope(t, r)
	if env["status"] != "started" {
		t.Fatalf("status = %v, want started", env["status"])
	}
	assertOutageWarning(t, env)
}

func TestPlayLiveRefDetachedStartHasNoWarningWithAFreshTBCPLList(t *testing.T) {
	seedTBCPLCatalog(t, nil, droppedCatalog())
	tbcplCatVal.DroppedCache = nil
	runningSupervisor(t, "", browserHandoffWait)
	r := runCLIWithConfig(t, configuredPlaylistTOML(t),
		"play", "--ref", liveRefFor(t, "", "No Such Channel", "gone.m3u"), "--detach")
	if w, ok := detachedEnvelope(t, r)["warnings"]; ok {
		t.Fatalf("warnings = %v, want none", w)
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

func TestSupervisedPlayWithNoLiveSourceExitsWithTheNotConfiguredStatus(t *testing.T) {
	useSources(t)
	err := runAgentCmdErr(t, playCmd, "--ref", liveRefFor(t, "", "No Such Channel", "gone.m3u"), "--supervised")
	assertExit(t, err, exitLiveNotConfigured)
	assertErrCode(t, "not_configured")
}

func TestPlayLiveRefDetachedReportsTheChildsNotConfiguredAsNotConfigured(t *testing.T) {
	seedTBCPLCatalog(t, nil, droppedCatalog())
	exitingSupervisor(t, strconv.Itoa(exitLiveNotConfigured))
	r := runCLIWithConfig(t, configuredPlaylistTOML(t),
		"play", "--ref", liveRefFor(t, "", "No Such Channel", "gone.m3u"), "--detach")
	assertExit(t, r.err, exitUsage)
	e, _ := decodeEnvelope(t, r)["error"].(map[string]any)
	if e["code"] != "not_configured" {
		t.Fatalf("error = %v, want not_configured", e)
	}
	if msg, _ := e["message"].(string); !strings.Contains(msg, "no live TV sources configured") {
		t.Fatalf("message = %q", msg)
	}
	assertOutageWarning(t, e)
}

func TestPlayLiveRefDetachedEarlyExitErrorsNameTheLog(t *testing.T) {
	cases := []struct {
		childExit int
		code      string
		exit      int
	}{
		{exitStaleLiveRef, "bad_ref", exitUsage},
		{exitLiveNotConfigured, "not_configured", exitUsage},
		{exitNoResults, "providers_failed", exitProvidersFailed},
		{exitPlayerUnavailable, "player_unavailable", exitPlayerUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			seedTBCPLCatalog(t, nil, droppedCatalog())
			exitingSupervisor(t, strconv.Itoa(tc.childExit))
			r := runCLIWithConfig(t, configuredPlaylistTOML(t),
				"play", "--ref", liveRefFor(t, "", "No Such Channel", "gone.m3u"), "--detach")
			assertExit(t, r.err, tc.exit)
			e, _ := decodeEnvelope(t, r)["error"].(map[string]any)
			if e["code"] != tc.code {
				t.Fatalf("error = %v, want %s", e, tc.code)
			}
			log, _ := e["log"].(string)
			if info, err := os.Stat(log); err != nil || info.IsDir() || !strings.HasSuffix(log, ".log") {
				t.Fatalf("error.log = %q (%v), want the background process's log file", log, err)
			}
		})
	}
}
