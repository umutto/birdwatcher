variable "cloudflare_account_id" {
  description = "Cloudflare Account ID."
  type        = string
}

variable "cloudflare_zone_id" {
  description = "Cloudflare Zone ID for your domain."
  type        = string
}

variable "domain" {
  description = "Root domain managed in Cloudflare (e.g. example.com)."
  type        = string
}

variable "site_subdomain" {
  description = "Subdomain for the public web app and API (e.g. birdwatcher -> birdwatcher.example.com)."
  type        = string
  default     = "birdwatcher"
}

variable "media_subdomain" {
  description = "Subdomain for the R2 media bucket (e.g. media.birdwatcher -> media.birdwatcher.example.com)."
  type        = string
  default     = "media.birdwatcher"
}

variable "api_origin_subdomain" {
  description = "Internal subdomain routed through Cloudflare Tunnel to the backend catalog service."
  type        = string
  default     = "api-origin.birdwatcher"
}

variable "r2_bucket_name" {
  description = "Name of the Cloudflare R2 bucket storing Audubon plates and bird audio."
  type        = string
  default     = "birdwatcher-media"
}

variable "r2_location" {
  description = "Cloudflare R2 location hint (wnam, enam, weur, eeur, apac, oc)."
  type        = string
  default     = "apac"
}

locals {
  site_host       = "${var.site_subdomain}.${var.domain}"
  media_host      = "${var.media_subdomain}.${var.domain}"
  api_origin_host = "${var.api_origin_subdomain}.${var.domain}"
}
