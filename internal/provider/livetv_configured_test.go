package provider

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNewLiveTVWithConfiguredReadsOnlyConfiguredLocalFiles(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "mine.m3u")
	writeFile(t, mine, "#EXTM3U\n#EXTINF:-1,Mine\nhttp://example.invalid/1.m3u8\n")
	other := filepath.Join(dir, "secret.m3u")
	writeFile(t, other, "#EXTM3U\n#EXTINF:-1,Secret\nhttp://example.invalid/2.m3u8\n")
	fileURL := "file://" + filepath.ToSlash(other)

	p := NewLiveTVWithConfigured([]string{mine, other, fileURL}, []string{mine})
	if err := p.LoadContext(context.Background()); err != nil {
		t.Fatalf("LoadContext: %v", err)
	}
	var names []string
	for _, ch := range p.AllChannels() {
		names = append(names, ch.Name)
	}
	if !reflect.DeepEqual(names, []string{"Mine"}) {
		t.Fatalf("channels = %v, want only the configured file's", names)
	}
	if failed := p.FailedSources(); !reflect.DeepEqual(failed, []string{other, fileURL}) {
		t.Fatalf("FailedSources() = %v, want %v", failed, []string{other, fileURL})
	}
}
