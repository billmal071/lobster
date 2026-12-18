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

// Job names one download: its id in the queue database whose instance id is Queue.
type Job struct {
	Queue string
	ID    int
}

func (j Job) valid() error {
	if j.ID <= 0 || !isQueueID(j.Queue) {
		return fmt.Errorf("invalid download %q #%d", j.Queue, j.ID)
	}
	return nil
}

func (j Job) stagingName() string {
	return j.Queue + "-" + strconv.Itoa(j.ID)
}

// StagingDir returns the folder that holds job's partial data for outputPath.
func StagingDir(outputPath string, job Job) string {
	return filepath.Join(filepath.Dir(outputPath), stagingRoot, job.stagingName())
}

func httpPartPath(outputPath string, job Job) string {
	return filepath.Join(StagingDir(outputPath, job), "download.part")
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
	queue, idText, ok := strings.Cut(name, "-")
	if !ok || !isQueueID(queue) {
		return false
	}
	id, err := strconv.Atoi(idText)
	return err == nil && id > 0 && strconv.Itoa(id) == idText
}

func isQueueID(s string) bool {
	if len(s) != 16 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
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

// DownloadWithID fetches the stream for job from the start, staging it in the job's own folder.
func (e *HTTPEngine) DownloadWithID(ctx context.Context, job Job, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	return e.downloadJob(ctx, job, streamURL, outputPath, hdr, progressFn, 0)
}

// ResumeWithID continues job from the bytes in its staging folder,
// first adopting a partial an earlier release left at outputPath+".part".
func (e *HTTPEngine) ResumeWithID(ctx context.Context, job Job, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	if err := job.valid(); err != nil {
		return err
	}
	partPath := httpPartPath(outputPath, job)
	if err := adoptLegacy(outputPath+".part", partPath); err != nil {
		return fmt.Errorf("adopting partial download: %w", err)
	}
	var offset int64
	if info, err := os.Stat(partPath); err == nil {
		offset = info.Size()
	}
	return e.downloadJob(ctx, job, streamURL, outputPath, hdr, progressFn, offset)
}

func (e *HTTPEngine) downloadJob(ctx context.Context, job Job, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, offset int64) error {
	if err := job.valid(); err != nil {
		return err
	}
	if err := e.download(ctx, streamURL, httpPartPath(outputPath, job), outputPath, hdr, progressFn, offset); err != nil {
		return err
	}
	removeStaging(StagingDir(outputPath, job))
	return nil
}

// RemoveJobStaging deletes job's staging folder for outputPath.
func RemoveJobStaging(outputPath string, job Job) error {
	if err := job.valid(); err != nil {
		return err
	}
	return removeStaging(StagingDir(outputPath, job))
}
