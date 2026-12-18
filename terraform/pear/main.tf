// The `pear` Cloud Run service. It was created by hand with gcloud and imported here.
//
// Cloud Build (trigger 97bca61b) redeploys it on every push with
// `gcloud run services update --image=...`, so the image and the labels/annotations
// Cloud Build stamps on each revision are ignored below. Everything else is managed here.
//
// Secrets are referenced by name from Secret Manager and never appear in this repo or in
// state. The secret resources and their values are managed outside Terraform.

terraform {
  required_version = ">= 1.6"

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 6.0"
    }
    // Only for iap_enabled on the riverui service (riverui.tf), which the GA
    // provider gains in 7.x.
    google-beta = {
      source  = "hashicorp/google-beta"
      version = "~> 6.0"
    }
  }

  backend "gcs" {
    bucket = "virtual-charger-477003-g0-tfstate"
    prefix = "pear"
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

// Meilisearch's VM address comes from ../meilisearch; apply that first.
data "terraform_remote_state" "meilisearch" {
  backend = "gcs"
  config = {
    bucket = "virtual-charger-477003-g0-tfstate"
    prefix = "meilisearch"
  }
}

locals {
  cloudsql_instance = "virtual-charger-477003-g0:us-west1:pear-db-usw1"

  secret_env = {
    HABITAT_DB                              = "habitat-pgurl"
    HABITAT_PDS_CRED_ENCRYPT_KEY            = "habitat-pds-cred-encrypt-key"
    HABITAT_CREDENTIAL_KEYSET               = "habitat-credential-keyset"
    HABITAT_OAUTH_CLIENT_SECRET             = "habitat-oauth-client-secret"
    HABITAT_OAUTH_SERVER_SECRET             = "habitat-oauth-server-secret"
    HABITAT_GOOGLE_CLIENT_SECRET            = "habitat-google-client-secret"
    HABITAT_SPACE_SIGNING_KEY               = "habitat-space-signing-key"
    HABITAT_NANGO_SECRET_KEY                = "habitat-nango-secret-key"
    OTEL_EXPORTER_OTLP_HEADERS              = "habitat-otlp-headers"
    HABITAT_MEILISEARCH_API_KEY             = "habitat-meilisearch-key"
    HABITAT_EMBEDDER_API_KEY                = "azure-embedder-api-key"
    HABITAT_CREDENTIAL_GOOGLE_CLIENT_SECRET = "habitat-mcp-google-drive-client-secret"
    HABITAT_CREDENTIAL_SLACK_CLIENT_SECRET  = "habitat-mcp-slack-client-secret"
    HABITAT_DECISIONS_API_KEY               = "azure-decisions-api-key"
    HABITAT_RERANK_API_KEY                  = "azure-rerank-api-key"
  }

  plain_env = {
    HABITAT_DOMAIN                      = "pear.habitat.network"
    HABITAT_HIVE_DOMAIN                 = "id.habitat.network"
    HABITAT_BLOB_BUCKET                 = "gs://pear-blobs"
    HABITAT_GOOGLE_CLIENT_ID            = "953995456319-667186r9ng84t5m4ibdne3380idub1ha.apps.googleusercontent.com"
    HABITAT_CREDENTIAL_GOOGLE_CLIENT_ID = "953995456319-64eika35n8v6ve30fi5p2jq3t1qp12k0.apps.googleusercontent.com"
    HABITAT_CREDENTIAL_SLACK_CLIENT_ID  = "12439309385335.12527812000899"
    OTEL_EXPORTER_OTLP_ENDPOINT         = "https://otlp-gateway-prod-us-west-0.grafana.net/otlp"
    HABITAT_MEILISEARCH_URL             = data.terraform_remote_state.meilisearch.outputs.meilisearch_url
    HABITAT_EMBEDDER_URL                = "https://habitat-network-dev.openai.azure.com/openai/v1/embeddings"
    HABITAT_EMBEDDER_MODEL              = "text-embedding-3-small"
    HABITAT_EMBEDDER_DIMENSIONS         = "1536"
    HABITAT_DECISIONS_URL               = "https://habitat-network-dev.services.ai.azure.com/providers/microsoft/v1/systemone"
    HABITAT_DECISIONS_MODEL             = "Microsoft-Decision-1"
    HABITAT_RERANK_URL                  = "https://habitat-network-dev.services.ai.azure.com/providers/cohere"
    HABITAT_RERANK_MODEL                = "Cohere-rerank-v5-pro"
  }
}

provider "google" {
  project = var.project
  region  = var.region
}

provider "google-beta" {
  project = var.project
  region  = var.region
}

resource "google_cloud_run_v2_service" "pear" {
  name                 = "pear"
  location             = var.region
  ingress              = "INGRESS_TRAFFIC_ALL"
  invoker_iam_disabled = true // public without an allUsers IAM binding; PDS OAuth redirects need this.
  deletion_protection  = true

  template {
    service_account = "953995456319-compute@developer.gserviceaccount.com"
    // Websocket streams (network.habitat.space.subscribe, internal/spacestream)
    // are long-lived HTTP requests, so they sit on the request timeout: the
    // Cloud Run websockets doc (https://cloud.google.com/run/docs/triggering/websockets)
    // says streams are subject to it, defaults to 5 minutes, and allows up to
    // 60 minutes. Clients (typescript/apps/app's OrgStream/Jetstream) handle
    // reconnects when a stream ends anyway.
    timeout = "3600s"
    // Websocket streams occupy a concurrency slot for their whole lifetime, so
    // this is the cap that governs them. pear's streams are cheap (a goroutine
    // waiting on the space log, woken by writes), so 500 is roomy for an
    // instance with 1 CPU and 512Mi.
    max_instance_request_concurrency = 500
    // Best effort per the websockets doc: reconnecting websocket clients land
    // on the same instance where possible. pear is built to work across
    // instances anyway (spacestream streams share the host's event log, polled
    // every 2s), so this is belt-and-suspenders.
    session_affinity = true

    // Direct VPC egress so pear can reach the internal-only Meilisearch VM. Only private
    // ranges go through the VPC; public traffic (PDSes, OTLP, Google) egresses directly.
    vpc_access {
      network_interfaces {
        network    = "default"
        subnetwork = "default"
      }
      egress = "PRIVATE_RANGES_ONLY"
    }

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
      image = "us-west1-docker.pkg.dev/virtual-charger-477003-g0/cloud-run-source-deploy/habitat/habitat:57dee7c3de2fda41676ff9c8606c045b0f39caeb"

      ports {
        // Cloud Run serves WebSockets over HTTP/1.1 only; the doc says not to
        // enable HTTP/2 end-to-end. pear's port is therefore named "http1" and
        // stays there.
        name           = "http1"
        container_port = 8000
      }

      resources {
        limits = {
          cpu    = "1000m"
          memory = "512Mi"
        }
        cpu_idle          = true // request-based CPU throttling
        startup_cpu_boost = true
      }

      startup_probe {
        failure_threshold = 1
        period_seconds    = 240
        timeout_seconds   = 240
        tcp_socket {
          port = 8000
        }
      }

      volume_mounts {
        name       = "cloudsql"
        mount_path = "/cloudsql"
      }

      dynamic "env" {
        for_each = local.plain_env
        content {
          name  = env.key
          value = env.value
        }
      }

      dynamic "env" {
        for_each = local.secret_env
        content {
          name = env.key
          value_source {
            secret_key_ref {
              secret  = env.value
              version = "latest"
            }
          }
        }
      }
    }
  }

  traffic {
    type    = "TRAFFIC_TARGET_ALLOCATION_TYPE_LATEST"
    percent = 100
  }

  lifecycle {
    ignore_changes = [
      template[0].containers[0].image,
      template[0].labels,
      template[0].annotations,
      labels,
      annotations,
      client,
      client_version,
    ]
  }
}

