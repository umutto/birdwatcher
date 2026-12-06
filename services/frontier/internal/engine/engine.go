// Package engine implements the BFS URL queue, deduplication and politeness engine.
package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/umutto/birdwatcher/services/frontier/internal/config"
)

// ErrJobAlreadyExists indicates that a crawl job with the given ID is already registered.
var ErrJobAlreadyExists = errors.New("job already exists")

// ErrJobNotFound indicates that no active crawl job exists for the given ID.
var ErrJobNotFound = errors.New("job not found")

const (
	// defaultRetryDelay is how long Run waits before retrying after a dispatch error.
	defaultRetryDelay = 250 * time.Millisecond

	// defaultInflightTimeout is how long a dispatched URL may remain inflight before expiring.
	defaultInflightTimeout = 5 * time.Minute

	// defaultCleanupTimeout bounds compensating rollback and cleanup Valkey calls during shutdown.
	defaultCleanupTimeout = 5 * time.Second
)

// Publisher publishes crawl task events to the messaging transport.
type Publisher interface {
	PublishFetch(ctx context.Context, jobID, targetURL string, depth int32) error
	PublishJobCompleted(ctx context.Context, jobID, errMsg string) error
}

// Engine coordinates crawl jobs, URL deduplication, and politeness scheduling.
type Engine struct {
	log             *slog.Logger
	publisher       Publisher
	store           Store
	inflightTimeout time.Duration

	notify  chan struct{}
	mu      sync.Mutex
	limiter *PolitenessLimiter
}

// claimedItem pairs a popped queue item with its target host for publishing and rollback.
type claimedItem struct {
	item Item
	host string
}

// expiredJob tracks a job ready to publish completion after its inflight URLs expired.
type expiredJob struct {
	id         string
	dispatched int32
}

// New creates an initialized crawl Engine.
func New(log *slog.Logger, cfg config.CrawlConfig, store Store, publisher Publisher) *Engine {
	return &Engine{
		log:             log,
		publisher:       publisher,
		store:           store,
		inflightTimeout: defaultInflightTimeout,
		notify:          make(chan struct{}, 1),
		limiter:         NewPolitenessLimiter(cfg.HostDelay, int(cfg.MaxInflightPerHost)),
	}
}

// StartJob validates the root URL, registers job state, records the root as visited, and enqueues it.
func (e *Engine) StartJob(ctx context.Context, jobID, rootURL string, maxDepth, maxPages int32) error {
	normalizedURL, err := NormalizeURL(rootURL)
	if err != nil {
		return fmt.Errorf("normalize root url %q: %w", rootURL, err)
	}

	parsed, err := url.Parse(normalizedURL)
	if err != nil {
		return fmt.Errorf("parse root url %q: %w", normalizedURL, err)
	}

	job := JobState{
		ID:       jobID,
		Host:     parsed.Host,
		MaxDepth: maxDepth,
		MaxPages: maxPages,
		Inflight: make(map[string]time.Time),
	}
	if err := e.store.CreateJob(ctx, job); err != nil {
		return fmt.Errorf("create job: %w", err)
	}

	if err := e.store.EnqueueNew(ctx, jobID, Item{JobID: jobID, URL: normalizedURL, Depth: 0}); err != nil {
		e.cleanupJob(ctx, jobID)
		return fmt.Errorf("enqueue root item: %w", err)
	}

	e.signal()
	return nil
}

