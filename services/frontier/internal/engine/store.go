package engine

import (
	"context"
	"time"
)

// JobState tracks traversal bounds, progress counters, and in-flight URLs for a crawl job.
type JobState struct {
	ID         string               `json:"-"`
	Host       string               `json:"host"`
	MaxDepth   int32                `json:"max_depth"`
	MaxPages   int32                `json:"max_pages"`
	Dispatched int32                `json:"dispatched"`
	Inflight   map[string]time.Time `json:"inflight"`
	Completing bool                 `json:"completing,omitempty"`
}

// Item represents a URL candidate waiting to be crawled.
type Item struct {
	JobID string `json:"-"`
	URL   string `json:"url"`
	Depth int32  `json:"depth"`
}

// Store persists crawl job state, per-job URL queues, and visited URL sets.
type Store interface {
	CreateJob(ctx context.Context, job JobState) error
	GetJob(ctx context.Context, jobID string) (JobState, error)
	SaveJob(ctx context.Context, job JobState) error
	ListJobs(ctx context.Context) ([]JobState, error)
	DeleteJob(ctx context.Context, jobID string) error

	EnqueueNew(ctx context.Context, jobID string, items ...Item) error
	RequeueItem(ctx context.Context, jobID string, item Item) error
	PopItem(ctx context.Context, jobID string) (item Item, ok bool, err error)
	HasQueued(ctx context.Context, jobID string) (bool, error)
}
