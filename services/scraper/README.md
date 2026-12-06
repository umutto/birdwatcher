# Scraper Service

The **Scraper** service (`services/scraper`) is a stateless, horizontally scalable worker that fetches HTML web pages, parses their DOM, extracts outgoing links (`<a>`), and collects page text and image URLs (`<img>`) for downstream bird detection.

## Responsibilities & Interfaces

- **Page Fetching**: Pulls fetch tasks asynchronously from NATS JetStream with a bounded worker pool and retrieves pages with timeouts, user-agent headers, response size limits, and SSRF protection blocking non-public IP addresses.
- **HTML Extraction**: Parses HTML using `golang.org/x/net/html` to extract page titles, main body text, outgoing links, and image URLs.
- **Event Consumer**:
  - Consumes `PageFetchRequested` (`birdwatcher.v1.page.fetch`) from `frontier`.
- **Event Producer**:
  - Emits `UrlDiscovered` (`birdwatcher.v1.url.discovered`) back to `frontier` for URL queueing and deduplication.
  - Emits `PageScraped` (`birdwatcher.v1.page.scraped`) to notify `textparser`, `vision`, and `catalog`.
  - Emits `PageFetchFailed` (`birdwatcher.v1.page.failed`) to notify `frontier` when a fetch permanently fails or exhausts retries.

---

## Configuration

Copy `.env.example` to `.env`:

```bash
cp .env.example .env
```

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ENV` | `development` | Environment mode (`development`, `production`). |
| `NATS_URL` | `nats://localhost:4222` | NATS JetStream connection URL. |
| `HTTP_TIMEOUT` | `10s` | Maximum timeout per outbound HTTP page fetch. |
| `SCRAPE_WORKERS` | `8` | Maximum concurrent page fetches per scraper instance. |
| `HTTP_MAX_BODY_BYTES` | `5242880` | Maximum response body size in bytes (default 5 MiB). |

---

## Development

Run with live reload from the repository root:

```bash
make dev-scraper
```

Run tests:

```bash
go test ./...
```
