// The demo pear: Cloud Run service `pear-demo` at pear-demo.habitat.network, its
// operator jobs, its blob bucket, and the Cloud Build trigger that deploys the `demo`
// branch to it. It mirrors ../pear/main.tf and ../pear/cloudbuild.tf; see those for
// why each setting is what it is.
//
// Its database is a Neon Postgres database, created and owned in Neon, not here. Its
// connection string is the habitat-demo-pgurl secret, so the service has no Cloud SQL
// volume.
//
// Secrets are referenced by name from Secret Manager and never appear in this repo or
// in state. All but habitat-demo-pgurl are production's; create that one (the Neon
// URL) by hand before the first apply.

locals {
  pear_service_account = "953995456319-compute@developer.gserviceaccount.com"

  // Cloud Run must start a revision when the service is created, before Cloud Build
  // has built the demo branch and migrated its database. This image answers on $PORT
  // until the first build replaces it (the image is ignored below).
  pear_placeholder_image = "us-docker.pkg.dev/cloudrun/container/hello"

  pear_image_repo = "us-west1-docker.pkg.dev/${var.project}/cloud-run-source-deploy/habitat/pear-demo"

  pear_secret_env = merge(
    {
      // The demo's own: its Neon database.
      HABITAT_DB = "habitat-demo-pgurl"

      // Everything else is production's.
      HABITAT_PDS_CRED_ENCRYPT_KEY     = "habitat-pds-cred-encrypt-key"
      HABITAT_CREDENTIAL_KEYSET        = "habitat-credential-keyset"
      HABITAT_OAUTH_CLIENT_SECRET      = "habitat-oauth-client-secret"
      HABITAT_OAUTH_SERVER_SECRET      = "habitat-oauth-server-secret"
      HABITAT_SPACE_SIGNING_KEY        = "habitat-space-signing-key"
      HABITAT_GOOGLE_CLIENT_SECRET     = "habitat-google-client-secret"
      HABITAT_NANGO_SECRET_KEY         = "habitat-nango-secret-key"
      OTEL_EXPORTER_OTLP_HEADERS       = "habitat-otlp-headers"
      HABITAT_EMBEDDER_API_KEY         = "azure-embedder-api-key"
      HABITAT_MCP_GOOGLE_CLIENT_SECRET = "habitat-mcp-google-drive-client-secret"
      HABITAT_MCP_SLACK_CLIENT_SECRET  = "habitat-mcp-slack-client-secret"
      HABITAT_DECISIONS_API_KEY        = "azure-decisions-api-key"
      HABITAT_RERANK_API_KEY           = "azure-rerank-api-key"
    },
    var.search_enabled ? { HABITAT_MEILISEARCH_API_KEY = "habitat-meilisearch-key" } : {},
  )

  pear_plain_env = merge(
    {
      HABITAT_DOMAIN       = local.pear_domain
      HABITAT_BLOB_BUCKET  = "gs://${google_storage_bucket.pear_demo_blobs.name}"
      OTEL_SERVICE_NAME    = "pear-demo"
      HABITAT_EMBEDDER_URL = "https://habitat-network-dev.openai.azure.com/openai/v1/embeddings"
      // The Google clients need https://pear-demo.habitat.network's callbacks added
      // to their redirect URIs in the Google Cloud console.
      HABITAT_GOOGLE_CLIENT_ID     = "953995456319-667186r9ng84t5m4ibdne3380idub1ha.apps.googleusercontent.com"
      HABITAT_MCP_GOOGLE_CLIENT_ID = "953995456319-64eika35n8v6ve30fi5p2jq3t1qp12k0.apps.googleusercontent.com"
      HABITAT_MCP_SLACK_CLIENT_ID  = "12439309385335.12527812000899"
      OTEL_EXPORTER_OTLP_ENDPOINT  = "https://otlp-gateway-prod-us-west-0.grafana.net/otlp"
      HABITAT_EMBEDDER_MODEL       = "text-embedding-3-small"
      HABITAT_EMBEDDER_DIMENSIONS  = "1536"
      HABITAT_DECISIONS_URL        = "https://habitat-network-dev.services.ai.azure.com/providers/microsoft/v1/systemone"
      HABITAT_DECISIONS_MODEL      = "Microsoft-Decision-1"
      HABITAT_RERANK_URL           = "https://habitat-network-dev.services.ai.azure.com/providers/cohere"
      HABITAT_RERANK_MODEL         = "Cohere-rerank-v5-pro"
    },
    var.search_enabled ? {
      HABITAT_MEILISEARCH_URL = data.terraform_remote_state.meilisearch.outputs.meilisearch_url
      HABITAT_SEARCH_INDEX    = "demo_space_records"
    } : {},
  )
}

resource "google_storage_bucket" "pear_demo_blobs" {
  name                        = "pear-demo-blobs"
  location                    = "US"
  storage_class               = "STANDARD"
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"

  soft_delete_policy {
    retention_duration_seconds = 604800
  }
}

