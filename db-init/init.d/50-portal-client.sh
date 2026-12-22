#!/bin/sh
# Registers the portal (PORTAL_CLIENT_ID, its Entra application ID) as a client
# application that lets its users manage their own API keys. Only when it isn't
# registered yet: an administrator's later changes (name, self-service) are kept.
# It gets no limits here, so keys made in the portal can't call a model until an
# administrator gives it limits (in the portal: Client applications).
set -eu
if [ -z "${PORTAL_CLIENT_ID:-}" ]; then
  echo "  no PORTAL_CLIENT_ID: skipped"
  exit 0
fi
export PGDATABASE="$APP_DATABASE"
$PSQL -v id="$PORTAL_CLIENT_ID" <<'SQL'
insert into client_applications (id, name, self_service)
values (:'id', 'Gateway portal', true)
on conflict (id) do nothing;
SQL
