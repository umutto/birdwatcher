package engine_test

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/umutto/birdwatcher/services/frontier/internal/config"
	"github.com/umutto/birdwatcher/services/frontier/internal/engine"
)

// fetchRecord captures arguments passed to PublishFetch.
type fetchRecord struct {
	jobID string
	url   string
	depth int32
}

// mockPublisher records publishing events in memory for test verification.
type mockPublisher struct {
	mu            sync.Mutex
	fetchErr      error
	completeErr   error
	fetches       []fetchRecord
	fetchedCh     chan fetchRecord
	completed     []string
	completedMsgs map[string]string
}

func newMockPublisher() *mockPublisher {
	return &mockPublisher{
		fetchedCh:     make(chan fetchRecord, 16),
		completedMsgs: make(map[string]string),
	}
}

func (m *mockPublisher) PublishFetch(_ context.Context, jobID, targetURL string, depth int32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fetchErr != nil {
		return m.fetchErr
	}
	rec := fetchRecord{jobID: jobID, url: targetURL, depth: depth}
	m.fetches = append(m.fetches, rec)
	select {
	case m.fetchedCh <- rec:
	default:
	}
	return nil
}

func (m *mockPublisher) PublishJobCompleted(_ context.Context, jobID, errMsg string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.completeErr != nil {
		return m.completeErr
	}
	m.completed = append(m.completed, jobID)
	m.completedMsgs[jobID] = errMsg
	return nil
}

// mockStore implements engine.Store in memory for unit testing.
type mockStore struct {
	mu      sync.Mutex
	jobs    map[string]engine.JobState
	queues  map[string][]engine.Item
	visited map[string]map[string]struct{}
}

func newMockStore() *mockStore {
	return &mockStore{
		jobs:    make(map[string]engine.JobState),
		queues:  make(map[string][]engine.Item),
		visited: make(map[string]map[string]struct{}),
	}
}

func cloneJob(job engine.JobState) engine.JobState {
	inflight := make(map[string]time.Time, len(job.Inflight))
	maps.Copy(inflight, job.Inflight)
	job.Inflight = inflight
	return job
}

func (m *mockStore) CreateJob(_ context.Context, job engine.JobState) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.jobs[job.ID]; exists {
		return engine.ErrJobAlreadyExists
	}
	m.jobs[job.ID] = cloneJob(job)
	return nil
}

func (m *mockStore) GetJob(_ context.Context, jobID string) (engine.JobState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	job, ok := m.jobs[jobID]
	if !ok {
		return engine.JobState{}, engine.ErrJobNotFound
	}
	return cloneJob(job), nil
}

func (m *mockStore) SaveJob(_ context.Context, job engine.JobState) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.jobs[job.ID] = cloneJob(job)
	return nil
}

func (m *mockStore) ListJobs(_ context.Context) ([]engine.JobState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	jobs := make([]engine.JobState, 0, len(m.jobs))
	for _, job := range m.jobs {
		jobs = append(jobs, cloneJob(job))
	}
	slices.SortFunc(jobs, func(a, b engine.JobState) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return jobs, nil
}

func (m *mockStore) DeleteJob(_ context.Context, jobID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.jobs, jobID)
	delete(m.queues, jobID)
	delete(m.visited, jobID)
	return nil
}

func (m *mockStore) EnqueueNew(_ context.Context, jobID string, items ...engine.Item) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	urls, ok := m.visited[jobID]
	if !ok {
		urls = make(map[string]struct{})
		m.visited[jobID] = urls
	}

	for _, item := range items {
		if _, exists := urls[item.URL]; exists {
			continue
		}
		urls[item.URL] = struct{}{}
		m.queues[jobID] = append(m.queues[jobID], item)
	}
	return nil
}

func (m *mockStore) RequeueItem(_ context.Context, jobID string, item engine.Item) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.queues[jobID] = append([]engine.Item{item}, m.queues[jobID]...)
	return nil
}

func (m *mockStore) PopItem(_ context.Context, jobID string) (engine.Item, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	q := m.queues[jobID]
	if len(q) == 0 {
		return engine.Item{}, false, nil
	}
	item := q[0]
	m.queues[jobID] = q[1:]
	return item, true, nil
}

