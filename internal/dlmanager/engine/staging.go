package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	stagingRoot       = ".lobster-staging"
	tempStagingPrefix = "tmp-"
)

// StagingDir returns the folder that holds job jobID's partial data for outputPath.
func StagingDir(outputPath string, jobID int) string {
	return filepath.Join(filepath.Dir(outputPath), stagingRoot, strconv.Itoa(jobID))
}

func httpPartPath(outputPath string, jobID int) string {
	return filepath.Join(StagingDir(outputPath, jobID), "download.part")
}

// removeStaging deletes dir only when it is a staging folder this package
// creates. It leaves the shared staging root, which another download may be
// creating its own folder in at the same moment.
func removeStaging(dir string) error {
	root := filepath.Dir(dir)
	if filepath.Base(root) != stagingRoot || !isStagingName(filepath.Base(dir)) {
		return fmt.Errorf("refusing to remove %s: not a job staging folder", dir)
	}
	return os.RemoveAll(dir)
}

func isStagingName(name string) bool {
	if strings.HasPrefix(name, tempStagingPrefix) && len(name) > len(tempStagingPrefix) {
		return true
	}
	id, err := strconv.Atoi(name)
	return err == nil && id > 0 && strconv.Itoa(id) == name
}

// adoptLegacy moves a partial left by a release that staged beside the output
// into the job's staging, unless the job already has staging of its own.
func adoptLegacy(legacy, target string) error {
	if _, err := os.Lstat(target); err == nil {
		return nil
	}
	if _, err := os.Lstat(legacy); err != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	return os.Rename(legacy, target)
}

// DownloadWithID fetches the stream for job jobID from the start, staging it in the job's own folder.
func (e *HTTPEngine) DownloadWithID(ctx context.Context, jobID int, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	return e.downloadJob(ctx, jobID, streamURL, outputPath, hdr, progressFn, 0)
}

// ResumeWithID continues job jobID from the bytes in its staging folder,
// first adopting a partial an earlier release left at outputPath+".part".
func (e *HTTPEngine) ResumeWithID(ctx context.Context, jobID int, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	if jobID <= 0 {
		return fmt.Errorf("invalid download id %d", jobID)
	}
	partPath := httpPartPath(outputPath, jobID)
	if err := adoptLegacy(outputPath+".part", partPath); err != nil {
		return fmt.Errorf("adopting partial download: %w", err)
	}
	var offset int64
	if info, err := os.Stat(partPath); err == nil {
		offset = info.Size()
	}
	return e.downloadJob(ctx, jobID, streamURL, outputPath, hdr, progressFn, offset)
}

func (e *HTTPEngine) downloadJob(ctx context.Context, jobID int, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, offset int64) error {
	if jobID <= 0 {
		return fmt.Errorf("invalid download id %d", jobID)
	}
	if err := e.download(ctx, streamURL, httpPartPath(outputPath, jobID), outputPath, hdr, progressFn, offset); err != nil {
		return err
	}
	removeStaging(StagingDir(outputPath, jobID))
	return nil
}

// RemoveJobStaging deletes job jobID's staging folder for outputPath.
func RemoveJobStaging(outputPath string, jobID int) error {
	return removeStaging(StagingDir(outputPath, jobID))
}
