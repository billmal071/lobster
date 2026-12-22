package player

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"lobster/internal/media"
)

func TestSubLangArgs(t *testing.T) {
	if got := subLangArgs("english"); len(got) != 1 || got[0] != "--slang=eng,en,english" {
		t.Errorf("subLangArgs(english) = %v", got)
	}
	if got := subLangArgs("fr"); len(got) != 1 || got[0] != "--slang=fre,fra,fr,french" {
		t.Errorf("subLangArgs(fr) = %v", got)
	}
	for _, pref := range []string{"swedish", "sv", "swe"} {
		if got := subLangArgs(pref); len(got) != 1 || got[0] != "--slang=swe,sv,swedish" {
			t.Errorf("subLangArgs(%s) = %v", pref, got)
		}
	}
	if got := subLangArgs("romanian"); len(got) != 1 || got[0] != "--slang=rum,ron,ro,romanian" {
		t.Errorf("subLangArgs(romanian) = %v", got)
	}
	if got := subLangArgs(""); len(got) != 0 {
		t.Errorf("subLangArgs(\"\") = %v, want none", got)
	}
}

// fakeMPVArgv logs arguments NUL-separated so one holding a newline stays one entry.
func fakeMPVArgv(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("argv stub is a shell script")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done > '" + logPath + "'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "mpv"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func readArgv(t *testing.T, logPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("fake mpv was never executed: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

func TestMPVPlayPassesSubtitleLanguage(t *testing.T) {
	log := fakeMPVArgv(t)
	p := New("mpv", "english")
	p.(SubtitleLanguageSetter).SetSubtitleLanguage("english")
	_, _ = p.Play(&media.Stream{URL: "http://127.0.0.1:1/x.m3u8"}, "t", 0, nil)

	argv := readArgv(t, log)
	found := false
	for _, a := range argv {
		if a == "--slang=eng,en,english" {
			found = true
		}
	}
	if !found {
		t.Errorf("--slang not passed to mpv; argv: %q", argv)
	}
}

func TestMPVPlayWithoutSubtitleLanguageSetsNoSlang(t *testing.T) {
	log := fakeMPVArgv(t)
	_, _ = New("mpv", "english").Play(&media.Stream{URL: "http://127.0.0.1:1/x.m3u8"}, "t", 0, nil)
	for _, a := range readArgv(t, log) {
		if strings.HasPrefix(a, "--slang") {
			t.Errorf("mpv got %q with no subtitle language set", a)
		}
	}
}

func TestMPVPlayPassesEachStreamSubtitleAsOneArgument(t *testing.T) {
	log := fakeMPVArgv(t)
	hostile := []string{
		"https://x/a b,c.vtt",
		"--script=/tmp/evil.lua",
		"https://x/d.vtt\n--script=/tmp/evil.lua",
	}
	var subs []media.Subtitle
	for _, u := range hostile {
		subs = append(subs, media.Subtitle{Language: "English", URL: u})
	}
	_, _ = New("mpv", "").Play(&media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: subs}, "t", 0, nil)

	argv := readArgv(t, log)
	var subArgs []string
	for _, a := range argv {
		if strings.HasPrefix(a, "--script") {
			t.Errorf("a subtitle URL became its own mpv flag: %q", a)
		}
		if strings.HasPrefix(a, "--sub-file=") {
			subArgs = append(subArgs, strings.TrimPrefix(a, "--sub-file="))
		}
	}
	if len(subArgs) != len(hostile) {
		t.Fatalf("mpv got %d --sub-file args, want %d; argv: %q", len(subArgs), len(hostile), argv)
	}
	for i := range hostile {
		if subArgs[i] != hostile[i] {
			t.Errorf("--sub-file[%d] = %q, want %q", i, subArgs[i], hostile[i])
		}
	}
}