// Cloud Run jobs that run the pear image's operator commands: `migrate` applies database
// migrations and `run <task>` runs a task subcommand from cmd/pear/tasks.go (backfills,
// reindexing). They
// share the service's environment, secrets, Cloud SQL and VPC wiring. Run one with
//
//   gcloud run jobs execute pear-run --region us-west1 --args=run,<task>,<task args...>
//
// The jobs' image is ignored below like the service's: the Cloud Build trigger (cloudbuild.tf)
// points them at each new image and executes pear-migrate before the services are updated, so
// the service itself never migrates. Apply this before the
// first build that includes those steps, since the jobs must exist.
resource "google_cloud_run_v2_job" "pear_migrate" {
  name                = "pear-migrate"
  location            = var.region
  deletion_protection = true

  template {
    template {
      service_account = "953995456319-compute@developer.gserviceaccount.com"
      timeout         = "1800s"
      max_retries     = 0

      vpc_access {
        network_interfaces {
          network    = "default"
          subnetwork = "default"
        }
        egress = "PRIVATE_RANGES_ONLY"
      }

      volumes {
        name = "cloudsql"
        cloud_sql_instance {
          instances = [local.cloudsql_instance]
        }
      }

      containers {
        image   = google_cloud_run_v2_service.pear.template[0].containers[0].image
        command = ["/app/pear"]
        args    = ["migrate"]

        resources {
          limits = {
            cpu    = "1000m"
            memory = "512Mi"
          }
        }

        volume_mounts {
          name       = "cloudsql"
          mount_path = "/cloudsql"
        }

        dynamic "env" {
          for_each = local.plain_env
          content {
            name  = env.key
            value = env.value
          }
        }

        dynamic "env" {
          for_each = local.secret_env
          content {
            name = env.key
            value_source {
              secret_key_ref {
                secret  = env.value
                version = "latest"
              }
            }
          }
        }
      }
    }
  }

  lifecycle {
    ignore_changes = [
      template[0].template[0].containers[0].image,
      template[0].labels,
      template[0].annotations,
      labels,
      annotations,
      client,
      client_version,
    ]
  }
}

