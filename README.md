<!-- markdownlint-disable-file MD041 -->

<p align="center">
  <img src="assets/logo.png" alt="birdwatcher logo" width="360" />
</p>

# birdwatcher

[![CI](https://github.com/umutto/birdwatcher/actions/workflows/ci.yml/badge.svg)](https://github.com/umutto/birdwatcher/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Python](https://img.shields.io/badge/Python-3.14-3776AB?logo=python&logoColor=white)](https://www.python.org/)
[![Vue 3](https://img.shields.io/badge/Vue-3-4FC08D?logo=vuedotjs&logoColor=white)](https://vuejs.org/)
[![Protobuf](https://img.shields.io/badge/Protobuf-v2-244c5a?logo=buf&logoColor=white)](https://buf.build/)
[![gRPC](https://img.shields.io/badge/gRPC-244c5a?logo=grpc&logoColor=white)](https://grpc.io/)
[![NATS](https://img.shields.io/badge/NATS-27AAE1?logo=nats.io&logoColor=white)](https://nats.io/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-18-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)
[![Valkey](https://img.shields.io/badge/Valkey-9-195B9B?logo=valkey&logoColor=white)](https://valkey.io/)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**birdwatcher** is a distributed, event-driven web crawler and bird recognition pipeline built with Go, Python, and Vue 3. Given a starting URL, it crawls web pages, extracts text and images, detects bird species through text matching and computer vision, and indexes every sighting against the 435 plates of John James Audubon's *The Birds of America*.

---

## How It Works

1. **Submit a Job**: A user submits a URL through the Vue dashboard (`web`) or CLI to `catalog` (`POST /api/v1/crawls`).
2. **Schedule URLs**: `catalog` records the crawl in PostgreSQL and calls `frontier` over gRPC (`FrontierService.StartJob`). `frontier` tracks visited links, enforces domain rate limits, and publishes `PageFetchRequested` events to NATS JetStream.
3. **Scrape Content**: `scraper` workers fetch the HTML page, send discovered `<a href>` links back to `frontier` via `UrlDiscovered`, and publish the page title, text, and `<img src>` URLs via `PageScraped`.
4. **Detect Birds**: Two services process `PageScraped` in parallel:
   - `textparser` uses Aho-Corasick string matching and text normalization to scan page text for bird common names, scientific names, and aliases, emitting `SightingText`.
   - `vision` downloads page images, classifies birds using a computer vision model, and emits `SightingImage`.
5. **Index Results**: `catalog` consumes sighting and completion events, saves observations to PostgreSQL, and serves crawl progress and the species catalog to the frontend and CLI.

<details open>
<summary><b>System Architecture Diagram</b></summary>

```mermaid
flowchart TD
    SPA["web (Vue 3 Dashboard)"] <-->|HTTP REST| CAT["catalog (Go API & CLI)"]
    CAT <-->|SQL| DB[(PostgreSQL 18)]
    CAT -->|gRPC: StartJob| FR["frontier (Go URL Queue & Rate Limiter)"]
    FR <-->|State & Queue| VK[(Valkey 9)]

    FR -->|PageFetchRequested| NATS{{NATS JetStream}}
    NATS -.->|PageFetchRequested| SC["scraper (Go HTML Scraper)"]
    SC -->|UrlDiscovered| NATS
    NATS -.->|UrlDiscovered| FR
    SC -->|PageScraped| NATS

    NATS -.->|PageScraped| TP["textparser (Go Text Matcher)"]
    NATS -.->|PageScraped| VS["vision (Python Image Classifier)"]

    TP -->|SightingText| NATS
    VS -->|SightingImage| NATS
    FR -->|JobCompleted| NATS

    NATS -.->|Sightings & Job Status| CAT
```

> **Diagram key**: Solid lines (`-->`) show direct requests and published events; dashed lines (`-.->`) show workers subscribing to events from NATS JetStream.

</details>

---

## Services & Packages

| Directory | Stack | Port | Purpose |
| :--- | :--- | :--- | :--- |
| [`services/catalog`](services/catalog) | Go (`net/http`, `gRPC`, NATS, `pgx`, `sqlc`) | `8080` | Owns PostgreSQL storage, records sightings from NATS, and serves the REST API and CLI. |
| [`services/frontier`](services/frontier) | Go (`gRPC`, NATS, Valkey) | `9090` | Breadth-first URL queue, durable job state and deduplication (Valkey), and host rate limiting. |
| [`services/scraper`](services/scraper) | Go (`net/http`, `x/net/html`, NATS) | — | Stateless worker that fetches HTML and extracts links, text, and image URLs. |
| [`services/textparser`](services/textparser) | Go (Aho-Corasick, NATS) | — | Worker that scans scraped text for bird names and aliases using Aho-Corasick matching and text normalization. |
| [`services/vision`](services/vision) | Python 3.14+ (`uv`, NATS) | — | Worker that downloads scraped images and runs bird species classification. |
| [`web`](web) | Vue 3, TypeScript, Vite, Tailwind v4 | `5173` | Single-page app for browsing the 435-species catalog and monitoring crawl jobs. |
| [`proto`](proto) & [`gen`](gen) | Protobuf, Buf v2 | — | Shared gRPC and event schemas (`events.proto`, `frontier.proto`) and generated Go/Python code. |
| [`shared/*`](shared) | Go | — | Internal packages for config loading (`env`), structured logging (`logger`), NATS (`nats`), and tracing (`telemetry`). |

### NATS JetStream Events

All async events use Protobuf binary encoding on the `BIRDWATCHER` stream (`birdwatcher.v1.>`):

| Subject | Message | Producer | Consumer |
| :--- | :--- | :--- | :--- |
| `birdwatcher.v1.page.fetch` | `PageFetchRequested` | `frontier` | `scraper` |
| `birdwatcher.v1.page.failed` | `PageFetchFailed` | `scraper` | `frontier` |
| `birdwatcher.v1.url.discovered` | `UrlDiscovered` | `scraper` | `frontier` |
| `birdwatcher.v1.page.scraped` | `PageScraped` | `scraper` | `textparser`, `vision`, `catalog` |
| `birdwatcher.v1.sighting.text` | `SightingText` | `textparser` | `catalog` |
| `birdwatcher.v1.sighting.image` | `SightingImage` | `vision` | `catalog` |
| `birdwatcher.v1.job.completed` | `JobCompleted` | `frontier` | `catalog` |

---

## Prerequisites

Make sure the following runtimes are installed on your system (Linux / macOS / WSL2):

- **Go** `1.27+`
- **Python** `3.14+` with [**uv**](https://docs.astral.sh/uv/)
- **Node.js** `26+` with [**pnpm**](https://pnpm.io/)
- **Docker** & **Docker Compose**

Install the project development tools (`buf`, `sqlc`, `goose`, `golangci-lint`, `air`, `sqruff`):

```bash
make tools
```

---

## Getting Started

### 1. Configure Environment Files

Copy the example environment files for Docker Compose and each service:

```bash
cp .env.example .env
for svc in catalog frontier scraper textparser vision; do
  cp "services/$svc/.env.example" "services/$svc/.env"
done
```

If you plan to call admin endpoints (such as `DELETE /api/v1/crawls/{id}`), generate a secret and set `ADMIN_API_KEY` in `services/catalog/.env`:

```bash
openssl rand -hex 32
```

### 2. Download Media Assets, Start Infrastructure & Seed Data

Download the Audubon plate images and bird call audio into `./media/`, start **NATS JetStream** (`localhost:4222`, monitoring at `http://localhost:8222`), **PostgreSQL 18** (`localhost:5432`), **Valkey 9** (`localhost:6379`), and the local **Media** server (`http://localhost:8081`), apply schema migrations, and seed the Audubon catalog:

```bash
make media
make up
make migrate
make seed
```

### 3. Set Up Git Hooks

Enable the pre-push hook to check for `sqlc`, `buf`, and `go.work.sum` drift before pushing:

```bash
make setup-hooks
```

### 4. Run the Application

Run each service you need in its own terminal from the repository root:

```bash
# Go services with live reload (air)
make dev-catalog      # Catalog API (http://localhost:8080)
make dev-frontier     # gRPC server & BFS queue (localhost:9090)
make dev-scraper      # HTML scraper worker
make dev-textparser   # Aho-Corasick text matcher worker

# Python vision worker
make dev-vision

# Vue 3 frontend (http://localhost:5173 — run `cd web && pnpm install` once first)
make dev-web

# Interactive CLI client
make cli
```

---

## API & Documentation

- **Catalog HTTP REST API & CLI**: Full endpoint documentation, health probes, and CLI usage/install instructions are documented in [`services/catalog/README.md`](services/catalog/README.md).
- **Event & gRPC Schemas**: Protobuf contracts for async NATS JetStream events and gRPC service definitions are located in [`proto/birdwatcher/v1`](proto/birdwatcher/v1).

---

## CI/CD & Deployment

- **Continuous Integration (`.github/workflows/ci.yml`)**: Path-filtered GitHub Actions verify Protobuf schemas (`buf`), SQL generation (`sqlc`, `sqruff`), Go race-enabled tests and linters (`golangci-lint`), Python suites (`ruff`, `pytest`), and frontend builds.
- **Container Registry**: Pushes to `main` build multi-arch (`amd64`/`arm64`) Docker images published to GitHub Container Registry (`ghcr.io/umutto/birdwatcher/<service>`).
- **Cloud Infrastructure & Auto-Deploy ([`deploy/`](deploy/README.md))**: Cloudflare (Workers Static Assets, R2 media storage, and Tunnel managed via Terraform / OpenTofu), production Docker Compose for any Linux host, and automated GitHub Actions deploys (Cloudflare Workers + Tailscale SSH).

---

## Project Status (Work in Progress)

- [x] Polyglot monorepo setup (`go.work`, `uv`, `pnpm`) and GitHub Actions CI/CD pipeline
- [x] Protobuf event & gRPC contracts (`buf`) with generated Go and Python stubs
- [x] Shared Go packages for config (`env`), structured logging (`logger`), and NATS JetStream (`nats`)
- [x] PostgreSQL 18 schema, `sqlc` repository layer, and 435-species Audubon dataset & seed tool
- [x] `catalog` HTTP REST API, health probes, and gRPC crawl job dispatch to `frontier`
- [x] `web` Vue 3 + TypeScript + Tailwind v4 + TanStack Query project scaffolding
- [x] `catalog` NATS consumer for recording sightings and crawl progress
- [x] `frontier` gRPC server, BFS URL queue, deduplication, and host rate limiting
- [x] `scraper` HTML fetcher and link/text/image extractor
- [x] `textparser` Aho-Corasick bird name matcher
- [x] Audubon plate images & bird call audio collection (`media-v2` release) and local Nginx media server
- [x] `web` dashboard views for browsing the catalog and monitoring crawls
- [ ] `vision` Python image classification worker

### Stretch Goals & Extensions

- [ ] **Observability**: OpenTelemetry traces, metrics, and correlated logs (`shared/telemetry`), local Grafana LGTM dashboard (`grafana/otel-lgtm`), and NATS JetStream monitoring (`prometheus-nats-exporter` + `nats-nui` Protobuf message inspector)
- [x] **Cloud Hosting**: Cloudflare (Terraform / OpenTofu, R2, Workers, Tunnel), production Docker Compose, and GitHub Actions auto-deploy (`deploy/`)
- [ ] **Caching Layer**: Response caching for scraper and URL frontier
- [x] **CLI Client**: Cross-platform terminal client (`services/catalog/cmd/cli`) for creating, listing, and deleting crawls

---

## Data Sources & Attribution

- **Illustrations**: John James Audubon, *The Birds of America* (1827–1838), Public Domain. All bird plates are Courtesy of the John James Audubon Center at Mill Grove, Montgomery County Audubon Collection, and Zebra Publishing.
- **Audio Recordings**: Sourced from [xeno-canto.org](https://xeno-canto.org). Individual clips are licensed under Creative Commons (see `metadata.audio` in `species.json` for specific recordists and licenses).
- **Species Summaries**: Sourced from [Wikipedia](https://wikipedia.org) under CC BY-SA 4.0.

## License

MIT — see [LICENSE](LICENSE).
