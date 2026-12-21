#!/bin/sh
# Read/write access to the tables for llm-access, now and for tables that later
# migrations add. The Entra administrators of the server (azure_pg_admin) get the
# same access, to manage the configuration (client applications, limits, ...).
set -eu
export PGDATABASE="$APP_DATABASE"
$PSQL -v role="$APP_ROLE" <<'SQL'
grant usage on schema public to :"role", azure_pg_admin;
grant select, insert, update, delete on all tables in schema public to :"role", azure_pg_admin;
grant usage, select on all sequences in schema public to :"role", azure_pg_admin;
alter default privileges in schema public grant select, insert, update, delete on tables to :"role", azure_pg_admin;
alter default privileges in schema public grant usage, select on sequences to :"role", azure_pg_admin;
SQL