// HandleDiscoveredURLs filters discovered links, deduplicates them against Store,
// pushes new URLs to the queue, and checks for job completion.
func (e *Engine) HandleDiscoveredURLs(
	ctx context.Context,
	jobID,
	parentURL string,
	parentDepth int32,
	discoveredURLs []string,
) error {
	e.mu.Lock()
	job, err := e.store.GetJob(ctx, jobID)
	if err != nil {
		e.mu.Unlock()
		return fmt.Errorf("get job: %w", err)
	}

	if job.Completing {
		e.mu.Unlock()
		return nil
	}

	_, active := job.Inflight[parentURL]
	if !active && len(job.Inflight) > 0 {
		e.mu.Unlock()
		return nil
	}

	atLimit := !active || job.Dispatched >= job.MaxPages || parentDepth+1 > job.MaxDepth
	host := job.Host
	e.mu.Unlock()

	if !atLimit {
		candidates := make([]Item, 0, len(discoveredURLs))
		for _, raw := range discoveredURLs {
			valid, err := validateDiscoveredURL(raw, host)
			if err != nil {
				e.log.DebugContext(
					ctx,
					"skipping invalid url",
					slog.String("parent_url", parentURL),
					slog.String("url", raw),
					slog.Any("error", err),
				)
				continue
			}

			candidates = append(candidates, Item{JobID: jobID, URL: valid, Depth: parentDepth + 1})
		}

		if len(candidates) > 0 {
			if err := e.store.EnqueueNew(ctx, jobID, candidates...); err != nil {
				return fmt.Errorf("enqueue new items: %w", err)
			}
		}
	}

	dispatched, done, err := e.finishInflight(ctx, jobID, host, parentURL)
	if err != nil {
		return fmt.Errorf("finish inflight: %w", err)
	}
	if !done {
		return nil
	}

	if err := e.publisher.PublishJobCompleted(ctx, jobID, ""); err != nil {
		return fmt.Errorf("publish job completed: %w", err)
	}
	e.cleanupJob(ctx, jobID)
	e.log.InfoContext(
		ctx,
		"finished crawl job",
		slog.String("job_id", jobID),
		slog.String("status", "completed"),
		slog.Int("pages_dispatched", int(dispatched)),
	)
	return nil
}

// HandlePageFetchFailed releases inflight capacity for a failed URL and completes or fails the job when no work remains.
func (e *Engine) HandlePageFetchFailed(
	ctx context.Context,
	jobID,
	failedURL string,
	depth int32,
	reason string,
) error {
	e.mu.Lock()
	job, err := e.store.GetJob(ctx, jobID)
	if err != nil {
		e.mu.Unlock()
		return fmt.Errorf("get job: %w", err)
	}

	if job.Completing {
		e.mu.Unlock()
		return nil
	}

	if _, active := job.Inflight[failedURL]; !active && len(job.Inflight) > 0 {
		e.mu.Unlock()
		return nil
	}

	host := job.Host
	e.mu.Unlock()

	e.log.WarnContext(
		ctx,
		"page fetch failed",
		slog.String("job_id", jobID),
		slog.String("url", failedURL),
		slog.Int("depth", int(depth)),
		slog.String("reason", reason),
	)

	dispatched, done, err := e.finishInflight(ctx, jobID, host, failedURL)
	if err != nil {
		return fmt.Errorf("finish inflight: %w", err)
	}
	if !done {
		return nil
	}

	errMsg := ""
	status := "completed"
	if depth == 0 {
		errMsg = cmp.Or(reason, "root page fetch failed")
		status = "failed"
	}

	if err := e.publisher.PublishJobCompleted(ctx, jobID, errMsg); err != nil {
		return fmt.Errorf("publish job completed: %w", err)
	}
	e.cleanupJob(ctx, jobID)
	e.log.InfoContext(
		ctx,
		"finished crawl job",
		slog.String("job_id", jobID),
		slog.String("status", status),
		slog.Int("pages_dispatched", int(dispatched)),
	)
	return nil
}

// Run dispatches queued crawl URLs on demand using notify signals and politeness timers until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	var (
		timer   *time.Timer
		timerCh <-chan time.Time
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	e.restoreLimiter(ctx)
	e.signal()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-e.notify:
		case <-timerCh:
			timerCh = nil
		}

		var nextDelay time.Duration
		if err := e.expireInflight(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			e.log.WarnContext(ctx, "expire inflight failed", slog.Any("error", err))
			nextDelay = defaultRetryDelay
		} else {
			for {
				if ctx.Err() != nil {
					return ctx.Err()
				}

				dispatched, delay, err := e.dispatchNext(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					e.log.WarnContext(ctx, "dispatch failed", slog.Any("error", err))
					nextDelay = defaultRetryDelay
					break
				}
				if !dispatched {
					nextDelay = delay
					break
				}
			}
		}

		if nextDelay > 0 {
			if timer == nil {
				timer = time.NewTimer(nextDelay)
			} else {
				timer.Reset(nextDelay)
			}
			timerCh = timer.C
		} else if timer != nil {
			timer.Stop()
			timerCh = nil
		}
	}
}

// restoreLimiter seeds per-host inflight counts from persisted active jobs on startup.
func (e *Engine) restoreLimiter(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()

	jobs, err := e.store.ListJobs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log.WarnContext(ctx, "restore limiter", slog.Any("error", err))
		}
		return
	}

	perHost := make(map[string]int)
	for _, job := range jobs {
		perHost[job.Host] += len(job.Inflight)
	}
	for host, count := range perHost {
		e.limiter.Restore(host, count)
	}
}

