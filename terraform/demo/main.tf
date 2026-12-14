// The demo instance: its own pear on Cloud Run (pear.tf) and its own app Worker on
// Cloudflare (app.tf), both deployed from the `demo` branch. It shares the GCP project,
// the Meilisearch VM and the habitat.network zone with production, and nothing else:
// its database is a Neon Postgres database, and its blobs, secrets, D1 database and
// Durable Objects are its own.
//
// Separate root module from ../pear and ../cloudflare so the demo can't change
// production's state and production's applies don't wait on the demo.

terraform {
  required_version = ">= 1.6"

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 6.0"
    }
    cloudflare = {
      source  = "cloudflare/cloudflare"
      version = "~> 5.0"
    }
  }

  backend "gcs" {
    bucket = "virtual-charger-477003-g0-tfstate"
    prefix = "demo"
  }
}

variable "project" {
  type    = string
  default = "virtual-charger-477003-g0"
}

variable "region" {
  type    = string
  default = "us-west1"
}

variable "account_id" {
  type = string
  // Cloudflare account id; not a secret (see ../cloudflare/main.tf).
  default = "9d89c4466d31f841cc873ba3a8651df7"
}

// Search shares production's Meilisearch VM under its own index
// (HABITAT_SEARCH_INDEX). Leave it off until the demo branch has the
// --search_index flag: a pear without it writes to production's index.
variable "search_enabled" {
  type    = bool
  default = false
}

locals {
  zone_id = "1970110c60211b179bb53b7e49dab8d6"

  pear_domain = "pear-demo.habitat.network"
  app_domain  = "app-demo.habitat.network"
}

provider "google" {
  project = var.project
  region  = var.region
}

// Authenticate with CLOUDFLARE_API_TOKEN.
provider "cloudflare" {}

data "terraform_remote_state" "meilisearch" {
  backend = "gcs"
  config = {
    bucket = "virtual-charger-477003-g0-tfstate"
    prefix = "meilisearch"
  }
}

output "pear_url" {
  value = "https://${local.pear_domain}"
}

output "app_url" {
  value = "https://${local.app_domain}"
}
