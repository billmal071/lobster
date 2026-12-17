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
