// The demo app: Worker `app-demo` at app-demo.habitat.network with its own D1
// database. As in ../cloudflare, Terraform owns the Worker, its domain and its D1
// database, and wrangler deploys the code: the `demo` environment in
// typescript/apps/app/wrangler.jsonc, deployed by .github/workflows/deploy-demo-app.yml
// on every push to `demo`. That workflow also applies the D1 migrations. wrangler binds
// the database by name, so its id doesn't need to be copied into wrangler.jsonc.
//
// The Worker's secrets (APP_SESSION_SECRET, APP_CREDENTIALS_KEY) are set with
// `wrangler secret put --env demo` and stay out of Terraform.

resource "cloudflare_worker" "app_demo" {
  account_id = var.account_id
  name       = "app-demo"

  // wrangler.jsonc's observability block is what each deploy sets; don't fight it.
  lifecycle {
    ignore_changes = [observability, logpush, subdomain, tags, tail_consumers]
  }
}

resource "cloudflare_d1_database" "app_demo" {
  account_id = var.account_id
  name       = "app-demo"
}

resource "cloudflare_workers_custom_domain" "app_demo" {
  account_id = var.account_id
  zone_id    = local.zone_id
  hostname   = local.app_domain
  service    = cloudflare_worker.app_demo.name
}
