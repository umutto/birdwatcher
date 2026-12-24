output "site_url" {
  description = "Public site URL (use as VITE_SITE_URL and GitHub Actions variable BIRDWATCHER_URL)."
  value       = "https://${local.site_host}"
}

output "media_url" {
  description = "Public R2 media URL (use as VITE_MEDIA_BASE_URL)."
  value       = "https://${local.media_host}"
}

output "api_origin_url" {
  description = "Backend origin URL routed through Cloudflare Tunnel (use as API_ORIGIN in the frontend Worker)."
  value       = "https://${local.api_origin_host}"
}

output "r2_bucket_name" {
  description = "Name of the Cloudflare R2 media bucket."
  value       = cloudflare_r2_bucket.media.name
}

output "tunnel_id" {
  description = "ID of the Cloudflare Tunnel."
  value       = cloudflare_zero_trust_tunnel_cloudflared.backend.id
}

output "tunnel_token" {
  description = "Token for cloudflared on your backend host (set as CLOUDFLARE_TUNNEL_TOKEN in .env)."
  value       = data.cloudflare_zero_trust_tunnel_cloudflared_token.backend.token
  sensitive   = true
}
