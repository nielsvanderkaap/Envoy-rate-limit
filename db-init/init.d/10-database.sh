#!/bin/sh
# Creates the llm-access database. The job identity owns it.
set -eu
$PSQL -v db="$APP_DATABASE" <<'SQL'
select format('create database %I', :'db')
where not exists (select 1 from pg_database where datname = :'db') \gexec
SQL