func (m *mockStore) HasQueued(_ context.Context, jobID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.queues[jobID]) > 0, nil
}

func (m *mockStore) hasVisited(jobID, normalizedURL string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	_, ok := m.visited[jobID][normalizedURL]
	return ok
}

func (m *mockStore) visitedCount(jobID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.visited[jobID])
}

func (m *mockStore) queueLen(jobID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.queues[jobID])
}

func newTestEngine() (*engine.Engine, *mockStore, *mockPublisher) {
	return newTestEngineWithConfig(config.CrawlConfig{
		HostDelay:          0,
		MaxInflightPerHost: 2,
	})
}

func newTestEngineWithConfig(cfg config.CrawlConfig) (*engine.Engine, *mockStore, *mockPublisher) {
	discardLogger := slog.New(slog.DiscardHandler)
	store := newMockStore()
	publisher := newMockPublisher()
	eng := engine.New(discardLogger, cfg, store, publisher)
	return eng, store, publisher
}

func TestEngine_StartJob(t *testing.T) {
	t.Parallel()

	t.Run("enqueues seed url and marks visited", func(t *testing.T) {
		t.Parallel()
		eng, store, _ := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}

		if got := store.queueLen("job-1"); got != 1 {
			t.Errorf("queueLen(job-1) = %d, want 1", got)
		}

		if !store.hasVisited("job-1", "https://example.com/") {
			t.Errorf("hasVisited(job-1, root) = false, want true")
		}
	})

	t.Run("rejects duplicate job id", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("initial StartJob() error = %v, want nil", err)
		}

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); !errors.Is(err, engine.ErrJobAlreadyExists) {
			t.Errorf("duplicate StartJob() error = %v, want %v", err, engine.ErrJobAlreadyExists)
		}
	})
}

