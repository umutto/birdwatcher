# Deployment

This folder contains a simple, low-cost deployment example using **Cloudflare** (Workers, R2, Tunnel) and **Docker Compose** on any Linux host. Any other hosting setup works fine as well.

## Files

- `terraform/` — Creates the Cloudflare R2 bucket, media domain, DNS record, and Tunnel.
- `web/` — Cloudflare Worker config that serves `web/dist` and proxies `/api/*` to the backend.
- `docker-compose.prod.yml` — Runs Postgres, Valkey, NATS, the Go services, automatic DB migrations/seeding, and `cloudflared`.

## 1. Cloudflare (OpenTofu)

Create a Cloudflare API token with edit permissions for **R2 Storage**, **Cloudflare Tunnel**, **DNS**, and **Workers Scripts**.

```bash
cd deploy/terraform
cp terraform.tfvars.example terraform.tfvars
# Set cloudflare_account_id, cloudflare_zone_id, and domain

export CLOUDFLARE_API_TOKEN="your-token"
tofu init
tofu apply
```

Get the values needed for the next steps:

```bash
tofu output
tofu output -raw tunnel_token
```

## 2. Upload Media to R2

Download media locally (`make media`), create an R2 API token (**Object Read & Write**), and sync `./media/` to your bucket:

```bash
AWS_ACCESS_KEY_ID="your-r2-access-key" \
AWS_SECRET_ACCESS_KEY="your-r2-secret-key" \
aws s3 sync ./media s3://<r2-bucket-name> \
  --endpoint-url "https://<cloudflare-account-id>.r2.cloudflarestorage.com" \
  --cache-control "public, max-age=31536000, immutable" \
  --exclude ".version"
```

## 3. Server Setup (Docker)

On any Linux host with Docker:

1. Create `~/birdwatcher/.env` with the 3 required secrets:

```env
POSTGRES_PASSWORD=...       # openssl rand -hex 24
ADMIN_API_KEY=...           # openssl rand -hex 32
CLOUDFLARE_TUNNEL_TOKEN=... # from: tofu output -raw tunnel_token
```

2. Copy `deploy/docker-compose.prod.yml` to `~/birdwatcher/` and start it:

```bash
cd ~/birdwatcher
docker compose -f docker-compose.prod.yml up -d
```

## 4. Automatic Deploys (GitHub Actions + Tailscale)

Install Tailscale on the server with SSH enabled:

```bash
curl -fsSL https://tailscale.com/install.sh | sh
sudo tailscale up --ssh --advertise-tags=tag:server
```

In Tailscale Admin:

1. **Access Controls** — allow `tag:ci` to SSH into `tag:server`:

```json
{
  "tagOwners": {
    "tag:ci": ["autogroup:admin"],
    "tag:server": ["autogroup:admin"]
  },
  "ssh": [
    {
      "action": "accept",
      "src": ["tag:ci"],
      "dst": ["tag:server"],
      "users": ["autogroup:nonroot"]
    }
  ]
}
```

2. **Settings -> Trust credentials** — add a GitHub OIDC credential scoped to `repo:<owner>/<repo>:ref:refs/heads/main`, scope `auth_keys`, tag `tag:ci`.

In GitHub (**Settings -> Secrets and variables -> Actions**), add:

- **Secrets:** `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ACCOUNT_ID`, `TS_OAUTH_CLIENT_ID`, `TS_AUDIENCE`
- **Variables:** `BIRDWATCHER_URL`, `BIRDWATCHER_MEDIA_URL`, `BIRDWATCHER_API_ORIGIN`, `DEPLOY_HOST` (Tailscale hostname/IP), `DEPLOY_USER` (non-root user with Docker access)

After that, pushes to `main` automatically deploy both the frontend (with your custom domain) and backend.
