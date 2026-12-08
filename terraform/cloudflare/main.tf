// Cloudflare resources for habitat.network, imported from the live account.
//
// Worker *code* is deployed by wrangler (see each app's wrangler.jsonc) and is not managed
// here; Terraform owns the custom domains, routes, DNS records and D1 databases around it.
// The proxied `100::` AAAA records are created by Workers custom domains and live with them.
//
// Authenticate with CLOUDFLARE_API_TOKEN; the zone and account ids are not
// secrets and are committed below.

terraform {
  required_version = ">= 1.6"

  required_providers {
    cloudflare = {
      source  = "cloudflare/cloudflare"
      version = "~> 5.0"
    }
  }

  backend "gcs" {
    bucket = "virtual-charger-477003-g0-tfstate"
    prefix = "cloudflare"
  }
}

variable "account_id" {
  type = string
  // The account's 32-hex id, as shown in the dashboard URL and API paths. Not
  // a secret (same as local.zone_id), so it lives here rather than in
  // TF_VAR_account_id. Set -var to override.
  default = "9d89c4466d31f841cc873ba3a8651df7"
}

locals {
  zone_id = "1970110c60211b179bb53b7e49dab8d6"

  // hostname => worker script name
  custom_domains = {
    "id.habitat.network"    = { id = "2b0edd23c5285614b82afd72a35826c751dc1174", service = "polished-salad-1db9" }
    "home.habitat.network"  = { id = "86544829fb7a96a5ffe7d54ddb697017f4e27e90", service = "frontend" }
    "api.habitat.network"   = { id = "81b54991379ba4767e4c88db1d2adc2f0375896f", service = "api-docs" }
    "chalk.habitat.network" = { id = "8c33dd5165a88a977fbb4aba0c358bafbed80ee9", service = "chalk" }
    "drop.habitat.network"  = { id = "7a900e229a1956b7c27d47747fc35af5110b55ed", service = "drop" }
    "brain.habitat.network" = { id = "ca5f06a6bea33102e1ab94e0109ae34df630a761", service = "brain" }
  }

  d1_databases = {
    brain = "57434a39-0d31-48db-8f4a-2522d07b45b6"
    drop  = "6b294689-d211-48c5-ba18-7c96d912fccc"
    chalk = "d8d8fd58-088a-47c7-8c24-7ec9e6483204"
    app   = "4e6dd98d-9e14-48f6-b92a-4f4f97022deb"
  }
}

provider "cloudflare" {}

import {
  for_each = local.custom_domains
  to       = cloudflare_workers_custom_domain.this[each.key]
  id       = "${var.account_id}/${each.value.id}"
}

resource "cloudflare_workers_custom_domain" "this" {
  for_each    = local.custom_domains
  account_id  = var.account_id
  zone_id     = local.zone_id
  hostname    = each.key
  service     = each.value.service
  environment = "production"
}

import {
  to = cloudflare_workers_route.id_well_known
  id = "${local.zone_id}/11ce72d67aeb49b8847afd53b8271c22"
}

resource "cloudflare_workers_route" "id_well_known" {
  zone_id = local.zone_id
  pattern = "https://*.id.habitat.network/.well-known/*"
  script  = "polished-salad-1db9"
}

import {
  for_each = local.d1_databases
  to       = cloudflare_d1_database.this[each.key]
  id       = "${var.account_id}/${each.value}"
}

resource "cloudflare_d1_database" "this" {
  for_each   = local.d1_databases
  account_id = var.account_id
  name       = each.key

  // Live usage stats; they change as the apps write data.
  lifecycle {
    ignore_changes = [file_size, num_tables, version]
  }
}

import {
  to = cloudflare_d1_database.this["app"]
  id = "${var.account_id}/4e6dd98d-9e14-48f6-b92a-4f4f97022deb"
}

// app.habitat.network is the "app" app's own hostname (wrangler.jsonc's
// APP_BASE_URL). It doesn't exist in the account yet, so this creates it;
// the other app custom domains are imported into the map above.
resource "cloudflare_workers_custom_domain" "app" {
  account_id  = var.account_id
  zone_id     = local.zone_id
  hostname    = "app.habitat.network"
  service     = "app"
  environment = "production"
}

// Trace sampling rules for the habitat.network zone, first match wins. This
// resource owns the zone's whole rule list: rules added in the dashboard are
// replaced on apply.
resource "cloudflare_zone_tracing_rules" "this" {
  zone_id = local.zone_id
  rules = [{
    // The app proxies PostHog at /relay-7f3a/ (typescript/apps/app
    // src/routes/relay-7f3a.$.ts). Those requests are only analytics traffic,
    // so keep them out of traces.
    description = "Skip the app's PostHog proxy"
    enabled     = true
    expression  = "http.host eq \"app.habitat.network\" and starts_with(http.request.uri.path, \"/relay-7f3a/\")"
    action      = "set_trace_settings"
    action_parameters = {
      sampling_ratio = 0
    }
  }]
}