func TestEngine_DispatchNext(t *testing.T) {
	t.Parallel()

	t.Run("dispatches queued url to publisher", func(t *testing.T) {
		t.Parallel()
		eng, store, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}

		dispatched, _, err := eng.DispatchNext(ctx)
		if err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}
		if !dispatched {
			t.Errorf("DispatchNext() = false, want true")
		}

		if got := store.queueLen("job-1"); got != 0 {
			t.Errorf("queueLen(job-1) = %d, want 0", got)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.fetches) != 1 {
			t.Fatalf("len(publisher.fetches) = %d, want 1", len(publisher.fetches))
		}
		if got := publisher.fetches[0].url; got != "https://example.com/" {
			t.Errorf("fetches[0].url = %q, want %q", got, "https://example.com/")
		}
	})

	t.Run("returns false on empty queue", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := newTestEngine()
		ctx := context.Background()

		for range 2 {
			dispatched, delay, err := eng.DispatchNext(ctx)
			if err != nil {
				t.Fatalf("DispatchNext() error = %v, want nil", err)
			}
			if dispatched || delay != 0 {
				t.Errorf("DispatchNext() = (%v, %v), want (false, 0)", dispatched, delay)
			}
		}
	})

	t.Run("re-enqueues item at front when publish fetch fails", func(t *testing.T) {
		t.Parallel()
		eng, store, publisher := newTestEngineWithConfig(config.CrawlConfig{
			HostDelay:          0,
			MaxInflightPerHost: 1,
		})
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if err := store.EnqueueNew(ctx, "job-1", engine.Item{JobID: "job-1", URL: "https://example.com/child", Depth: 1}); err != nil {
			t.Fatalf("EnqueueNew() error = %v, want nil", err)
		}

		publisher.fetchErr = errors.New("nats timeout")
		dispatched, _, err := eng.DispatchNext(ctx)
		if err == nil {
			t.Fatal("DispatchNext() expected error, got nil")
		}
		if dispatched {
			t.Errorf("DispatchNext() = true, want false")
		}
		if got := store.queueLen("job-1"); got != 2 {
			t.Errorf("queueLen(job-1) = %d, want 2", got)
		}

		job, err := store.GetJob(ctx, "job-1")
		if err != nil {
			t.Fatalf("GetJob() error = %v, want nil", err)
		}
		if job.Dispatched != 0 || len(job.Inflight) != 0 {
			t.Errorf("job state after rollback = (dispatched=%d, inflight=%d), want (0, 0)", job.Dispatched, len(job.Inflight))
		}

		publisher.fetchErr = nil
		dispatched, _, err = eng.DispatchNext(ctx)
		if err != nil || !dispatched {
			t.Fatalf("retry DispatchNext() = (%v, %v), want (true, nil)", dispatched, err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.fetches) != 1 || publisher.fetches[0].url != "https://example.com/" {
			t.Errorf("retry fetches = %+v, want root url re-dispatched first", publisher.fetches)
		}
	})

	t.Run("skips rate-limited host and dispatches ready host", func(t *testing.T) {
		t.Parallel()
		eng, store, publisher := newTestEngineWithConfig(config.CrawlConfig{
			HostDelay:          time.Second,
			MaxInflightPerHost: 2,
		})
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://a.example.com", 2, 10); err != nil {
			t.Fatalf("StartJob(job-1) error = %v, want nil", err)
		}
		if err := store.EnqueueNew(ctx, "job-1", engine.Item{JobID: "job-1", URL: "https://a.example.com/2", Depth: 1}); err != nil {
			t.Fatalf("EnqueueNew() error = %v, want nil", err)
		}
		if err := eng.StartJob(ctx, "job-2", "https://b.example.com", 2, 10); err != nil {
			t.Fatalf("StartJob(job-2) error = %v, want nil", err)
		}

		// First dispatch sends job-1; job-1's host enters cooldown.
		if dispatched, _, err := eng.DispatchNext(ctx); err != nil || !dispatched {
			t.Fatalf("first DispatchNext() = (%v, %v), want (true, nil)", dispatched, err)
		}
		// Second dispatch skips cooling job-1 and dispatches job-2 immediately.
		if dispatched, _, err := eng.DispatchNext(ctx); err != nil || !dispatched {
			t.Fatalf("second DispatchNext() = (%v, %v), want (true, nil)", dispatched, err)
		}
		// Third dispatch sees job-1 still in cooldown and reports remaining delay.
		dispatched, delay, err := eng.DispatchNext(ctx)
		if err != nil {
			t.Fatalf("third DispatchNext() error = %v, want nil", err)
		}
		if dispatched || delay <= 0 {
			t.Errorf("third DispatchNext() = (%v, %v), want (false, >0)", dispatched, delay)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.fetches) != 2 || publisher.fetches[1].jobID != "job-2" {
			t.Errorf("fetches = %+v, want job-1 then job-2", publisher.fetches)
		}
	})
}

func TestEngine_HandleDiscoveredURLs(t *testing.T) {
	t.Parallel()

	t.Run("filters external hosts", func(t *testing.T) {
		t.Parallel()
		eng, store, _ := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}

		discovered := []string{
			"https://example.com/about",
			"https://otherdomain.com/page",
		}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, discovered); err != nil {
			t.Fatalf("HandleDiscoveredURLs() error = %v, want nil", err)
		}

		if got := store.queueLen("job-1"); got != 1 {
			t.Errorf("queueLen(job-1) = %d, want 1", got)
		}
	})

	t.Run("completes job when queue and inflight empty", func(t *testing.T) {
		t.Parallel()
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}

		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, nil); err != nil {
			t.Fatalf("HandleDiscoveredURLs() error = %v, want nil", err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.completed) != 1 || publisher.completed[0] != "job-1" {
			t.Errorf("publisher.completed = %v, want [job-1]", publisher.completed)
		}
	})

	t.Run("completes immediately when maxPages reached with leftover queued links", func(t *testing.T) {
		t.Parallel()
		eng, store, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 2); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}

		// Page 1 discovers more links than maxPages allows.
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("first DispatchNext() error = %v, want nil", err)
		}
		discovered := []string{"https://example.com/p1", "https://example.com/p2", "https://example.com/p3"}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, discovered); err != nil {
			t.Fatalf("first HandleDiscoveredURLs() error = %v, want nil", err)
		}

		// Page 2 hits maxPages; job should complete immediately without draining leftover links.
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("second DispatchNext() error = %v, want nil", err)
		}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/p1", 1, nil); err != nil {
			t.Fatalf("second HandleDiscoveredURLs() error = %v, want nil", err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.completed) != 1 || publisher.completed[0] != "job-1" {
			t.Errorf("publisher.completed = %v, want [job-1]", publisher.completed)
		}
		if got := store.queueLen("job-1"); got != 0 {
			t.Errorf("queueLen(job-1) = %d, want 0", got)
		}
		if count := store.visitedCount("job-1"); count != 0 {
			t.Errorf("visitedCount(job-1) = %d, want 0", count)
		}
	})

	t.Run("completes job independently when another job has queued items", func(t *testing.T) {
		t.Parallel()
		eng, store, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 2); err != nil {
			t.Fatalf("StartJob(job-1) error = %v, want nil", err)
		}
		if err := eng.StartJob(ctx, "job-2", "https://birds.example.com", 2, 2); err != nil {
			t.Fatalf("StartJob(job-2) error = %v, want nil", err)
		}

		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, nil); err != nil {
			t.Fatalf("HandleDiscoveredURLs(job-1) error = %v, want nil", err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.completed) != 1 || publisher.completed[0] != "job-1" {
			t.Errorf("publisher.completed = %v, want [job-1]", publisher.completed)
		}
		if got := store.queueLen("job-2"); got != 1 {
			t.Errorf("queueLen(job-2) = %d, want 1", got)
		}
	})
}