resource "google_cloud_run_v2_service" "pear_demo" {
  name                 = "pear-demo"
  location             = var.region
  ingress              = "INGRESS_TRAFFIC_ALL"
  invoker_iam_disabled = true // public; PDS OAuth redirects need this.
  deletion_protection  = false

  template {
    service_account                  = local.pear_service_account
    timeout                          = "3600s"
    max_instance_request_concurrency = 500
    session_affinity                 = true

    // Meilisearch is internal-only; Neon and everything else public egress directly.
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

    containers {
      image = local.pear_placeholder_image

      ports {
        name           = "http1"
        container_port = 8000
      }

      resources {
        limits = {
          cpu    = "1000m"
          memory = "512Mi"
        }
        cpu_idle          = true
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

      dynamic "env" {
        for_each = local.pear_plain_env
        content {
          name  = env.key
          value = env.value
        }
      }

      dynamic "env" {
        for_each = local.pear_secret_env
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

// pear-demo-migrate applies migrations (Cloud Build runs it before each deploy);
// pear-demo-run runs task subcommands:
//
//   gcloud run jobs execute pear-demo-run --region us-west1 --args=run,<task>,<task args...>
resource "google_cloud_run_v2_job" "pear_demo" {
  for_each = {
    migrate = { args = ["migrate"], timeout = "1800s", memory = "512Mi" }
    run     = { args = ["run", "--help"], timeout = "21600s", memory = "1024Mi" }
  }

  name                = "pear-demo-${each.key}"
  location            = var.region
  deletion_protection = false

  template {
    template {
      service_account = local.pear_service_account
      timeout         = each.value.timeout
      max_retries     = 0

      vpc_access {
        network_interfaces {
          network    = "default"
          subnetwork = "default"
        }
        egress = "PRIVATE_RANGES_ONLY"
      }

      containers {
        image   = local.pear_placeholder_image
        command = ["/app/pear"]
        args    = each.value.args

        resources {
          limits = {
            cpu    = "1000m"
            memory = each.value.memory
          }
        }

        dynamic "env" {
          for_each = local.pear_plain_env
          content {
            name  = env.key
            value = env.value
          }
        }

        dynamic "env" {
          for_each = local.pear_secret_env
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

// Builds cmd/pear/Dockerfile on every push to `demo`, migrates the Neon database with
// pear-demo-migrate, then rolls pear-demo onto the new image. Run it by hand
// (gcloud builds triggers run pear-demo --branch=demo --region=us-west1) for the first
// deploy, or after a push that touched none of included_files.
resource "google_cloudbuild_trigger" "pear_demo" {
  name               = "pear-demo"
  description        = "Build the demo branch and deploy it to Cloud Run service pear-demo"
  location           = var.region
  service_account    = "projects/${var.project}/serviceAccounts/${local.pear_service_account}"
  include_build_logs = "INCLUDE_BUILD_LOGS_WITH_STATUS"
  included_files     = ["internal/**", "cmd/pear/**", "go.mod", "go.sum"]

  repository_event_config {
    repository = "projects/${var.project}/locations/${var.region}/connections/github/repositories/habitat-network-habitat"

    push {
      branch = "^demo$"
    }
  }

  build {
    images  = ["${local.pear_image_repo}:$COMMIT_SHA"]
    timeout = "1800s"

    options {
      logging = "CLOUD_LOGGING_ONLY"
    }

    step {
      name = "gcr.io/cloud-builders/docker"
      id   = "Build"
      args = ["build", "-t", "${local.pear_image_repo}:$COMMIT_SHA", ".", "-f", "cmd/pear/Dockerfile"]
      env  = ["DOCKER_BUILDKIT=1"]
    }

    step {
      name = "gcr.io/cloud-builders/docker"
      id   = "Push"
      args = ["push", "${local.pear_image_repo}:$COMMIT_SHA"]
    }

    step {
      name       = "gcr.io/google.com/cloudsdktool/cloud-sdk:slim"
      id         = "UpdateJobs"
      entrypoint = "bash"
      args       = ["-c", "for job in ${join(" ", [for j in google_cloud_run_v2_job.pear_demo : j.name])}; do gcloud run jobs update $$job --image=${local.pear_image_repo}:$COMMIT_SHA --region=${var.region} --quiet || exit 1; done"]
    }

    step {
      name       = "gcr.io/google.com/cloudsdktool/cloud-sdk:slim"
      id         = "Migrate"
      entrypoint = "gcloud"
      args       = ["run", "jobs", "execute", google_cloud_run_v2_job.pear_demo["migrate"].name, "--region=${var.region}", "--wait", "--quiet"]
    }

    step {
      name       = "gcr.io/google.com/cloudsdktool/cloud-sdk:slim"
      id         = "Deploy"
      entrypoint = "gcloud"
      args       = ["run", "services", "update", google_cloud_run_v2_service.pear_demo.name, "--image=${local.pear_image_repo}:$COMMIT_SHA", "--labels=commit-sha=$COMMIT_SHA,gcb-build-id=$BUILD_ID", "--region=${var.region}", "--quiet"]
    }
  }
}

// pear-demo.habitat.network. Cloud Run domain mappings need the caller to be a
// verified owner of habitat.network in Search Console, so add the Terraform service
// account (../ci) there as an owner before the first apply.
resource "google_cloud_run_domain_mapping" "pear_demo" {
  name     = local.pear_domain
  location = var.region

  metadata {
    namespace = var.project
  }

  spec {
    route_name = google_cloud_run_v2_service.pear_demo.name
  }
}

resource "cloudflare_dns_record" "pear_demo" {
  zone_id = local.zone_id
  name    = local.pear_domain
  type    = "CNAME"
  content = "ghs.googlehosted.com"
  ttl     = 1
  proxied = false
  comment = "cloud run: pear-demo (terraform/demo)"
}
