#!/usr/bin/env bash
# Deploys the LLM gateway to Azure in four steps:
#   1. infrastructure (main.bicep with DEPLOY_APPS=false)
#   2. images: builds llm-envoy, llm-access, db-init and llm-portal (not with
#      DEPLOY_PORTAL=false) with Docker and pushes them
#      to the registry; imports the OpenTelemetry Collector image (not with
#      OTLP_ACCESS_LOGS=false: then Envoy logs to stdout and no collector runs)
#   3. everything, including the container apps and the db-init job (DEPLOY_APPS=true).
#      The apps use system-assigned identities, which only exist once the app does:
#      an app that doesn't exist yet is first deployed with a public placeholder
#      image (BOOTSTRAP), so its identity can get AcrPull and Key Vault access
#      before the real image is deployed.
#   4. starts the db-init job and waits for it
#
# Usage: infra/deploy.sh <resource-group> [location]
#
# Needs: Azure CLI (signed in, with the containerapp extension), Bicep 0.38 or later
# (az bicep upgrade), Docker. Parameters come from infra/main.bicepparam, which
# reads environment variables: LLMGW_ENV, ENTRA_API_APP_ID, OTLP_ACCESS_LOGS,
# DEPLOY_PORTAL, ENTRA_PORTAL_APP_ID, DEPLOY_TEST_CLIENTS, OPEN_WEBUI_URL,
# AGENTIC_DEVELOPER_IDS.
# The model providers are set in main.bicepparam (llmProviders). IMAGE_TAG defaults to the git commit.
set -euo pipefail

rg=${1:?usage: infra/deploy.sh <resource-group> [location]}
location=${2:-westeurope}
cd "$(dirname "$0")/.."

export LLMGW_ENV=${LLMGW_ENV:-dev}
if [ -z "${IMAGE_TAG:-}" ]; then
  IMAGE_TAG=$(git rev-parse --short HEAD)
  [ -z "$(git status --porcelain)" ] || IMAGE_TAG="$IMAGE_TAG-dirty-$(date +%Y%m%d%H%M%S)"
fi
export IMAGE_TAG
deployment=llmgw-$LLMGW_ENV

bicep_version=$(az bicep version 2>/dev/null | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)
if [ "$(printf '%s\n0.38.0\n' "$bicep_version" | sort -V | head -1)" != 0.38.0 ]; then
  echo "Bicep $bicep_version is too old for the Microsoft Graph extension: run az bicep upgrade" >&2
  exit 1
fi

deploy() {
  az deployment group create -g "$rg" -n "$deployment" \
    -f infra/main.bicep -p infra/main.bicepparam -o none
}
output() {
  az deployment group show -g "$rg" -n "$deployment" --query "properties.outputs.$1.value" -o tsv
}

echo "== 1/4 infrastructure ($rg, $location, environment $LLMGW_ENV)"
az group create -n "$rg" -l "$location" -o none
DEPLOY_APPS=false deploy
registry=$(output registryName)
server=$(output registryLoginServer)
otel_image=$(output otelCollectorImage)   # empty with OTLP_ACCESS_LOGS=false
portal_app=$(output portalAppName)        # empty with DEPLOY_PORTAL=false

echo "== 2/4 images ($server, tag $IMAGE_TAG)"
az acr login -n "$registry"
build() { # <image> <dockerfile> <context>
  docker build --platform linux/amd64 -t "$server/$1:$IMAGE_TAG" -f "$2" "$3"
  docker push "$server/$1:$IMAGE_TAG"
}
build llm-envoy envoy/Dockerfile envoy
build llm-access llm-access/Dockerfile llm-access
build db-init db-init/Dockerfile .
[ -z "$portal_app" ] || build llm-portal portal/Dockerfile portal
if [ -n "$otel_image" ]; then
  az acr import -n "$registry" --source "docker.io/$otel_image" --image "$otel_image" --force -o none
fi

echo "== 3/4 container apps and db-init job"
job=$(output dbInitJobName)
bootstrap=""
az containerapp show -g "$rg" -n "$(output llmAccessAppName)" -o none 2>/dev/null || bootstrap="$bootstrap,llm-access"
az containerapp show -g "$rg" -n "$(output envoyAppName)" -o none 2>/dev/null || bootstrap="$bootstrap,envoy"
az containerapp job show -g "$rg" -n "$job" -o none 2>/dev/null || bootstrap="$bootstrap,db-init"
if [ -n "$portal_app" ]; then
  az containerapp show -g "$rg" -n "$portal_app" -o none 2>/dev/null || bootstrap="$bootstrap,portal"
fi
if [ -n "$bootstrap" ]; then
  echo "   first deployment of ${bootstrap#,}: placeholder image, then role assignments"
  DEPLOY_APPS=true BOOTSTRAP=${bootstrap#,} deploy
  echo "   waiting 2 minutes for the new role assignments to take effect"
  sleep 120
fi
DEPLOY_APPS=true BOOTSTRAP='' deploy

echo "== 4/4 db-init job ($job)"
execution=$(az containerapp job start -g "$rg" -n "$job" --query name -o tsv)
status=Running
for _ in $(seq 1 60); do
  sleep 10
  status=$(az containerapp job execution show -g "$rg" -n "$job" --job-execution-name "$execution" \
    --query properties.status -o tsv)
  case "$status" in Running|Processing|"") continue ;; *) break ;; esac
done
echo "db-init $execution: $status"
if [ "$status" != Succeeded ]; then
  echo "Logs: az containerapp job logs show -g $rg -n $job --execution $execution --container db-init" >&2
  exit 1
fi

echo
echo "Gateway:        $(output gatewayUrl)"
echo "Entra app ID:   $(output entraApiAppId)"
echo "Token scope:    $(output entraApiScope)"
echo "Token endpoint: $(output entraTokenEndpoint)"
if [ -n "$portal_app" ]; then
  echo "Portal:         $(output portalUrl)"
  echo "Portal app ID:  $(output entraPortalAppId)"
  echo "                An administrator grants consent on its app registration (API permissions),"
  echo "                or nobody can sign in: Gateway.Access is admin-consent only."
fi
if [ -n "$(output testAgenticAppId)" ]; then
  echo "Test clients:   agentic development $(output testAgenticAppId), Open WebUI $(output testOpenWebUiAppId)"
  echo "                (admin consent granted; registered with limits)"
  echo "agentic-developers group: $(output agenticDevelopersGroupId) (the agentic client's self-service group)"
fi