func TestEngine_HandlePageFetchFailed(t *testing.T) {
	t.Parallel()

	t.Run("fails job when root page fetch fails", func(t *testing.T) {
		t.Parallel()
		eng, store, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}

		if err := eng.HandlePageFetchFailed(ctx, "job-1", "https://example.com/", 0, "unexpected status code: 404"); err != nil {
			t.Fatalf("HandlePageFetchFailed() error = %v, want nil", err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.completed) != 1 || publisher.completed[0] != "job-1" {
			t.Fatalf("publisher.completed = %v, want [job-1]", publisher.completed)
		}
		if got := publisher.completedMsgs["job-1"]; got != "unexpected status code: 404" {
			t.Errorf("errMsg = %q, want %q", got, "unexpected status code: 404")
		}
		if count := store.visitedCount("job-1"); count != 0 {
			t.Errorf("visitedCount(job-1) = %d, want 0", count)
		}
	})

	t.Run("uses fallback reason when root failure reason is empty", func(t *testing.T) {
		t.Parallel()
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}

		if err := eng.HandlePageFetchFailed(ctx, "job-1", "https://example.com/", 0, ""); err != nil {
			t.Fatalf("HandlePageFetchFailed() error = %v, want nil", err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if got := publisher.completedMsgs["job-1"]; got != "root page fetch failed" {
			t.Errorf("errMsg = %q, want %q", got, "root page fetch failed")
		}
	})

	t.Run("completes job normally when child page fetch fails", func(t *testing.T) {
		t.Parallel()
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("first DispatchNext() error = %v, want nil", err)
		}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, []string{"https://example.com/missing"}); err != nil {
			t.Fatalf("HandleDiscoveredURLs() error = %v, want nil", err)
		}
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("second DispatchNext() error = %v, want nil", err)
		}

		if err := eng.HandlePageFetchFailed(ctx, "job-1", "https://example.com/missing", 1, "unexpected status code: 404"); err != nil {
			t.Fatalf("HandlePageFetchFailed() error = %v, want nil", err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.completed) != 1 || publisher.completed[0] != "job-1" {
			t.Fatalf("publisher.completed = %v, want [job-1]", publisher.completed)
		}
		if got := publisher.completedMsgs["job-1"]; got != "" {
			t.Errorf("errMsg = %q, want empty", got)
		}
	})

	t.Run("retries job completion cleanly after transient publish error", func(t *testing.T) {
		t.Parallel()
		eng, store, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}

		publisher.completeErr = errors.New("nats timeout")
		if err := eng.HandlePageFetchFailed(ctx, "job-1", "https://example.com/", 0, "unexpected status code: 404"); err == nil {
			t.Fatal("first HandlePageFetchFailed() expected error, got nil")
		}

		publisher.completeErr = nil
		if err := eng.HandlePageFetchFailed(ctx, "job-1", "https://example.com/", 0, "unexpected status code: 404"); err != nil {
			t.Fatalf("retry HandlePageFetchFailed() error = %v, want nil", err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.completed) != 1 || publisher.completed[0] != "job-1" {
			t.Fatalf("publisher.completed = %v, want [job-1]", publisher.completed)
		}
		if count := store.visitedCount("job-1"); count != 0 {
			t.Errorf("visitedCount(job-1) = %d, want 0", count)
		}
	})

	t.Run("returns ErrJobNotFound for unknown job", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := newTestEngine()

		err := eng.HandlePageFetchFailed(context.Background(), "missing-job", "https://example.com/", 0, "404")
		if !errors.Is(err, engine.ErrJobNotFound) {
			t.Errorf("HandlePageFetchFailed() error = %v, want %v", err, engine.ErrJobNotFound)
		}
	})

	t.Run("duplicate deliveries do not prematurely complete job", func(t *testing.T) {
		t.Parallel()
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("root DispatchNext() error = %v, want nil", err)
		}
		discovered := []string{"https://example.com/a", "https://example.com/b"}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, discovered); err != nil {
			t.Fatalf("root HandleDiscoveredURLs() error = %v, want nil", err)
		}

		// Dispatch both child URLs so queue is empty and both are inflight.
		for range 2 {
			if _, _, err := eng.DispatchNext(ctx); err != nil {
				t.Fatalf("child DispatchNext() error = %v, want nil", err)
			}
		}

		// Finish /a, then deliver duplicate events for /a while /b is still inflight.
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/a", 1, nil); err != nil {
			t.Fatalf("first HandleDiscoveredURLs(/a) error = %v, want nil", err)
		}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/a", 1, nil); err != nil {
			t.Fatalf("duplicate HandleDiscoveredURLs(/a) error = %v, want nil", err)
		}
		if err := eng.HandlePageFetchFailed(ctx, "job-1", "https://example.com/a", 1, "404"); err != nil {
			t.Fatalf("duplicate HandlePageFetchFailed(/a) error = %v, want nil", err)
		}

		publisher.mu.Lock()
		completedBeforeB := len(publisher.completed)
		publisher.mu.Unlock()
		if completedBeforeB != 0 {
			t.Fatalf("completed before /b finished = %d, want 0", completedBeforeB)
		}

		// Finishing /b should now complete the job.
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/b", 1, nil); err != nil {
			t.Fatalf("HandleDiscoveredURLs(/b) error = %v, want nil", err)
		}

		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		if len(publisher.completed) != 1 || publisher.completed[0] != "job-1" {
			t.Errorf("publisher.completed = %v, want [job-1]", publisher.completed)
		}
	})
}

