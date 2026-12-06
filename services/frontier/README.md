# Frontier Service

The **Frontier** service (`services/frontier`) coordinates web crawling traversal. It exposes a gRPC interface to accept new crawl jobs, manages the URL queue using a breadth-first search (BFS) strategy, prevents duplicate page visits with Valkey, enforces politeness, and applies per-host rate limiting.

## Responsibilities & Interfaces

- **gRPC API (`:9090`)**: Implements `FrontierService.StartJob` (defined in `proto/birdwatcher/v1/frontier.proto`) called by the `catalog` service.
- **Event Producer**: Publishes `PageFetchRequested` (`birdwatcher.v1.page.fetch`) to NATS JetStream for scraper workers to fetch, and `JobCompleted` (`birdwatcher.v1.job.completed`) when a crawl terminates.
- **Event Consumer**: Listens for `UrlDiscovered` (`birdwatcher.v1.url.discovered`) and `PageFetchFailed` (`birdwatcher.v1.page.failed`) published by `scraper` to schedule new candidate URLs and release in-flight slots.

---

## Architecture & Scalability

- **State & Deduplication (Valkey)**: Active jobs, per-job URL queues, and visited URL sets are persisted in Valkey for fast deduplication and restart-safe crawls.
- **Event-Driven Politeness**: Per-host concurrency and rate limits are enforced in memory using an event-driven dispatch loop, while workers scale horizontally via NATS.
- **Horizontal Scaling Note**: Scaling Frontier itself to multiple nodes would require **domain sharding with consistent hashing** to preserve politeness without distributed lock contention.

---

## Configuration

Copy `.env.example` to `.env`:

```bash
cp .env.example .env
```

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ENV` | `development` | Environment mode (`development`, `production`). |
| `PORT` | `9090` | gRPC server port. |
| `NATS_URL` | `nats://localhost:4222` | NATS JetStream connection URL. |
| `VALKEY_ADDR` | `localhost:6379` | Valkey/Redis instance address for durable job state, URL queues, and visited deduplication. |
| `CRAWL_HOST_DELAY` | `250ms` | Minimum delay between subsequent requests to the same host. |
| `CRAWL_MAX_INFLIGHT_PER_HOST` | `2` | Maximum concurrent HTTP fetches allowed per host. |

---

## Development

Run with live reload from the repository root:

```bash
make dev-frontier
```

Run unit tests:

```bash
go test ./services/frontier/...
```
