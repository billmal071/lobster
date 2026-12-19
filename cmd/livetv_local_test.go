package cmd

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"lobster/internal/config"
)

func TestAgentLiveTVReadsOnlyConfiguredLocalPlaylists(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "mine.m3u")
	other := filepath.Join(dir, "other.m3u")
	for path, name := range map[string]string{mine: "Mine", other: "Other"} {
		if err := os.WriteFile(path, []byte("#EXTM3U\n#EXTINF:-1,"+name+"\nhttp://example.invalid/1.m3u8\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seedTBCPLCatalog(t, &config.Config{LiveTV: config.LiveTVConfig{Playlists: []string{mine}}}, nil)

	p := agentLiveTV([]string{mine, other})
	if err := p.LoadContext(context.Background()); err != nil {
		t.Fatalf("LoadContext: %v", err)
	}
	var names []string
	for _, ch := range p.AllChannels() {
		names = append(names, ch.Name)
	}
	if !reflect.DeepEqual(names, []string{"Mine"}) {
		t.Fatalf("channels = %v, want only the configured playlist's", names)
	}
}
