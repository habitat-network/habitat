// chalk.habitat.network, drop.habitat.network and home.habitat.network (pear's
// old admin frontend) are retired in favor of app.habitat.network. Each
// hostname 301s to the app root, dropping the old path and query string: the
// old URLs don't map onto app's /g/<org>/... routes.
//
// This is a zone-level Single Redirect (the http_request_dynamic_redirect
// ruleset). Redirect Rules run before Workers and need no origin behind them,
// so the chalk and drop Workers and their D1 databases are gone and these
// rules are all that remains for those hostnames.
//
// A rule only fires if the hostname resolves. The Workers custom domains used
// to own the proxied `AAAA 100::` placeholder records for chalk and drop, and
// deleting those custom domains deleted the records too, so the aaaa_chalk and
// aaaa_drop resources below recreate them: proxied, with no origin, so traffic
// reaches the edge and these rules answer it.
//
// The chalk rule was created in the dashboard before this resource existed, so
// the entrypoint ruleset is imported by id; keep both rules in this list or an
// apply will remove the ones that are missing.

import {
  to = cloudflare_ruleset.redirects
  id = "zones/${local.zone_id}/a56a0c9f26fa4aa8a7e3dd971f983381"
}

resource "cloudflare_ruleset" "redirects" {
  zone_id = local.zone_id
  name    = "default"
  kind    = "zone"
  phase   = "http_request_dynamic_redirect"

  rules = [
    {
      action      = "redirect"
      description = "Redirect from chalk"
      enabled     = true
      expression  = "(http.request.full_uri wildcard r\"https://chalk.habitat.network/*\")"
      action_parameters = {
        from_value = {
          status_code           = 301
          preserve_query_string = false
          target_url = {
            expression = "wildcard_replace(http.request.full_uri, r\"https://chalk.habitat.network/*\", r\"https://app.habitat.network\")"
          }
        }
      }
    },
    {
      action      = "redirect"
      description = "Redirect from drop"
      enabled     = true
      expression  = "(http.request.full_uri wildcard r\"https://drop.habitat.network/*\")"
      action_parameters = {
        from_value = {
          status_code           = 301
          preserve_query_string = false
          target_url = {
            expression = "wildcard_replace(http.request.full_uri, r\"https://drop.habitat.network/*\", r\"https://app.habitat.network\")"
          }
        }
      }
    },
    {
      action      = "redirect"
      description = "Redirect from home"
      enabled     = true
      expression  = "(http.request.full_uri wildcard r\"https://home.habitat.network/*\")"
      action_parameters = {
        from_value = {
          status_code           = 301
          preserve_query_string = false
          target_url = {
            expression = "wildcard_replace(http.request.full_uri, r\"https://home.habitat.network/*\", r\"https://app.habitat.network\")"
          }
        }
      }
    },
  ]
}

// Placeholder records for the retired hostnames: proxied so the edge answers,
// with 100:: (the Workers custom domain convention) as a discard origin. The
// redirect rules above match before any origin is contacted.
resource "cloudflare_dns_record" "aaaa_chalk" {
  zone_id = local.zone_id
  name    = "chalk.habitat.network"
  type    = "AAAA"
  content = "100::"
  ttl     = 1
  proxied = true
  comment = "Placeholder for the chalk redirect; no origin"
}

resource "cloudflare_dns_record" "aaaa_drop" {
  zone_id = local.zone_id
  name    = "drop.habitat.network"
  type    = "AAAA"
  content = "100::"
  ttl     = 1
  proxied = true
  comment = "Placeholder for the drop redirect; no origin"
}
