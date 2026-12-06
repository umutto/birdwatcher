// Package valkey provides a Valkey-backed store for crawler state and URL deduplication.
package valkey

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/umutto/birdwatcher/services/frontier/internal/config"
	"github.com/umutto/birdwatcher/services/frontier/internal/engine"
)

const (
	jobsKey       = "frontier:jobs"
	queuePrefix   = "queue:"
	visitedPrefix = "visited:"
	defaultTTL    = 24 * time.Hour
)

// Store persists crawl job state, per-job URL queues, and visited URL sets in Valkey.
type Store struct {
	client *redis.Client
}

var _ engine.Store = (*Store)(nil)

// enqueueNewScript atomically records new URLs in the visited set and appends them to the job queue.
// KEYS: [visitedKey, queueKey]
// ARGV: [ttlSeconds, url1, itemJSON1, url2, itemJSON2, ...]
var enqueueNewScript = redis.NewScript(`
local visitedKey = KEYS[1]
local queueKey   = KEYS[2]
local ttl        = tonumber(ARGV[1])
local added      = 0

for i = 2, #ARGV, 2 do
	local url  = ARGV[i]
	local item = ARGV[i + 1]
	if redis.call("SADD", visitedKey, url) == 1 then
		redis.call("RPUSH", queueKey, item)
		added = added + 1
	end
end

if added > 0 then
	redis.call("EXPIRE", visitedKey, ttl)
	redis.call("EXPIRE", queueKey, ttl)
end

return added
`)

// New connects to Valkey and verifies connectivity.
func New(ctx context.Context, cfg config.ValkeyConfig) (*Store, error) {
	client := redis.NewClient(&redis.Options{Addr: cfg.Addr})
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("valkey: ping: %w", err)
	}

	return &Store{client: client}, nil
}

// CreateJob inserts a new crawl job into Valkey, returning ErrJobAlreadyExists if the ID is taken.
func (s *Store) CreateJob(ctx context.Context, job engine.JobState) error {
	data, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("valkey: marshal job: %w", err)
	}

	pipe := s.client.Pipeline()

	setCmd := pipe.HSetNX(ctx, jobsKey, job.ID, data)
	pipe.HExpireWithArgs(ctx, jobsKey, defaultTTL, redis.HExpireArgs{NX: true}, job.ID)

	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("valkey: hsetnx %s: %w", job.ID, err)
	}
	if !setCmd.Val() {
		return fmt.Errorf("valkey: job %q: %w", job.ID, engine.ErrJobAlreadyExists)
	}

	return nil
}

// GetJob retrieves the persisted state for a crawl job, returning ErrJobNotFound if absent.
func (s *Store) GetJob(ctx context.Context, jobID string) (engine.JobState, error) {
	data, err := s.client.HGet(ctx, jobsKey, jobID).Bytes()
	if errors.Is(err, redis.Nil) {
		return engine.JobState{}, fmt.Errorf("valkey: job %q: %w", jobID, engine.ErrJobNotFound)
	}
	if err != nil {
		return engine.JobState{}, fmt.Errorf("valkey: hget %s: %w", jobID, err)
	}

	var job engine.JobState
	if err := json.Unmarshal(data, &job); err != nil {
		return engine.JobState{}, fmt.Errorf("valkey: unmarshal job %s: %w", jobID, err)
	}

	job.ID = jobID
	if job.Inflight == nil {
		job.Inflight = make(map[string]time.Time)
	}

	return job, nil
}

// SaveJob overwrites the persisted state for an active crawl job in Valkey.
func (s *Store) SaveJob(ctx context.Context, job engine.JobState) error {
	data, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("valkey: marshal job: %w", err)
	}

	pipe := s.client.Pipeline()

	pipe.HSet(ctx, jobsKey, job.ID, data)
	pipe.HExpire(ctx, jobsKey, defaultTTL, job.ID)

	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("valkey: hset %s: %w", job.ID, err)
	}

	return nil
}

// ListJobs returns all active crawl jobs stored in Valkey.
func (s *Store) ListJobs(ctx context.Context) ([]engine.JobState, error) {
	entries, err := s.client.HGetAll(ctx, jobsKey).Result()
	if err != nil {
		return nil, fmt.Errorf("valkey: hgetall %s: %w", jobsKey, err)
	}

	jobs := make([]engine.JobState, 0, len(entries))
	for id, raw := range entries {
		var job engine.JobState
		if err := json.Unmarshal([]byte(raw), &job); err != nil {
			return nil, fmt.Errorf("valkey: unmarshal job %s: %w", id, err)
		}

		job.ID = id
		if job.Inflight == nil {
			job.Inflight = make(map[string]time.Time)
		}

		jobs = append(jobs, job)
	}

	return jobs, nil
}

// DeleteJob removes the job state, URL queue, and visited set for the specified job.
func (s *Store) DeleteJob(ctx context.Context, jobID string) error {
	pipe := s.client.Pipeline()

	pipe.HDel(ctx, jobsKey, jobID)
	pipe.Del(ctx, queuePrefix+jobID, visitedPrefix+jobID)

	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("valkey: delete job %s: %w", jobID, err)
	}

	return nil
}

// EnqueueNew atomically marks unseen URLs as visited and appends their items to the job's FIFO queue.
func (s *Store) EnqueueNew(ctx context.Context, jobID string, items ...engine.Item) error {
	if len(items) == 0 {
		return nil
	}

	keys := []string{visitedPrefix + jobID, queuePrefix + jobID}
	args := make([]any, 0, 1+len(items)*2)
	args = append(args, int64(defaultTTL/time.Second))
	for _, item := range items {
		data, err := json.Marshal(item)
		if err != nil {
			return fmt.Errorf("valkey: marshal item: %w", err)
		}
		args = append(args, item.URL, data)
	}

	if err := enqueueNewScript.Run(ctx, s.client, keys, args...).Err(); err != nil {
		return fmt.Errorf("valkey: enqueue new %s: %w", jobID, err)
	}

	return nil
}

// RequeueItem pushes a previously popped crawl item back to the front of the job's FIFO queue.
func (s *Store) RequeueItem(ctx context.Context, jobID string, item engine.Item) error {
	data, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("valkey: marshal item: %w", err)
	}

	key := queuePrefix + jobID

	pipe := s.client.Pipeline()

	pipe.LPush(ctx, key, data)
	pipe.Expire(ctx, key, defaultTTL)

	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("valkey: lpush %s: %w", key, err)
	}

	return nil
}

// PopItem removes and returns the front item from the job's FIFO queue.
// The ok result reports whether an item was available; an empty queue returns false with a nil error.
func (s *Store) PopItem(ctx context.Context, jobID string) (item engine.Item, ok bool, err error) {
	key := queuePrefix + jobID

	data, err := s.client.LPop(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return engine.Item{}, false, nil
	}
	if err != nil {
		return engine.Item{}, false, fmt.Errorf("valkey: lpop %s: %w", key, err)
	}

	if err = json.Unmarshal(data, &item); err != nil {
		return engine.Item{}, false, fmt.Errorf("valkey: unmarshal item %s: %w", key, err)
	}

	item.JobID = jobID

	return item, true, nil
}

// HasQueued reports whether the job's queue contains at least one pending item.
func (s *Store) HasQueued(ctx context.Context, jobID string) (bool, error) {
	key := queuePrefix + jobID

	n, err := s.client.LLen(ctx, key).Result()
	if err != nil {
		return false, fmt.Errorf("valkey: llen %s: %w", key, err)
	}

	return n > 0, nil
}

// Close terminates the Valkey client connection pool.
func (s *Store) Close() error {
	return s.client.Close()
}
