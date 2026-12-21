#!/bin/sh
# Applies llm-access/migrations/*.sql in name order, each once and in its own
# transaction. Applied files are recorded in db_init_migrations. A migration that
# was applied is never run again, so don't change one: add a new file.
set -eu
export PGDATABASE="$APP_DATABASE"
$PSQL -c "create table if not exists db_init_migrations (
  name text primary key,
  applied_at timestamptz not null default now())"

for file in /db-init/migrations/*.sql; do
  name=$(basename "$file")
  applied=$($PSQL -At -v name="$name" <<'SQL'
select count(*) from db_init_migrations where name = :'name';
SQL
)
  if [ "$applied" = 1 ]; then
    echo "  $name: already applied"
    continue
  fi
  echo "  $name: applying"
  { cat "$file"; printf "\ninsert into db_init_migrations (name) values (:'name');\n"; } \
    | $PSQL --single-transaction -v name="$name"
done
