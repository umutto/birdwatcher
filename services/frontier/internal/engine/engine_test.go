package engine_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"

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
	completed     []string
	completedMsgs map[string]string
}

func newMockPublisher() *mockPublisher {
	return &mockPublisher{
		completedMsgs: make(map[string]string),
	}
}

func (m *mockPublisher) PublishFetch(_ context.Context, jobID, targetURL string, depth int32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fetchErr != nil {
		return m.fetchErr
	}
	m.fetches = append(m.fetches, fetchRecord{jobID: jobID, url: targetURL, depth: depth})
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

// mockVisitedStore tracks visited URLs in memory for test verification.
type mockVisitedStore struct {
	mu      sync.Mutex
	visited map[string]map[string]struct{}
}

func newMockVisitedStore() *mockVisitedStore {
	return &mockVisitedStore{
		visited: make(map[string]map[string]struct{}),
	}
}

func (m *mockVisitedStore) Add(_ context.Context, jobID, normalizedURL string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	urls, ok := m.visited[jobID]
	if !ok {
		urls = make(map[string]struct{})
		m.visited[jobID] = urls
	}

	if _, exists := urls[normalizedURL]; exists {
		return false, nil
	}
	urls[normalizedURL] = struct{}{}
	return true, nil
}

func (m *mockVisitedStore) Has(_ context.Context, jobID, normalizedURL string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	urls := m.visited[jobID]
	if urls == nil {
		return false, nil
	}
	_, ok := urls[normalizedURL]
	return ok, nil
}

func (m *mockVisitedStore) Count(_ context.Context, jobID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int64(len(m.visited[jobID])), nil
}

func (m *mockVisitedStore) RemoveJob(_ context.Context, jobID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.visited, jobID)
	return nil
}

func newTestEngine() (*engine.Engine, *mockVisitedStore, *mockPublisher) {
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.CrawlConfig{
		HostDelay:          0,
		MaxInflightPerHost: 2,
	}
	visited := newMockVisitedStore()
	publisher := newMockPublisher()
	eng := engine.New(discardLogger, cfg, visited, publisher)
	return eng, visited, publisher
}

func TestEngine_StartJob(t *testing.T) {
	t.Parallel()

	t.Run("enqueues seed url and marks visited", func(t *testing.T) {
		t.Parallel()
		eng, visited, _ := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}

		if got := eng.QueueLen(); got != 1 {
			t.Errorf("QueueLen() = %d, want 1", got)
		}

		has, err := visited.Has(ctx, "job-1", "https://example.com/")
		if err != nil || !has {
			t.Errorf("visited.Has() = %v, err = %v, want true, nil", has, err)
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
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}

		dispatched, err := eng.DispatchNext(ctx)
		if err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}
		if !dispatched {
			t.Errorf("DispatchNext() = false, want true")
		}

		if got := eng.QueueLen(); got != 0 {
			t.Errorf("QueueLen() = %d, want 0", got)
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
			dispatched, err := eng.DispatchNext(ctx)
			if err != nil {
				t.Fatalf("DispatchNext() error = %v, want nil", err)
			}
			if dispatched {
				t.Errorf("DispatchNext() = true, want false")
			}
		}
	})

	t.Run("re-enqueues item when publish fetch fails", func(t *testing.T) {
		t.Parallel()
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}

		publisher.fetchErr = errors.New("nats timeout")
		dispatched, err := eng.DispatchNext(ctx)
		if err == nil {
			t.Fatal("DispatchNext() expected error, got nil")
		}
		if dispatched {
			t.Errorf("DispatchNext() = true, want false")
		}
		if got := eng.QueueLen(); got != 1 {
			t.Errorf("QueueLen() = %d, want 1", got)
		}

		publisher.fetchErr = nil
		dispatched, err = eng.DispatchNext(ctx)
		if err != nil || !dispatched {
			t.Fatalf("retry DispatchNext() = (%v, %v), want (true, nil)", dispatched, err)
		}
	})
}

