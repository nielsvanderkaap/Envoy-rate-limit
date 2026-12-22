-- Administration: registered models with a global token limit, client-level token
-- limits, self-service API keys per client application, and API keys that belong to
-- a client application instead of a user. Managed through the admin API
-- (/v1/admin/..., Gateway.Admin role) or with SQL.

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

-- Models that already have limits stay available. Models that were only reachable
-- through '*' limits must be registered.
insert into models (id) select distinct model from model_limits where model <> '*';

-- Users with the Gateway.User role may manage their own API keys only for client
-- applications that allow it.
alter table client_applications add column self_service boolean not null default false;

-- A limit applies to each bucket of the client application (scope 'bucket', as
-- before: a user's personal bucket, or a bucket a team shares) or to all its buckets
-- together (scope 'client', tokens only).
alter table model_limits add column scope text not null default 'bucket'
    check (scope in ('bucket', 'client'));
alter table model_limits add constraint model_limits_client_tokens_only
    check (scope = 'bucket' or kind = 'tokens');
alter table model_limits drop constraint model_limits_pkey;
alter table model_limits add primary key (client_app_id, model, scope, kind);

-- An API key belongs to a user (subject) or to the client application itself
-- (subject null). created_by is who created it: the user, or an administrator.
alter table api_keys rename column created_by to subject;
alter table api_keys alter column subject drop not null;
alter table api_keys add column created_by text;
update api_keys set created_by = subject;
alter table api_keys alter column created_by set not null;
