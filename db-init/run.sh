#!/bin/sh
# Runs every script in /db-init/init.d/ in name order, and stops at the first one
# that fails. Each script must be safe to run again: the job runs on every deployment.
#
# With arguments, runs psql with them on APP_DATABASE instead, for one-off SQL
# from inside the network, for example: db-init -c "select * from model_limits"
#
# Signs in to PostgreSQL as the job's system-assigned managed identity, with a
# Microsoft Entra token (PGPASSWORD) from the Container Apps identity endpoint. The
# identity is an Entra administrator of the server (infra/main.bicep).
#
# Environment (set by infra/main.bicep):
#   PGHOST, PGPORT, PGSSLMODE, PGSSLROOTCERT   server
#   PGUSER              the job's name: a system-assigned identity's role in
#                       PostgreSQL is named after its resource
#   APP_DATABASE        database for llm-access (created if missing)
#   APP_ROLE            llm-access's app name: created as an Entra role for its
#                       identity and granted read/write access to the tables
#   APP_ROLE_OBJECT_ID  object (principal) ID of llm-access's identity
#   APP_ROLE_TYPE       service (managed identity) | user | group; default service
#   PORTAL_CLIENT_ID    optional: the portal's application ID, registered as a client
#                       application if it isn't yet
#   SEED_MODELS, SEED_CLIENTS  optional JSON: models and client applications to
#                       register if they aren't yet (init.d/60-seed.sh)
#   AZURE_CLIENT_ID     only for a user-assigned identity instead (not used by infra/)
set -eu

: "${PGHOST:?}" "${PGUSER:?}" "${APP_DATABASE:?}" "${APP_ROLE:?}"
export APP_ROLE_TYPE="${APP_ROLE_TYPE:-service}"

# Microsoft Entra token for Azure Database for PostgreSQL.
resource="https://ossrdbms-aad.database.windows.net"
if [ -z "${PGPASSWORD:-}" ]; then
  : "${IDENTITY_ENDPOINT:?no managed identity: set PGPASSWORD to a token instead}"
  url="${IDENTITY_ENDPOINT}?api-version=2019-08-01&resource=${resource}"
  [ -z "${AZURE_CLIENT_ID:-}" ] || url="${url}&client_id=${AZURE_CLIENT_ID}"
  PGPASSWORD=$(curl -sSf -H "X-IDENTITY-HEADER: ${IDENTITY_HEADER}" "$url" | jq -er .access_token)
  export PGPASSWORD
fi

if [ $# -gt 0 ]; then
  exec psql -X -v ON_ERROR_STOP=1 -d "$APP_DATABASE" "$@"
fi

export PGDATABASE=postgres
export PGOPTIONS="-c client_min_messages=warning"
export PSQL="psql -X -q -v ON_ERROR_STOP=1"

for script in /db-init/init.d/*.sh; do
  echo "db-init: $(basename "$script")"
  sh "$script"
done
echo "db-init: done"