func TestEngine_HandleDiscoveredURLs(t *testing.T) {
	t.Parallel()

	t.Run("filters external hosts", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("DispatchNext() error = %v, want nil", err)
		}

		discovered := []string{
			"https://example.com/about",
			"https://otherdomain.com/page",
		}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, discovered); err != nil {
			t.Fatalf("HandleDiscoveredURLs() error = %v, want nil", err)
		}

		if got := eng.QueueLen(); got != 1 {
			t.Errorf("QueueLen() = %d, want 1", got)
		}
	})

	t.Run("completes job when queue and inflight empty", func(t *testing.T) {
		t.Parallel()
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, err := eng.DispatchNext(ctx); err != nil {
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
		eng, visited, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 2); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}

		// Page 1 discovers more links than maxPages allows.
		if _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("first DispatchNext() error = %v, want nil", err)
		}
		discovered := []string{"https://example.com/p1", "https://example.com/p2", "https://example.com/p3"}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, discovered); err != nil {
			t.Fatalf("first HandleDiscoveredURLs() error = %v, want nil", err)
		}

		// Page 2 hits maxPages; job should complete immediately without draining leftover links.
		if _, err := eng.DispatchNext(ctx); err != nil {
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
		if got := eng.QueueLen(); got != 0 {
			t.Errorf("QueueLen() = %d, want 0", got)
		}
		if count, err := visited.Count(ctx, "job-1"); err != nil || count != 0 {
			t.Errorf("visited.Count() = (%d, %v), want (0, nil)", count, err)
		}
	})

	t.Run("completes job independently when another job has queued items", func(t *testing.T) {
		t.Parallel()
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 2); err != nil {
			t.Fatalf("StartJob(job-1) error = %v, want nil", err)
		}
		if err := eng.StartJob(ctx, "job-2", "https://birds.example.com", 2, 2); err != nil {
			t.Fatalf("StartJob(job-2) error = %v, want nil", err)
		}

		if _, err := eng.DispatchNext(ctx); err != nil {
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
		if got := eng.QueueLen(); got != 1 {
			t.Errorf("QueueLen() = %d, want 1", got)
		}
	})
}

func TestEngine_HandlePageFetchFailed(t *testing.T) {
	t.Parallel()

	t.Run("fails job when root page fetch fails", func(t *testing.T) {
		t.Parallel()
		eng, visited, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, err := eng.DispatchNext(ctx); err != nil {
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
		if count, err := visited.Count(ctx, "job-1"); err != nil || count != 0 {
			t.Errorf("visited.Count() = (%d, %v), want (0, nil)", count, err)
		}
	})

	t.Run("uses fallback reason when root failure reason is empty", func(t *testing.T) {
		t.Parallel()
		eng, _, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, err := eng.DispatchNext(ctx); err != nil {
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
		if _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("first DispatchNext() error = %v, want nil", err)
		}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, []string{"https://example.com/missing"}); err != nil {
			t.Fatalf("HandleDiscoveredURLs() error = %v, want nil", err)
		}
		if _, err := eng.DispatchNext(ctx); err != nil {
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
		eng, visited, publisher := newTestEngine()
		ctx := context.Background()

		if err := eng.StartJob(ctx, "job-1", "https://example.com", 2, 10); err != nil {
			t.Fatalf("StartJob() error = %v, want nil", err)
		}
		if _, err := eng.DispatchNext(ctx); err != nil {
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
		if count, err := visited.Count(ctx, "job-1"); err != nil || count != 0 {
			t.Errorf("visited.Count() = (%d, %v), want (0, nil)", count, err)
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
		if _, err := eng.DispatchNext(ctx); err != nil {
			t.Fatalf("root DispatchNext() error = %v, want nil", err)
		}
		discovered := []string{"https://example.com/a", "https://example.com/b"}
		if err := eng.HandleDiscoveredURLs(ctx, "job-1", "https://example.com/", 0, discovered); err != nil {
			t.Fatalf("root HandleDiscoveredURLs() error = %v, want nil", err)
		}

		// Dispatch both child URLs so queue is empty and both are inflight.
		for range 2 {
			if _, err := eng.DispatchNext(ctx); err != nil {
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
}