// signal wakes the dispatch loop without blocking if a wakeup is already pending.
func (e *Engine) signal() {
	select {
	case e.notify <- struct{}{}:
	default:
	}
}

// validateDiscoveredURL normalizes a candidate link and verifies it matches the target job host.
func validateDiscoveredURL(rawURL, jobHost string) (string, error) {
	normalized, err := NormalizeURL(rawURL)
	if err != nil {
		return "", fmt.Errorf("normalize url: %w", err)
	}

	parsed, err := url.Parse(normalized)
	if err != nil {
		return "", fmt.Errorf("parse url: %w", err)
	}
	if parsed.Host != jobHost {
		return "", errors.New("external host")
	}

	return normalized, nil
}

// dispatchNext finds a ready job, claims its next URL candidate, and publishes a fetch task.
// When no job can dispatch immediately, nextDelay reports the shortest remaining host cooldown.
func (e *Engine) dispatchNext(ctx context.Context) (dispatched bool, nextDelay time.Duration, err error) {
	claimed, nextDelay, err := e.claimNext(ctx)
	if err != nil {
		return false, 0, err
	}
	if claimed == nil {
		return false, nextDelay, nil
	}

	if err = e.publisher.PublishFetch(ctx, claimed.item.JobID, claimed.item.URL, claimed.item.Depth); err != nil {
		e.rollbackDispatch(ctx, claimed.item, claimed.host)
		return false, 0, fmt.Errorf("publish fetch: %w", err)
	}

	return true, 0, nil
}

// claimNext locks the engine, finds a ready job, pops its next URL, and marks it inflight.
// If no job can dispatch immediately, claimed is nil and nextDelay reports the shortest remaining host cooldown.
func (e *Engine) claimNext(ctx context.Context) (claimed *claimedItem, nextDelay time.Duration, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	jobs, err := e.store.ListJobs(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list jobs: %w", err)
	}

	for _, job := range jobs {
		if job.Completing {
			continue
		}

		for _, startedAt := range job.Inflight {
			remaining := e.inflightTimeout - time.Since(startedAt)
			if remaining <= 0 {
				remaining = time.Millisecond
			}
			if nextDelay == 0 || remaining < nextDelay {
				nextDelay = remaining
			}
		}

		if job.Dispatched >= job.MaxPages {
			continue
		}

		hasQueued, err := e.store.HasQueued(ctx, job.ID)
		if err != nil {
			return nil, 0, fmt.Errorf("check queued: %w", err)
		}
		if !hasQueued {
			continue
		}

		allowed, remaining := e.limiter.Acquire(job.Host)
		if !allowed {
			if remaining > 0 && (nextDelay == 0 || remaining < nextDelay) {
				nextDelay = remaining
			}
			continue
		}

		popped, ok, err := e.store.PopItem(ctx, job.ID)
		if err != nil {
			e.limiter.Release(job.Host)
			return nil, 0, fmt.Errorf("pop item: %w", err)
		}
		if !ok {
			e.limiter.Release(job.Host)
			continue
		}

		job.Dispatched++
		job.Inflight[popped.URL] = time.Now()
		if err = e.store.SaveJob(ctx, job); err != nil {
			rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCleanupTimeout)
			defer cancel()

			if requeueErr := e.store.RequeueItem(rollbackCtx, job.ID, popped); requeueErr != nil {
				e.log.WarnContext(rollbackCtx, "rollback requeue item", slog.String("job_id", job.ID), slog.Any("error", requeueErr))
			}
			e.limiter.Release(job.Host)
			return nil, 0, fmt.Errorf("save job: %w", err)
		}

		return &claimedItem{item: popped, host: job.Host}, 0, nil
	}

	return nil, nextDelay, nil
}

