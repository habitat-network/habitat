#!/usr/bin/env bash
# Points riverui's IAP at its OAuth client. Terraform can't do this step: the
# google provider pinned here has no client fields on google_iap_settings, and
# the 7.x ones store the client secret in state (no write-only variant). The
# OAuth client itself must be created in the console, since this project has no
# organization and Google shut down the IAP OAuth Admin API.
#
# One-time setup:
#   1. Google Auth Platform > Branding: audience External (add yourself as a
#      test user while it's in Testing).
#   2. Google Auth Platform > Clients > Create client > Web application, with
#      redirect URI https://iap.googleapis.com/v1/oauth/clientIds/CLIENT_ID:handleRedirect
#      (CLIENT_ID is the new client's ID). Download its JSON.
#   3. terraform/pear/riverui-iap-oauth.sh store ~/Downloads/client_secret_....json
#      then delete the downloaded file.
#
# Usage:
#   riverui-iap-oauth.sh store FILE   add FILE (the client's JSON) as a new version of
#                                     the Secret Manager secret, then apply it
#   riverui-iap-oauth.sh apply        apply the secret's latest version to riverui's IAP
#
# The client secret only passes through gcloud and a 0600 temp file that's
# removed on exit; nothing is printed.
set -euo pipefail

project=virtual-charger-477003-g0
region=us-west1
service=riverui
secret=riverui-iap-oauth-client # google_secret_manager_secret.riverui_iap_oauth_client

apply() {
  local client
  client=$(gcloud secrets versions access latest --secret="$secret" --project="$project")
  tmp=$(mktemp)
  trap 'rm -f "$tmp"' EXIT
  chmod 600 "$tmp"
  jq -er '.web // .installed | "accessSettings:\n  oauthSettings:\n    clientId: \(.client_id | @json)\n    clientSecret: \(.client_secret | @json)"' \
    <<<"$client" >"$tmp"
  gcloud iap settings set "$tmp" --project="$project" \
    --resource-type=cloud-run --region="$region" --service="$service" >/dev/null
  echo "IAP on $service now uses OAuth client $(jq -r '(.web // .installed).client_id' <<<"$client")"
}

case "${1:-}" in
store)
  file=${2:?usage: $0 store FILE}
  jq -e '(.web // .installed) | .client_id and .client_secret' "$file" >/dev/null ||
    { echo "$file isn't an OAuth client JSON (no web.client_id/client_secret)" >&2; exit 1; }
  gcloud secrets versions add "$secret" --project="$project" --data-file="$file" >/dev/null
  echo "Stored a new version of $secret"
  apply
  ;;
apply) apply ;;
*)
  sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'
  exit 2
  ;;
esac
