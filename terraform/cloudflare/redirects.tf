// chalk.habitat.network, drop.habitat.network and home.habitat.network (pear's
// old admin frontend) are retired in favor of app.habitat.network. Each
// hostname 301s to the app root, dropping the old path and query string: the
// old URLs don't map onto app's /g/<org>/... routes.
//
// This is a zone-level Single Redirect (the http_request_dynamic_redirect
// ruleset). Redirect Rules run before Workers, so once this is applied the
// chalk and drop Workers no longer receive traffic and can be deleted.
//
// The chalk rule was created in the dashboard before this resource existed, so
// the entrypoint ruleset is imported by id; keep both rules in this list or an
// apply will remove the ones that are missing.
//
// Note for when the Workers are cleaned up: their custom domains own the
// proxied `AAAA 100::` DNS records for these hostnames, and deleting the
// custom domains deletes those records. Add explicit proxied DNS records for
// these hostnames at the same time, or they stop resolving and these rules
// never fire.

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
