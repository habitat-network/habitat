// What .github/workflows/terraform-plan.yml and
// terraform-apply.yml signs in to GCP as: a Workload Identity
// Federation pool trusting GitHub Actions' OIDC tokens from habitat-network/habitat,
// and two service accounts.
//
// - terraform-plan reads everything (plans on pull requests, -lock=false). Any
//   workflow run in the repository may use it, pull requests included.
// - terraform-apply changes everything. Only runs on refs/heads/main may use it.
//
// Bootstrap: apply this module by hand once (the workflow can't sign in before it
// exists), then set the repository variables GCP_WORKLOAD_IDENTITY_PROVIDER,
// GCP_PLAN_SERVICE_ACCOUNT and GCP_APPLY_SERVICE_ACCOUNT from the outputs. After
// that the workflow plans and applies this module like the others.

terraform {
  required_version = ">= 1.6"

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 6.0"
    }
  }

  backend "gcs" {
    bucket = "virtual-charger-477003-g0-tfstate"
    prefix = "ci"
  }
}

variable "project" {
  type    = string
  default = "virtual-charger-477003-g0"
}

variable "github_repository" {
  type    = string
  default = "habitat-network/habitat"
}

locals {
  state_bucket = "virtual-charger-477003-g0-tfstate"
}

provider "google" {
  project = var.project
}

resource "google_project_service" "iam_credentials" {
  service            = "iamcredentials.googleapis.com"
  disable_on_destroy = false
}

resource "google_iam_workload_identity_pool" "github" {
  workload_identity_pool_id = "github"
  display_name              = "GitHub Actions"
}

resource "google_iam_workload_identity_pool_provider" "github" {
  workload_identity_pool_id          = google_iam_workload_identity_pool.github.workload_identity_pool_id
  workload_identity_pool_provider_id = "habitat"
  display_name                       = "habitat-network/habitat"

  attribute_mapping = {
    "google.subject"       = "assertion.sub"
    "attribute.repository" = "assertion.repository"
    "attribute.ref"        = "assertion.ref"
  }
  // Tokens from any other repository are refused outright.
  attribute_condition = "assertion.repository == '${var.github_repository}'"

  oidc {
    issuer_uri = "https://token.actions.githubusercontent.com"
  }
}

locals {
  pool = "principalSet://iam.googleapis.com/${google_iam_workload_identity_pool.github.name}"
}

resource "google_service_account" "plan" {
  account_id   = "terraform-plan"
  display_name = "Terraform plan (GitHub Actions)"
}

resource "google_service_account" "apply" {
  account_id   = "terraform-apply"
  display_name = "Terraform apply (GitHub Actions, main only)"
}

resource "google_service_account_iam_member" "plan_wif" {
  service_account_id = google_service_account.plan.name
  role               = "roles/iam.workloadIdentityUser"
  member             = "${local.pool}/attribute.repository/${var.github_repository}"
}

resource "google_service_account_iam_member" "apply_wif" {
  service_account_id = google_service_account.apply.name
  role               = "roles/iam.workloadIdentityUser"
  member             = "${local.pool}/attribute.ref/refs/heads/main"
}

// Plan refreshes every resource, including IAM policies and secret metadata (never
// secret values), and reads state, which holds the Meilisearch master key.
resource "google_project_iam_member" "plan" {
  for_each = toset([
    "roles/viewer",
    "roles/iam.securityReviewer",
    "roles/secretmanager.viewer",
  ])
  project = var.project
  role    = each.value
  member  = google_service_account.plan.member
}

resource "google_storage_bucket_iam_member" "plan_state" {
  bucket = local.state_bucket
  role   = "roles/storage.objectViewer"
  member = google_service_account.plan.member
}

// Applying these modules creates service accounts, IAM bindings, IAP settings and
// Cloud Run services across the project, so the apply account is an owner.
resource "google_project_iam_member" "apply" {
  project = var.project
  role    = "roles/owner"
  member  = google_service_account.apply.member
}

output "workload_identity_provider" {
  value = google_iam_workload_identity_pool_provider.github.name
}

output "plan_service_account" {
  value = google_service_account.plan.email
}

output "apply_service_account" {
  value = google_service_account.apply.email
}
