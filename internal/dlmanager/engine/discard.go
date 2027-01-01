package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"

	"lobster/internal/safefile"
)

var savedInPartsDir = regexp.MustCompile(`^(seg_\d{5,}\.ts|concat\.txt|\.(seg_\d{5,}\.ts|concat\.txt)\.[0-9a-f]{16}\.stage)$`)

// WithOutputLocked runs fn while no download writes outputPath, waiting for
// one that is stopping as the engines do. It returns safefile.ErrInUse,
// without running fn, when one keeps writing it.
func WithOutputLocked(ctx context.Context, outputPath string, fn func(*safefile.OutputLock) error) error {
	lock, err := lockOutput(ctx, outputPath)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	return fn(lock)
}

// DiscardParts removes what the engines saved of an unfinished download of
// outputPath, not outputPath itself. It follows no links and leaves files the
// engines did not save. Call it from WithOutputLocked.
func DiscardParts(outputPath string) error {
	if err := safefile.Discard(outputPath, ".part"); err != nil && !safefile.Refused(err) {
		return fmt.Errorf("discarding part file: %w", err)
	}
	if err := discardPartsDir(outputPath + ".parts"); err != nil {
		return fmt.Errorf("discarding saved segments: %w", err)
	}
	return nil
}

func discardPartsDir(partsDir string) error {
	named, err := os.Lstat(partsDir)
	if errors.Is(err, fs.ErrNotExist) || isNameTooLong(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !named.IsDir() {
		return nil
	}
	left, err := removeSaved(partsDir, named)
	if err != nil || left {
		return err
	}
	return os.Remove(partsDir)
}

func removeSaved(partsDir string, named fs.FileInfo) (left bool, err error) {
	root, err := os.OpenRoot(partsDir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil {
		return false, err
	}
	if !os.SameFile(named, opened) {
		return true, nil
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !savedInPartsDir.MatchString(entry.Name()) {
			left = true
			continue
		}
		if err := root.Remove(entry.Name()); err != nil {
			return false, err
		}
	}
	return left, nil
}
