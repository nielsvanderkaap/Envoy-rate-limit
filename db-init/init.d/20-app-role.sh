#!/bin/sh
# Creates the PostgreSQL role for llm-access's managed identity. llm-access signs
# in with an Entra token for that identity (ACCESS_DATABASE_ENTRA_AUTH=true).
# Uses the object ID, so the server doesn't need to look the name up in Entra.
set -eu
: "${APP_ROLE_OBJECT_ID:?}"
$PSQL -v role="$APP_ROLE" -v oid="$APP_ROLE_OBJECT_ID" -v type="$APP_ROLE_TYPE" <<'SQL'
select format('select * from pgaadauth_create_principal_with_oid(%L, %L, %L, false, false)', :'role', :'oid', :'type')
where not exists (select 1 from pg_roles where rolname = :'role') \gexec
SQL
