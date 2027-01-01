package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lobster/internal/safefile"
)

func writeFile(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertAbsent(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s is still there (err %v)", name, err)
	}
}

func TestDiscardPartsRemovesTheFilesTheEnginesSave(t *testing.T) {
	out := filepath.Join(t.TempDir(), "film.mkv")
	writeFile(t, out, "finished")
	writeFile(t, out+".part", "x")
	for _, name := range []string{"seg_00000.ts", "seg_123456.ts", "concat.txt", ".seg_00001.ts.0123456789abcdef.stage"} {
		writeFile(t, filepath.Join(out+".parts", name), "x")
	}
	if err := DiscardParts(out); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, out+".part")
	assertAbsent(t, out+".parts")
	assertOutput(t, out, "finished")
}

func TestDiscardPartsWithNothingSaved(t *testing.T) {
	out := filepath.Join(t.TempDir(), "film.mkv")
	if err := DiscardParts(out); err != nil {
		t.Errorf("no parts: %v", err)
	}
	if err := os.Mkdir(out+".parts", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := DiscardParts(out); err != nil {
		t.Errorf("empty parts directory: %v", err)
	}
	assertAbsent(t, out+".parts")
}

func TestDiscardPartsKeepsFilesInThePartsDirectoryTheEnginesDidNotSave(t *testing.T) {
	out := filepath.Join(t.TempDir(), "film.mkv")
	parts := out + ".parts"
	writeFile(t, filepath.Join(parts, "seg_00000.ts"), "x")
	kept := []string{"other.mkv", "seg_00001.ts.bak", "my seg_00001.ts", filepath.Join("seg_00002.ts", "inside")}
	for _, name := range kept {
		writeFile(t, filepath.Join(parts, name), "keep")
	}
	if err := DiscardParts(out); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, filepath.Join(parts, "seg_00000.ts"))
	for _, name := range kept {
		assertOutput(t, filepath.Join(parts, name), "keep")
	}
}

func TestDiscardPartsLeavesARegularFileAtThePartsDirectoryName(t *testing.T) {
	out := filepath.Join(t.TempDir(), "film.mkv")
	writeFile(t, out+".parts", "keep")
	if err := DiscardParts(out); err != nil {
		t.Fatal(err)
	}
	assertOutput(t, out+".parts", "keep")
}

func TestDiscardPartsReportsAPartsNameItCannotLookUp(t *testing.T) {
	if err := discardPartsDir(filepath.Join(t.TempDir(), "film\x00.parts")); err == nil {
		t.Error("no error for a name that cannot be looked up")
	}
}

func TestDiscardPartsFollowsNoLinks(t *testing.T) {
	dir := t.TempDir()
	out, outside := filepath.Join(dir, "film.mkv"), filepath.Join(dir, "outside")
	victim := filepath.Join(outside, "seg_00000.ts")
	writeFile(t, victim, "keep")

	plantSymlink(t, outside, out+".parts")
	plantSymlink(t, victim, out+".part")
	if err := DiscardParts(out); err != nil {
		t.Fatal(err)
	}
	assertOutput(t, victim, "keep")

	if err := os.Remove(out + ".parts"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(out+".parts", 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(out+".parts", "seg_00000.ts")
	plantSymlink(t, victim, link)
	if err := DiscardParts(out); err != nil {
		t.Fatal(err)
	}
	assertOutput(t, victim, "keep")
	if _, err := os.Lstat(link); err != nil {
		t.Errorf("the link the engines did not make is gone: %v", err)
	}
}

func TestWithOutputLockedRunsNothingWhileADownloadHoldsTheOutput(t *testing.T) {
	setLockWait(t, 50*time.Millisecond)
	out := filepath.Join(t.TempDir(), "film.mkv")
	held := holdOutput(t, out)
	ran := false
	run := func(*safefile.OutputLock) error { ran = true; return nil }

	if err := WithOutputLocked(context.Background(), out, run); !errors.Is(err, safefile.ErrInUse) {
		t.Errorf("err %v, want ErrInUse", err)
	}
	if ran {
		t.Error("ran while another download held the output")
	}
	held.Unlock()
	if err := WithOutputLocked(context.Background(), out, run); err != nil || !ran {
		t.Errorf("ran %v, err %v once the output was free", ran, err)
	}
	assertOutputFree(t, out)
}
