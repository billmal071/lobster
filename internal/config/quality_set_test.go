package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func loadWithFile(t *testing.T, content *string) *Config {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", dir)
	} else {
		t.Setenv("XDG_CONFIG_HOME", dir)
	}
	if content != nil {
		if err := os.MkdirAll(filepath.Join(dir, "lobster"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "lobster", "config.toml"), []byte(*content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestLoadRecordsWhetherTheFileSetsQuality(t *testing.T) {
	set, unset := `quality = "1080"`+"\n", `player = "mpv"`+"\n"
	cases := []struct {
		name    string
		content *string
		want    bool
	}{
		{"file sets quality", &set, true},
		{"file without quality", &unset, false},
		{"no file", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadWithFile(t, tc.content)
			if cfg.Quality != "1080" {
				t.Fatalf("Quality = %q, want 1080", cfg.Quality)
			}
			if cfg.QualitySet != tc.want {
				t.Fatalf("QualitySet = %v, want %v", cfg.QualitySet, tc.want)
			}
		})
	}
}

func loadFileErr(t *testing.T, content string) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", dir)
	} else {
		t.Setenv("XDG_CONFIG_HOME", dir)
	}
	if err := os.MkdirAll(filepath.Join(dir, "lobster"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lobster", "config.toml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load()
}

func TestLoadQualitySetMatchesKeysTheDecoderAccepts(t *testing.T) {
	cases := []struct {
		name        string
		content     string
		wantQuality string
		wantSet     bool
	}{
		{"lower case", "quality = \"720\"\n", "720", true},
		{"title case", "Quality = \"720\"\n", "720", true},
		{"upper case", "QUALITY = \"720\"\n", "720", true},
		{"quoted key", "\"quality\" = \"720\"\n", "720", true},
		{"quoted upper key", "\"QUALITY\" = \"720\"\n", "720", true},
		{"literal quoted key", "'Quality' = \"720\"\n", "720", true},
		{"two spellings of the key", "quality = \"720\"\nQuality = \"720\"\n", "720", true},
		{"commented out", "# quality = \"720\"\nplayer = \"mpv\"\n", "1080", false},
		{"inside a table", "[extra]\nquality = \"720\"\n", "1080", false},
		{"inside a table, upper case", "[extra]\nQUALITY = \"720\"\n", "1080", false},
		{"dotted key ending in quality", "extra.quality = \"720\"\n", "1080", false},
		{"quoted key containing a dot", "\"quality.x\" = \"720\"\n", "1080", false},
		{"longer key with the same prefix", "qualityx = \"720\"\n", "1080", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := loadFileErr(t, tc.content)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Quality != tc.wantQuality {
				t.Fatalf("Quality = %q, want %q", cfg.Quality, tc.wantQuality)
			}
			if cfg.QualitySet != tc.wantSet {
				t.Fatalf("QualitySet = %v, want %v", cfg.QualitySet, tc.wantSet)
			}
		})
	}
}

func TestLoadRejectsBadQualityValuesWhateverTheKeyCase(t *testing.T) {
	cases := []struct{ name, content string }{
		{"empty value", "Quality = \"\"\n"},
		{"wrong type", "QUALITY = 720\n"},
		{"duplicate key", "quality = \"720\"\nquality = \"480\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadFileErr(t, tc.content); err == nil {
				t.Fatal("Load succeeded, want an error")
			}
		})
	}
}
