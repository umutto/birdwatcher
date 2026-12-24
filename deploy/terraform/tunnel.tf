# Cloud-agnostic Cloudflare Tunnel connecting whichever host runs docker-compose.prod.yml
# to Cloudflare without opening any inbound ports or managing TLS certificates.

resource "random_password" "tunnel_secret" {
  length  = 64
  special = false
}

resource "cloudflare_zero_trust_tunnel_cloudflared" "backend" {
  account_id    = var.cloudflare_account_id
  name          = "birdwatcher-backend"
  config_src    = "cloudflare"
  tunnel_secret = base64encode(random_password.tunnel_secret.result)
}

resource "cloudflare_zero_trust_tunnel_cloudflared_config" "backend" {
  account_id = var.cloudflare_account_id
  tunnel_id  = cloudflare_zero_trust_tunnel_cloudflared.backend.id

  config = {
    ingress = [
      {
        hostname = local.api_origin_host
        service  = "http://catalog:8080"
      },
      {
        service = "http_status:404"
      }
    ]
  }
}

resource "cloudflare_dns_record" "api_origin" {
  zone_id = var.cloudflare_zone_id
  name    = local.api_origin_host
  type    = "CNAME"
  content = "${cloudflare_zero_trust_tunnel_cloudflared.backend.id}.cfargotunnel.com"
  proxied = true
  ttl     = 1
}

data "cloudflare_zero_trust_tunnel_cloudflared_token" "backend" {
  account_id = var.cloudflare_account_id
  tunnel_id  = cloudflare_zero_trust_tunnel_cloudflared.backend.id
}
