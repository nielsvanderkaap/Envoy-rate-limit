-- LLM gateway configuration: client applications, buckets, API keys and model limits.
-- Usage is counted by the Envoy rate limit server (Redis), not here.

-- An OAuth2 client application (client_id from the access token).
create table client_applications (
    id          text primary key,
    name        text not null,
    created_at  timestamptz not null default now()
);

-- A bucket is what usage is counted against. It belongs to one client application,
-- so the limits of that application apply to it.
create table buckets (
    id             uuid primary key default gen_random_uuid(),
    client_app_id  text not null references client_applications(id) on delete cascade,
    name           text not null,
    created_at     timestamptz not null default now(),
    unique (client_app_id, name)
);

-- (client_id, sub) -> bucket. Several users can share one bucket.
create table bucket_members (
    client_app_id  text not null references client_applications(id) on delete cascade,
    subject        text not null,
    bucket_id      uuid not null references buckets(id) on delete cascade,
    created_at     timestamptz not null default now(),
    primary key (client_app_id, subject)
);
create index bucket_members_bucket_idx on bucket_members (bucket_id);

-- API keys a user created for their bucket. Only the SHA-256 of the key is stored.
create table api_keys (
    id            uuid primary key default gen_random_uuid(),
    bucket_id     uuid not null references buckets(id) on delete cascade,
    created_by    text not null,              -- sub of the user who created it
    name          text not null,
    prefix        text not null,              -- first characters, to recognise the key
    key_hash      bytea not null unique,
    created_at    timestamptz not null default now(),
    expires_at    timestamptz,
    revoked_at    timestamptz,
    last_used_at  timestamptz
);
create index api_keys_bucket_idx on api_keys (bucket_id, created_by);

-- Monthly limits per client application and backend model: at most `amount`
-- requests or tokens per calendar month (UTC), per bucket. model '*' covers every
-- model without its own rows, as one shared budget. A model with no rows and no
-- '*' rows is not available to that application.
create table model_limits (
    client_app_id  text not null references client_applications(id) on delete cascade,
    model          text not null,
    kind           text not null check (kind in ('requests', 'tokens')),
    amount         bigint not null check (amount between 0 and 4294967295), -- uint32 in the rate limit API
    primary key (client_app_id, model, kind)
);
