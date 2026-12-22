-- LLM gateway configuration: client applications, buckets, API keys, registered
-- models and model limits. Usage is counted by the Envoy rate limit server (Redis),
-- not here. Managed through the admin API (/v1/admin/..., Gateway.Admin role) or
-- with SQL.

-- An OAuth2 client application (client_id from the access token).
create table client_applications (
    id            text primary key,
    name          text not null,
    -- Users with the Gateway.User role may manage their own API keys only for client
    -- applications that allow it.
    self_service  boolean not null default false,
    created_at    timestamptz not null default now()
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

-- API keys of a bucket. A key belongs to a user (subject) or to the client
-- application itself (subject null). created_by is who created it: the user, or an
-- administrator. Only the SHA-256 of the key is stored.
create table api_keys (
    id            uuid primary key default gen_random_uuid(),
    bucket_id     uuid not null references buckets(id) on delete cascade,
    subject       text,                       -- sub of the user it belongs to; null = the client application
    created_by    text not null,              -- sub of the user or administrator who created it
    name          text not null,
    prefix        text not null,              -- first characters, to recognise the key
    key_hash      bytea not null unique,
    created_at    timestamptz not null default now(),
    expires_at    timestamptz,
    revoked_at    timestamptz,
    last_used_at  timestamptz
);
create index api_keys_bucket_idx on api_keys (bucket_id, subject);

-- Models that can be called. A model must be registered and enabled here, and the
-- client application must have limits for it (or '*' limits) in model_limits.
create table models (
    id                   text primary key check (id <> '*'),  -- as in model_limits, e.g. 'gpt-4o' or 'primary/gpt-5.4'
    description          text not null default '',
    enabled              boolean not null default true,
    -- Tokens per calendar month (UTC) for all client applications together; null = no
    -- global limit. uint32 in the rate limit API.
    monthly_token_limit  bigint check (monthly_token_limit between 0 and 4294967295),
    created_at           timestamptz not null default now(),
    updated_at           timestamptz not null default now()
);

-- Monthly limits per client application and model: at most `amount` requests or
-- tokens per calendar month (UTC). model '*' covers every model without its own
-- rows, as one shared budget. A model with no rows and no '*' rows is not available
-- to that application.
-- A limit applies to each bucket of the client application (scope 'bucket': a
-- user's personal bucket, or a bucket a team shares) or to all its buckets together
-- (scope 'client', tokens only).
create table model_limits (
    client_app_id  text not null references client_applications(id) on delete cascade,
    model          text not null,
    scope          text not null default 'bucket' check (scope in ('bucket', 'client')),
    kind           text not null check (kind in ('requests', 'tokens')),
    amount         bigint not null check (amount between 0 and 4294967295), -- uint32 in the rate limit API
    primary key (client_app_id, model, scope, kind),
    constraint model_limits_client_tokens_only check (scope = 'bucket' or kind = 'tokens')
);
