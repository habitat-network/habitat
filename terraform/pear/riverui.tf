// River UI (https://riverqueue.com/docs/river-ui), the dashboard for pear's River job
// queue, as its own Cloud Run service behind Identity-Aware Proxy. It runs River's
// official image against pear's database; pear's own migrations (pear-migrate) create
// River's tables, so this service never migrates anything.
//
// IAP is enabled on the Cloud Run service itself (no load balancer):
// https://cloud.google.com/run/docs/securing/identity-aware-proxy-cloud-run
// Only the principals in var.riverui_accessors get through. This project has no
// organization, so IAP needs an OAuth client of ours ("Empty Google Account OAuth
// client ID(s)/secret(s)" until it has one). The client is made in the console and
// kept in the Secret Manager secret below; riverui-iap-oauth.sh stores it and points
// IAP at it, so the client secret never enters Terraform state.

variable "riverui_accessors" {
  description = "Principals allowed through IAP to River UI, such as \"user:someone@example.com\" or \"group:ops@example.com\". Set it in an uncommitted *.auto.tfvars file."
  type        = list(string)
}

locals {
  // Keep in step with the River version in go.mod: River UI reads River's tables, and
  // pear migrates them to the schema of the River version it's built with.
  riverui_image = "${var.region}-docker.pkg.dev/${var.project}/${google_artifact_registry_repository.ghcr.repository_id}/riverqueue/riverui:0.23.0"
}

resource "google_project_service" "iap" {
  service            = "iap.googleapis.com"
  disable_on_destroy = false
}

// Cloud Run only pulls from Artifact Registry (and Docker Hub), so this remote
// repository proxies ghcr.io, where River publishes the image.
resource "google_artifact_registry_repository" "ghcr" {
  repository_id = "ghcr"
  location      = var.region
  format        = "DOCKER"
  mode          = "REMOTE_REPOSITORY"
  description   = "Pull-through cache of ghcr.io"

  remote_repository_config {
    description = "ghcr.io"
    common_repository {
      uri = "https://ghcr.io"
    }
  }
}

// The OAuth client IAP signs people in with: the client's JSON as downloaded from
// Google Auth Platform > Clients. Only the secret lives here; its versions are added
// by riverui-iap-oauth.sh, so the value stays out of state like pear's secrets.
resource "google_secret_manager_secret" "riverui_iap_oauth_client" {
  secret_id = "riverui-iap-oauth-client"

  replication {
    auto {}
  }
}

resource "google_service_account" "riverui" {
  account_id   = "riverui"
  display_name = "River UI"
}

// River UI reaches Cloud SQL through the /cloudsql socket like pear does.
resource "google_project_iam_member" "riverui_cloudsql" {
  project = var.project
  role    = "roles/cloudsql.client"
  member  = google_service_account.riverui.member
}

// The same connection string pear uses (HABITAT_DB). The secret itself is managed
// outside Terraform, like pear's other secrets.
resource "google_secret_manager_secret_iam_member" "riverui_db" {
  secret_id = "projects/${var.project}/secrets/${local.secret_env.HABITAT_DB}"
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.riverui.member
}

resource "google_cloud_run_v2_service" "riverui" {
  provider = google-beta

  name                = "riverui"
  location            = var.region
  ingress             = "INGRESS_TRAFFIC_ALL"
  iap_enabled         = true
  deletion_protection = false

  template {
    service_account = google_service_account.riverui.email

    scaling {
      min_instance_count = 0
      max_instance_count = 1
    }

    volumes {
      name = "cloudsql"
      cloud_sql_instance {
        instances = [local.cloudsql_instance]
      }
    }

    containers {
      image = local.riverui_image

      ports {
        container_port = 8080
      }

      resources {
        limits = {
          cpu    = "1000m"
          memory = "256Mi"
        }
        cpu_idle          = true
        startup_cpu_boost = true
      }

      startup_probe {
        http_get {
          path = "/api/health-checks/minimal"
        }
      }

      volume_mounts {
        name       = "cloudsql"
        mount_path = "/cloudsql"
      }

      env {
        name = "DATABASE_URL"
        value_source {
          secret_key_ref {
            secret  = local.secret_env.HABITAT_DB
            version = "latest"
          }
        }
      }

      env {
        name  = "RIVER_LOG_FORMAT"
        value = "json"
      }
    }
  }

  depends_on = [
    google_project_service.iap,
    google_project_iam_member.riverui_cloudsql,
    google_secret_manager_secret_iam_member.riverui_db,
  ]
}

// IAP calls the service as its service agent, so the agent needs to invoke it.
resource "google_project_service_identity" "iap" {
  provider = google-beta
  service  = "iap.googleapis.com"
}

resource "google_cloud_run_v2_service_iam_member" "riverui_iap_invoker" {
  name     = google_cloud_run_v2_service.riverui.name
  location = google_cloud_run_v2_service.riverui.location
  role     = "roles/run.invoker"
  member   = google_project_service_identity.iap.member
}

resource "google_iap_web_cloud_run_service_iam_binding" "riverui_accessors" {
  location               = google_cloud_run_v2_service.riverui.location
  cloud_run_service_name = google_cloud_run_v2_service.riverui.name
  role                   = "roles/iap.httpsResourceAccessor"
  members                = var.riverui_accessors
}

output "riverui_url" {
  value = google_cloud_run_v2_service.riverui.uri
}