func TestEngine_Run(t *testing.T) {
	t.Parallel()

	t.Run("stops on context cancellation", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := newTestEngine()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := eng.Run(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run() error = %v, want %v", err, context.Canceled)
		}
	})

	t.Run("resumes persisted job after restart", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			eng1, store, _ := newTestEngine()
			if err := eng1.StartJob(t.Context(), "job-1", "https://example.com", 2, 10); err != nil {
				t.Fatalf("StartJob() error = %v, want nil", err)
			}

			// Simulate a fresh Engine instance started against the same persisted store.
			pub2 := newMockPublisher()
			eng2 := engine.New(slog.New(slog.DiscardHandler), config.CrawlConfig{MaxInflightPerHost: 2}, store, pub2)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- eng2.Run(ctx)
			}()

			synctest.Wait()
			select {
			case rec := <-pub2.fetchedCh:
				if rec.jobID != "job-1" || rec.url != "https://example.com/" {
					t.Errorf("fetched = %+v, want job-1 root", rec)
				}
			default:
				t.Fatal("expected resumed job to be dispatched")
			}

			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("Run() error = %v, want %v", err, context.Canceled)
			}
		})
	})

	t.Run("wakes on cooldown timer for rate-limited host", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const hostDelay = 250 * time.Millisecond
			eng, store, publisher := newTestEngineWithConfig(config.CrawlConfig{
				HostDelay:          hostDelay,
				MaxInflightPerHost: 2,
			})
			if err := eng.StartJob(t.Context(), "job-1", "https://example.com", 2, 10); err != nil {
				t.Fatalf("StartJob() error = %v, want nil", err)
			}
			if err := store.EnqueueNew(t.Context(), "job-1", engine.Item{JobID: "job-1", URL: "https://example.com/2", Depth: 1}); err != nil {
				t.Fatalf("EnqueueNew() error = %v, want nil", err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- eng.Run(ctx)
			}()

			synctest.Wait()
			select {
			case <-publisher.fetchedCh:
			default:
				t.Fatal("expected first fetch to be dispatched immediately")
			}
			select {
			case rec := <-publisher.fetchedCh:
				t.Fatalf("unexpected second fetch before cooldown elapsed: %+v", rec)
			default:
			}

			synctest.Sleep(hostDelay)
			select {
			case <-publisher.fetchedCh:
			default:
				t.Fatal("expected second fetch after cooldown timer elapsed")
			}

			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("Run() error = %v, want %v", err, context.Canceled)
			}
		})
	})

	t.Run("expires timed-out inflight url and completes job", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const inflightTimeout = time.Minute
			eng, store, publisher := newTestEngine()
			eng.SetInflightTimeout(inflightTimeout)

			if err := eng.StartJob(t.Context(), "job-1", "https://example.com", 2, 10); err != nil {
				t.Fatalf("StartJob() error = %v, want nil", err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- eng.Run(ctx)
			}()

			// Wait for root dispatch, then advance past the inflight timeout without calling HandleDiscoveredURLs.
			synctest.Wait()
			select {
			case <-publisher.fetchedCh:
			default:
				t.Fatal("expected root fetch to be dispatched")
			}

			synctest.Sleep(inflightTimeout)

			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("Run() error = %v, want %v", err, context.Canceled)
			}

			publisher.mu.Lock()
			defer publisher.mu.Unlock()
			if len(publisher.completed) != 1 || publisher.completed[0] != "job-1" {
				t.Errorf("publisher.completed = %v, want [job-1]", publisher.completed)
			}
			if count := store.visitedCount("job-1"); count != 0 {
				t.Errorf("visitedCount(job-1) = %d, want 0", count)
			}
		})
	})

	t.Run("restores host inflight limit on restart", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			eng1, store, _ := newTestEngineWithConfig(config.CrawlConfig{
				HostDelay:          0,
				MaxInflightPerHost: 1,
			})
			ctx := t.Context()

			if err := eng1.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
				t.Fatalf("StartJob() error = %v, want nil", err)
			}
			if err := store.EnqueueNew(ctx, "job-1", engine.Item{JobID: "job-1", URL: "https://example.com/2", Depth: 1}); err != nil {
				t.Fatalf("EnqueueNew() error = %v, want nil", err)
			}
			// Dispatch root so 1 URL is persisted in Inflight (saturating MaxInflightPerHost=1).
			if dispatched, _, err := eng1.DispatchNext(ctx); err != nil || !dispatched {
				t.Fatalf("DispatchNext() = (%v, %v), want (true, nil)", dispatched, err)
			}

			// Start a fresh Engine sharing the store; /2 must stay queued until root finishes.
			pub2 := newMockPublisher()
			eng2 := engine.New(slog.New(slog.DiscardHandler), config.CrawlConfig{MaxInflightPerHost: 1}, store, pub2)

			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- eng2.Run(runCtx)
			}()

			synctest.Wait()
			select {
			case rec := <-pub2.fetchedCh:
				t.Fatalf("unexpected dispatch while host at max inflight: %+v", rec)
			default:
			}

			// Releasing the pre-restart inflight URL should immediately dispatch /2.
			if err := eng2.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, nil); err != nil {
				t.Fatalf("HandleDiscoveredURLs() error = %v, want nil", err)
			}

			synctest.Wait()
			select {
			case rec := <-pub2.fetchedCh:
				if rec.url != "https://example.com/2" {
					t.Errorf("fetched url = %q, want %q", rec.url, "https://example.com/2")
				}
			default:
				t.Fatal("expected /2 to be dispatched after pre-restart inflight completed")
			}

			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("Run() error = %v, want %v", err, context.Canceled)
			}
		})
	})
}
