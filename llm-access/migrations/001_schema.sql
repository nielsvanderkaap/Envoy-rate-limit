-- LLM gateway configuration: client applications, API keys, registered models and
-- their monthly token budgets. Usage is counted by the Envoy rate limit server (Redis),
-- not here. Managed through the admin API (/v1/admin/..., Gateway.Admin role) or
-- with SQL.

-- An OAuth2 client application (client_id from the access token).
create table client_applications (
    id                  text primary key,
    name                text not null,
    -- Members of this group may manage their own API keys in this client
    -- application: a value of the access token's groups claim (on Entra ID, the
    -- group's object ID; Entra puts transitive memberships in the claim, so members
    -- of nested groups count too). null: no self-service.
    self_service_group  text check (self_service_group <> ''),
    created_at          timestamptz not null default now()
);

-- Users aren't stored: a user is (client_id, oid) from the access token, and each
-- user of a client application has a budget of their own (a bucket, see llm-access).

-- API keys of a user (oid) of a client application, or of the client
-- application itself (oid null). A user's key shares that user's budget; the
-- client application's own keys share one budget. created_by is who created it:
-- the user, or an administrator. Only the SHA-256 of the key is stored.
create table api_keys (
    id             uuid primary key default gen_random_uuid(),
    client_app_id  text not null references client_applications(id) on delete cascade,
    oid            text,                      -- oid of the user it belongs to (the access token's oid claim); null = the client application
    created_by     text not null,             -- oid of the user or administrator who created it
    name           text not null,
    prefix         text not null,             -- first characters, to recognise the key
    key_hash       bytea not null unique,
    created_at     timestamptz not null default now(),
    expires_at     timestamptz,
    revoked_at     timestamptz,
    last_used_at   timestamptz
);
create index api_keys_owner_idx on api_keys (client_app_id, oid);

-- Models that can be called. A model must be registered and enabled here, and the
-- client application must have limits for it, or for every model, in model_limits.
create table models (
    id                   text primary key check (id <> '*'),  -- e.g. 'gpt-4o' or 'primary/gpt-5.4'
    description          text not null default '',
    enabled              boolean not null default true,
    -- Tokens per calendar month (UTC) for all client applications together; null = no
    -- global limit. uint32 in the rate limit API.
    monthly_token_limit  bigint check (monthly_token_limit between 0 and 4294967295),
    created_at           timestamptz not null default now(),
    updated_at           timestamptz not null default now()
);

-- Monthly token budgets per client application and model, per calendar month (UTC):
-- bucket_tokens for each bucket of the client application (each user, and the
-- client application's own keys), client_tokens for all of them together. null: no
-- budget of that kind. A null model (shown as '*' in the admin API) covers every
-- registered model without its own budget of that kind, as one shared budget. A
-- model with neither its own row nor a null-model row is not available to that
-- client application. Amounts are uint32 in the rate limit API.
create table model_limits (
    client_app_id  text not null references client_applications(id) on delete cascade,
    model          text references models(id) on delete cascade,  -- null = every model ('*')
    bucket_tokens  bigint check (bucket_tokens between 0 and 4294967295),
    client_tokens  bigint check (client_tokens between 0 and 4294967295),
    unique nulls not distinct (client_app_id, model),
    check (bucket_tokens is not null or client_tokens is not null)
);
