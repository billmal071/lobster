// Package dlmanager orchestrates download workers, queue management, and progress reporting.
package dlmanager

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
)

// ProgressUpdate carries download progress from a worker to the TUI.
type ProgressUpdate struct {
	DownloadID    int
	Status        string
	DoneBytes     int64
	TotalBytes    int64
	DoneSegments  int
	TotalSegments int
	Speed         float64 // bytes/sec rolling average
	Error         string
}

// StreamResult holds a resolved stream URL and metadata.
type StreamResult struct {
	URL        string
	StreamType string // "hls" or "http"
	Referer    string
	UserAgent  string
}

// ResolveRequest describes the work a queued download needs a stream for.
// It is a struct rather than a positional list because resolution happens long
// after queueing — often in a later process run — so every field the resolver
// needs to identify the right work must travel on the stored row.
type ResolveRequest struct {
	Title     string
	Year      string // release year; disambiguates same-title works
	MediaID   string
	EpisodeID string
	MediaType string // "movie" or "tv"
	Season    int
	Episode   int

	FromCatalogue bool
}

// StreamResolver resolves a stream URL for a download.
type StreamResolver func(ResolveRequest) (*StreamResult, error)

// Manager coordinates download workers and relays progress.
type Manager struct {
	store        *store.Store
	httpEngine   engine.Engine
	hlsEngine    *engine.HLSEngine
	workers      int
	stallTimeout time.Duration // how long before a stalled download is recovered
	pollRate     time.Duration // how often workers poll for new work
	progress     chan ProgressUpdate
	notify       chan struct{} // signals workers that new work is available
	resolver     StreamResolver

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	active map[int]*attempt

	removeWait time.Duration

	recordOutcome    func(id, attempt int, status, errMsg string) error
	outcomeRetries   int
	outcomeRetryWait time.Duration
	retryTimer       func(time.Duration) <-chan time.Time

	resolveDestination func(id int) (store.Destination, error)
}

type attempt struct {
	cancel  context.CancelFunc
	done    chan struct{}
	stopped atomic.Bool
}

var errAttemptStopped = errors.New("download attempt stopped")

// ErrStillStopping is returned by Remove and Retry while a download's worker has not stopped.
var ErrStillStopping = errors.New("download is still stopping")

// New creates a Manager. Call Start to begin processing.
// stallTimeout controls how long before a stalled download is recovered; 0 defaults to 60s.
func New(s *store.Store, httpEng engine.Engine, hlsEng *engine.HLSEngine, workers int, stallTimeout time.Duration) *Manager {
	if stallTimeout <= 0 {
		stallTimeout = 60 * time.Second
	}
	m := &Manager{
		store:        s,
		httpEngine:   httpEng,
		hlsEngine:    hlsEng,
		workers:      workers,
		stallTimeout: stallTimeout,
		pollRate:     500 * time.Millisecond,
		progress:     make(chan ProgressUpdate, 100),
		notify:       make(chan struct{}, 1),
		active:       make(map[int]*attempt),
		removeWait:   30 * time.Second,

		outcomeRetries:   5,
		outcomeRetryWait: time.Second,
		retryTimer:       time.After,
	}
	m.recordOutcome = s.FinishAttempt
	m.resolveDestination = s.ResolveDestination
	return m
}

// SetResolver sets the stream resolver used to resolve URLs before downloading.
func (m *Manager) SetResolver(r StreamResolver) {
	m.resolver = r
}

// SetPollRate sets how often workers poll for new work (for testing).
func (m *Manager) SetPollRate(d time.Duration) {
	m.pollRate = d
}

// Start launches worker goroutines and recovers stale downloads.
func (m *Manager) Start(ctx context.Context) {
	m.ctx, m.cancel = context.WithCancel(ctx)

	// Recover crashed downloads.
	if recovered, err := m.store.RecoverStale(m.stallTimeout); err == nil {
		for _, d := range recovered {
			m.sendProgress(ProgressUpdate{
				DownloadID: d.ID,
				Status:     "paused",
			})
		}
	}

	for i := 0; i < m.workers; i++ {
		m.wg.Add(1)
		go m.worker()
	}
}