// `pear run` with no task prints usage; pass the task with --args at execute time.
resource "google_cloud_run_v2_job" "pear_run" {
  name                = "pear-run"
  location            = var.region
  deletion_protection = true

  template {
    template {
      service_account = "953995456319-compute@developer.gserviceaccount.com"
      // Backfills can be long; Cloud Run jobs allow up to 24h.
      timeout     = "21600s"
      max_retries = 0

      vpc_access {
        network_interfaces {
          network    = "default"
          subnetwork = "default"
        }
        egress = "PRIVATE_RANGES_ONLY"
      }

      volumes {
        name = "cloudsql"
        cloud_sql_instance {
          instances = [local.cloudsql_instance]
        }
      }

      containers {
        image   = google_cloud_run_v2_service.pear.template[0].containers[0].image
        command = ["/app/pear"]
        args    = ["run", "--help"]

        resources {
          limits = {
            cpu    = "1000m"
            memory = "1024Mi"
          }
        }

        volume_mounts {
          name       = "cloudsql"
          mount_path = "/cloudsql"
        }

        dynamic "env" {
          for_each = local.plain_env
          content {
            name  = env.key
            value = env.value
          }
        }

        dynamic "env" {
          for_each = local.secret_env
          content {
            name = env.key
            value_source {
              secret_key_ref {
                secret  = env.value
                version = "latest"
              }
            }
          }
        }
      }
    }
  }

  lifecycle {
    ignore_changes = [
      template[0].template[0].containers[0].image,
      template[0].template[0].containers[0].args,
      template[0].labels,
      template[0].annotations,
      labels,
      annotations,
      client,
      client_version,
    ]
  }
}
