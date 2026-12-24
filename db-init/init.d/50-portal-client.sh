#!/bin/sh
# Registers the portal (PORTAL_CLIENT_ID, its Entra application ID) as a client
# application. Only when it isn't registered yet: an administrator's later changes
# (name, self-service group) are kept. It gets no self-service group and no limits
# here: users pick the client applications whose self-service group they are in when
# they create a key in the portal, and the portal itself only needs a group and
# limits if keys should be made for it (in the portal: Client applications).
set -eu
if [ -z "${PORTAL_CLIENT_ID:-}" ]; then
  echo "  no PORTAL_CLIENT_ID: skipped"
  exit 0
fi
export PGDATABASE="$APP_DATABASE"
$PSQL -v id="$PORTAL_CLIENT_ID" <<'SQL'
insert into client_applications (id, name)
values (:'id', 'Gateway portal')
on conflict (id) do nothing;
SQL