// Stop cancels all downloads and waits for workers to exit.
func (m *Manager) Stop() {
	if m.cancel != nil {
		m.cancel()
	}
	m.wg.Wait()
	close(m.progress)
}

// Progress returns the channel to read progress updates from.
func (m *Manager) Progress() <-chan ProgressUpdate {
	return m.progress
}

// Queue inserts a download into the store and notifies workers. It returns a
// *store.DestinationOwnedError when another unfinished download owns the output path.
func (m *Manager) Queue(d *store.Download) (int, error) {
	if d.Status == "" {
		d.Status = "queued"
	}
	id, err := m.store.InsertDownload(d)
	if err != nil {
		return 0, err
	}
	m.poke()
	return id, nil
}

// Pause cancels the active download and sets status to paused. It returns
// store.ErrNotActive for a download that already completed or failed.
func (m *Manager) Pause(id int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked(id)
	return m.store.PauseDownload(id)
}

// Resume sets a paused download back to queued and notifies workers. It
// returns store.ErrNotPaused for a download that is not paused, the store's
// error when the output path cannot be resolved, and a
// *store.DestinationOwnedError while a download that has not completed or
// failed owns the path or a failed one holding it is still stopping. Unlike
// Retry it does not refuse while its own earlier attempt is stopping; the
// next attempt waits for that one instead.
func (m *Manager) Resume(id int) error {
	dest, err := m.resolveDestination(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.store.ResumeDownload(dest, m.runningLocked); err != nil {
		return err
	}
	m.poke()
	return nil
}

func (m *Manager) runningLocked(id int) bool {
	_, running := m.active[id]
	return running
}

// Cancel aborts a download and marks it failed. It returns store.ErrNotActive
// for a download that already completed or failed, leaving it unchanged.
func (m *Manager) Cancel(id int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked(id)
	return m.store.CancelDownload(id)
}

func (m *Manager) stopLocked(id int) {
	if job, ok := m.active[id]; ok {
		job.cancel()
	}
}

// Retry re-queues a failed download for another attempt, with its stream
// cleared so it is resolved again. It returns the store's error when the
// output path cannot be resolved, a *store.DestinationOwnedError while a
// download that has not completed or failed owns it or a failed one holding
// it is still stopping, and ErrStillStopping while an earlier attempt at it
// has not stopped. The path is resolved before m.mu is taken, so a slow file
// system does not hold up the workers, Pause, Cancel or Remove.
func (m *Manager) Retry(id int) error {
	dest, err := m.resolveDestination(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runningLocked(id) {
		return fmt.Errorf("download %d: %w; try again", id, ErrStillStopping)
	}
	if err := m.store.RetryDownload(dest, m.runningLocked); err != nil {
		return err
	}
	m.poke()
	return nil
}

// Remove cancels a download and waits for its worker to stop, then deletes
// its row. When the worker has not stopped within the manager's wait it
// returns ErrStillStopping and keeps the row, so the output path stays owned
// until Remove is tried again.
func (m *Manager) Remove(id int) error {
	deadline := time.NewTimer(m.removeWait)
	defer deadline.Stop()
	for {
		m.mu.Lock()
		job, running := m.active[id]
		if !running {
			err := m.store.DeleteDownload(id)
			m.mu.Unlock()
			return err
		}
		m.mu.Unlock()

		job.cancel()
		select {
		case <-job.done:
		case <-deadline.C:
			return fmt.Errorf("download %d: %w; try removing it again", id, ErrStillStopping)
		}
	}
}

// Store returns the underlying store for direct queries.
func (m *Manager) Store() *store.Store {
	return m.store
}

func (m *Manager) worker() {
	defer m.wg.Done()

	poll := time.NewTicker(m.pollRate)
	defer poll.Stop()

	for {
		// Atomically claim work.
		dl, err := m.store.ClaimNextQueued()
		if err != nil || dl == nil {
			// No work available, wait for notification or poll.
			select {
			case <-m.ctx.Done():
				return
			case <-m.notify:
				continue
			case <-poll.C:
				continue
			}
		}

		m.processDownload(dl)
		// After completing, poke to wake other workers in case more work queued up.
		m.poke()
	}
}

// processDownload runs one claimed download to a final state, after any earlier attempt at it has stopped, or skips it when the download was paused, cancelled or removed after the claim. It resolves the stream through the resolver when none is stored, saving the result with its Referer and User-Agent, dispatches on the stream type, and records completed or failed only while this attempt still owns the row. A failure after the attempt was stopped, and a success after Pause, Cancel or Remove stopped it, are not recorded; when the manager is stopping, such an attempt leaves a downloading row it still owns paused.
func (m *Manager) processDownload(dl *store.Download) {
	dlCtx, dlCancel := context.WithCancelCause(m.ctx)
	job := &attempt{done: make(chan struct{})}
	job.cancel = func() { job.stopped.Store(true); dlCancel(errAttemptStopped) }
	m.mu.Lock()
	if !m.stillClaimed(dl) {
		m.mu.Unlock()
		dlCancel(nil)
		return
	}
	previous := m.active[dl.ID]
	m.active[dl.ID] = job
	m.mu.Unlock()

	defer func() {
		dlCancel(nil)
		m.mu.Lock()
		if m.active[dl.ID] == job {
			delete(m.active, dl.ID)
		}
		m.mu.Unlock()
		close(job.done)
	}()

	if previous != nil {
		<-previous.done
		if dlCtx.Err() != nil {
			m.mu.Lock()
			m.parkIfStoppingLocked(dl)
			m.mu.Unlock()
			return
		}
	}

	// Already claimed as "downloading" by ClaimNextQueued.
	m.sendProgress(ProgressUpdate{DownloadID: dl.ID, Status: "downloading"})

	// Resolve stream URL if not set.
	if dl.StreamURL == "" && m.resolver != nil {
		m.sendProgress(ProgressUpdate{DownloadID: dl.ID, Status: "resolving"})
		result, err := m.resolver(ResolveRequest{
			Title:     dl.MediaTitle,
			Year:      dl.Year,
			MediaID:   dl.MediaID,
			EpisodeID: dl.EpisodeID,
			MediaType: dl.MediaType,
			Season:    dl.Season,
			Episode:   dl.Episode,

			FromCatalogue: dl.FromCatalogue,
		})
		if err != nil {
			m.finish(dlCtx, job, dl, "failed", err.Error())
			return
		}
		dl.StreamURL = result.URL
		dl.StreamType = result.StreamType
		dl.Referer = result.Referer
		dl.UserAgent = result.UserAgent
		m.store.UpdateStreamInfo(dl.ID, result.URL, result.StreamType, result.Referer, result.UserAgent)
	}

	if dl.StreamURL == "" {
		errMsg := "no stream URL and no resolver configured"
		m.finish(dlCtx, job, dl, "failed", errMsg)
		return
	}

	var dlErr error
	switch dl.StreamType {
	case "http":
		dlErr = m.downloadHTTP(dlCtx, dl)
	case "hls":
		dlErr = m.downloadHLS(dlCtx, dl)
	default:
		dlErr = fmt.Errorf("unknown stream type: %q", dl.StreamType)
	}

	if dlErr != nil {
		m.finish(dlCtx, job, dl, "failed", dlErr.Error())
		return
	}

	m.finish(dlCtx, job, dl, "completed", "")
}

func (m *Manager) stillClaimed(dl *store.Download) bool {
	current, err := m.store.AttemptIsCurrent(dl.ID, dl.Attempt)
	return err == nil && current
}

func (m *Manager) finish(ctx context.Context, job *attempt, dl *store.Download, status, errMsg string) {
	for try := 0; ; try++ {
		if m.tryFinish(ctx, job, dl, status, errMsg) || try == m.outcomeRetries || m.ctx.Err() != nil {
			return
		}
		select {
		case <-m.retryTimer(m.outcomeRetryWait):
		case <-m.ctx.Done():
		}
	}
}

func (m *Manager) tryFinish(ctx context.Context, job *attempt, dl *store.Download, status, errMsg string) (settled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil && (status != "completed" || job.stopped.Load()) {
		m.parkIfStoppingLocked(dl)
		return true
	}
	// m.mu stays held across the write so Pause, Cancel and Remove land wholly before or after it; each try can block them for the store's 5 s busy timeout.
	if err := m.recordOutcome(dl.ID, dl.Attempt, status, errMsg); err != nil {
		return errors.Is(err, store.ErrAttemptOver)
	}
	m.sendProgress(ProgressUpdate{DownloadID: dl.ID, Status: status, Error: errMsg})
	return true
}

func (m *Manager) parkIfStoppingLocked(dl *store.Download) {
	if m.ctx.Err() != nil {
		m.store.FinishAttempt(dl.ID, dl.Attempt, "paused", "")
	}
}

// downloadHTTP downloads dl over the HTTP engine, resuming when bytes were already saved, and records byte progress and speed.
func (m *Manager) downloadHTTP(ctx context.Context, dl *store.Download) error {
	tracker := newSpeedTracker()

	progressFn := func(done, total int64) {
		tracker.record(done)
		m.store.UpdateProgress(dl.ID, done, 0)
		m.sendProgress(ProgressUpdate{
			DownloadID: dl.ID,
			Status:     "downloading",
			DoneBytes:  done,
			TotalBytes: total,
			Speed:      tracker.speed(),
		})
	}

	// Check for existing partial download.
	if dl.DoneBytes > 0 {
		return m.httpEngine.Resume(ctx, dl.StreamURL, dl.OutputPath, engine.Headers{Referer: dl.Referer, UserAgent: dl.UserAgent}, progressFn)
	}
	return m.httpEngine.Download(ctx, dl.StreamURL, dl.OutputPath, engine.Headers{Referer: dl.Referer, UserAgent: dl.UserAgent}, progressFn)
}

// downloadHLS downloads dl over the HLS engine, resuming from the recorded segments when some were already saved, and records segment progress and speed.
func (m *Manager) downloadHLS(ctx context.Context, dl *store.Download) error {
	tracker := newSpeedTracker()

	progressFn := func(doneSegs, totalSegs int64) {
		tracker.record(doneSegs)
		m.store.UpdateProgress(dl.ID, 0, int(doneSegs))
		m.sendProgress(ProgressUpdate{
			DownloadID:    dl.ID,
			Status:        "downloading",
			DoneSegments:  int(doneSegs),
			TotalSegments: int(totalSegs),
			Speed:         tracker.speed(),
		})
	}

	if dl.DoneSegments > 0 {
		return m.hlsEngine.ResumeWithID(ctx, dl.ID, dl.StreamURL, dl.OutputPath, engine.Headers{Referer: dl.Referer, UserAgent: dl.UserAgent}, progressFn)
	}
	return m.hlsEngine.ResumeWithID(ctx, dl.ID, dl.StreamURL, dl.OutputPath, engine.Headers{Referer: dl.Referer, UserAgent: dl.UserAgent}, progressFn)
}

func (m *Manager) sendProgress(p ProgressUpdate) {
	select {
	case m.progress <- p:
	default:
		// Drop update if channel is full to avoid blocking workers.
	}
}

func (m *Manager) poke() {
	// Drain and re-fill to ensure workers see the signal.
	select {
	case <-m.notify:
	default:
	}
	select {
	case m.notify <- struct{}{}:
	default:
	}
}

// speedTracker computes a rolling average speed over recent samples.
type speedTracker struct {
	mu      sync.Mutex
	samples []speedSample
}

type speedSample struct {
	at    time.Time
	value int64
}

func newSpeedTracker() *speedTracker {
	return &speedTracker{}
}

func (s *speedTracker) record(value int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.samples = append(s.samples, speedSample{at: now, value: value})

	// Keep only last 5 seconds of samples.
	cutoff := now.Add(-5 * time.Second)
	start := 0
	for start < len(s.samples) && s.samples[start].at.Before(cutoff) {
		start++
	}
	if start > 0 && start < len(s.samples) {
		s.samples = s.samples[start:]
	}
}

func (s *speedTracker) speed() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.samples) < 2 {
		return 0
	}
	first := s.samples[0]
	last := s.samples[len(s.samples)-1]
	elapsed := last.at.Sub(first.at).Seconds()
	if elapsed <= 0 {
		return 0
	}
	return float64(last.value-first.value) / elapsed
}
