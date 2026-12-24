# Public Cloudflare R2 bucket for Audubon plate images and bird audio ($0 egress).

resource "cloudflare_r2_bucket" "media" {
  account_id    = var.cloudflare_account_id
  name          = var.r2_bucket_name
  location      = var.r2_location
  storage_class = "Standard"
}

resource "cloudflare_r2_custom_domain" "media" {
  account_id  = var.cloudflare_account_id
  bucket_name = cloudflare_r2_bucket.media.name
  domain      = local.media_host
  enabled     = true
  zone_id     = var.cloudflare_zone_id
  min_tls     = "1.2"
}