// rollbackDispatch reverts a claimed item's job counters, re-queues it, and releases its host slot.
func (e *Engine) rollbackDispatch(ctx context.Context, item Item, host string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCleanupTimeout)
	defer cancel()

	j, err := e.store.GetJob(rollbackCtx, item.JobID)
	if err != nil {
		e.log.WarnContext(rollbackCtx, "rollback get job", slog.String("job_id", item.JobID), slog.Any("error", err))
		return
	}

	if _, active := j.Inflight[item.URL]; !active {
		return
	}

	j.Dispatched--
	delete(j.Inflight, item.URL)
	if saveErr := e.store.SaveJob(rollbackCtx, j); saveErr != nil {
		e.log.WarnContext(rollbackCtx, "rollback save job", slog.String("job_id", item.JobID), slog.Any("error", saveErr))
		return
	}
	e.limiter.Release(host)

	if requeueErr := e.store.RequeueItem(rollbackCtx, item.JobID, item); requeueErr != nil {
		e.log.WarnContext(rollbackCtx, "rollback requeue item", slog.String("job_id", item.JobID), slog.Any("error", requeueErr))
	}
}

// finishInflight removes targetURL from the job's inflight set, releases the host limiter,
// and reports whether all work for the job is complete.
func (e *Engine) finishInflight(ctx context.Context, jobID, host, targetURL string) (dispatched int32, done bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	job, err := e.store.GetJob(ctx, jobID)
	if errors.Is(err, ErrJobNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("get job: %w", err)
	}
	if job.Completing {
		return 0, false, nil
	}

	if _, active := job.Inflight[targetURL]; active {
		delete(job.Inflight, targetURL)
		if err = e.store.SaveJob(ctx, job); err != nil {
			return 0, false, fmt.Errorf("save job: %w", err)
		}

		e.limiter.Release(host)
		e.signal()
	}

	if len(job.Inflight) > 0 {
		return 0, false, nil
	}

	if job.Dispatched < job.MaxPages {
		hasQueued, err := e.store.HasQueued(ctx, jobID)
		if err != nil {
			return 0, false, fmt.Errorf("check queued: %w", err)
		}
		if hasQueued {
			return 0, false, nil
		}
	}

	return job.Dispatched, true, nil
}

// expireInflight clears timed-out inflight URLs and completes jobs with no remaining work.
func (e *Engine) expireInflight(ctx context.Context) error {
	completed, err := e.clearExpiredInflight(ctx)
	if err != nil {
		return err
	}

	for _, job := range completed {
		if err := e.publisher.PublishJobCompleted(ctx, job.id, ""); err != nil {
			return fmt.Errorf("publish job completed: %w", err)
		}
		e.cleanupJob(ctx, job.id)
		e.log.InfoContext(
			ctx,
			"finished crawl job",
			slog.String("job_id", job.id),
			slog.String("status", "completed"),
			slog.Int("pages_dispatched", int(job.dispatched)),
		)
	}

	return nil
}

// clearExpiredInflight inspects active jobs under lock, persists expirations, releases limiter slots,
// and returns jobs ready to complete.
func (e *Engine) clearExpiredInflight(ctx context.Context) ([]expiredJob, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	jobs, err := e.store.ListJobs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}

	var completed []expiredJob
	for _, job := range jobs {
		if job.Completing {
			completed = append(completed, expiredJob{
				id:         job.ID,
				dispatched: job.Dispatched,
			})
			continue
		}

		var expired []string
		for u, startedAt := range job.Inflight {
			if time.Since(startedAt) >= e.inflightTimeout {
				expired = append(expired, u)
			}
		}
		if len(expired) == 0 {
			continue
		}

		for _, u := range expired {
			delete(job.Inflight, u)
			e.log.WarnContext(ctx, "inflight url expired", slog.String("job_id", job.ID), slog.String("url", u))
		}

		done := len(job.Inflight) == 0 && job.Dispatched >= job.MaxPages
		if len(job.Inflight) == 0 && !done {
			hasQueued, err := e.store.HasQueued(ctx, job.ID)
			if err != nil {
				return nil, fmt.Errorf("check queued: %w", err)
			}
			done = !hasQueued
		}

		if done {
			job.Completing = true
		}

		if err := e.store.SaveJob(ctx, job); err != nil {
			return nil, fmt.Errorf("save job: %w", err)
		}
		for range expired {
			e.limiter.Release(job.Host)
		}

		if done {
			completed = append(completed, expiredJob{
				id:         job.ID,
				dispatched: job.Dispatched,
			})
		}
	}

	return completed, nil
}

// cleanupJob removes all persisted state for a job.
func (e *Engine) cleanupJob(ctx context.Context, jobID string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCleanupTimeout)
	defer cancel()

	if err := e.store.DeleteJob(cleanupCtx, jobID); err != nil {
		e.log.WarnContext(cleanupCtx, "delete job", slog.String("job_id", jobID), slog.Any("error", err))
	}
}
