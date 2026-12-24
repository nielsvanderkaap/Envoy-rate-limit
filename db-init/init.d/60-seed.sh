#!/bin/sh
# Registers the gateway's models and the client applications that infra/main.bicep
# names, so they can be used without the admin API first:
#   SEED_MODELS   JSON [{"id": "<provider>/<model>", "description": "..."}]: every model
#                 in llmProviders. One that isn't registered yet is added (enabled,
#                 no global limit); an existing one is left as an administrator set
#                 it. A deleted one comes back: disable it instead (enabled false).
#   SEED_CLIENTS  JSON [{"id", "name", "self_service_group", "models": [...],
#                 "bucket_tokens", "client_tokens"}]: client applications, the test
#                 clients for now. Only one that isn't registered yet is added, with
#                 limits for its models; later changes by an administrator are kept.
set -eu
export PGDATABASE="$APP_DATABASE"
$PSQL -v models="${SEED_MODELS:-[]}" -v clients="${SEED_CLIENTS:-[]}" <<'SQL'
insert into models (id, description)
select m->>'id', coalesce(m->>'description', '')
from jsonb_array_elements(:'models'::jsonb) m
on conflict (id) do nothing;

with c as (
  select *
  from jsonb_to_recordset(:'clients'::jsonb)
    as c(id text, name text, self_service_group text, models jsonb, bucket_tokens bigint, client_tokens bigint)
), added as (
  insert into client_applications (id, name, self_service_group)
  select id, name, self_service_group from c
  on conflict (id) do nothing
  returning id
)
insert into model_limits (client_app_id, model, bucket_tokens, client_tokens)
select c.id, m.model, c.bucket_tokens, c.client_tokens
from c
join added using (id)
cross join lateral jsonb_array_elements_text(c.models) as m(model);
SQL
