# LLM gateway: authentication and rate limiting with Envoy

Envoy sits in front of the LLM backends. Callers authenticate with an OAuth2 access token or an API key. Each caller maps to a **bucket**. Monthly token budgets are configured in PostgreSQL at three levels: per **bucket**, per **client application** and per **model** globally. The stock Envoy rate limit server (`envoyproxy/ratelimit`, Redis-backed) does the counting, per calendar month. Each budget is checked before a request goes upstream, and charged with the usage in the last SSE event of each streamed response. Administrators manage models, client applications, limits and API keys through an [admin API](#admin-api); users manage their own API keys where the client application allows it. A [portal](#portal) (React, in an nginx container) puts both in a browser, with OpenID Connect sign-in.

```
client ──► Envoy ─────────────────────────────────────────────► LLM backend (SSE)
            1 jwt_authn         validate OAuth2 JWT (JWKS)
            2 json_to_metadata  "model" from the request body
            3 ext_authz ────────► llm-access (Go) ───────► PostgreSQL
            │                       identity → bucket, model check,      (configuration)
            │                       bucket, client and global limits
            │                       as metadata (LLM calls only)
            4 sse_to_metadata   usage.total_tokens from the last SSE event
            5 ratelimit ────────► envoyproxy/ratelimit ──► Redis
                                    limits arrive as limit overrides     (counters)
            └───────── one container ─────────┘
```

**The split:**
- **llm-access** decides *who* the caller is, *which* bucket they count against, and *what* their limits are.
- **Authorization:** ext_authz authorizes LLM calls only. The admin API and `/v1/me` go to llm-access's HTTP port without ext_authz: `jwt_authn` validates the access token and forwards its payload in `x-jwt-payload`, and llm-access checks the role and groups there itself (see [Role and self-service groups](#role-and-self-service-groups)).
- **envoyproxy/ratelimit** only counts and compares. Its config declares the domain and no descriptors. It runs in the Envoy container (see [Envoy container](#envoy-container)).

## Concepts

| | |
|---|---|
| **Model** | A row in `models`, managed by administrators. Only registered, enabled models can be called. A model can have a **global** monthly token limit for all client applications together (`monthly_token_limit`). |
| **Client application** | An OAuth2 client (`client_id` claim, or `azp`). Token budgets are configured per client application and model. Its `self_service_group` names the group whose members may manage their own API keys in it. |
| **Bucket** | What usage is counted against: each user of a client application (`client_id`, `oid`), and the client application's own API keys. Users aren't stored or registered: every user of a registered client application has a bucket. Its id is derived, not stored: the first 128 bits of a SHA-256 of the client application and the `oid` (`store.BucketID`), so the rate limit counters, `x-gw-bucket` and the access log carry a short id instead of the `oid`. |
| **API key** | Belongs to a user (counted against their bucket, so OAuth2 calls and API key calls share the same budget) or to a client application itself (counted against the client application's own bucket). Users create their own (self-service), in each client application whose `self_service_group` they are in; administrators create them for anyone. Every key starts with `GW_` and is only accepted as `Authorization: Bearer GW_…`. Only the SHA-256 of the key is stored. |
| **Model limits** | One row in `model_limits` per `(client_app, model)` with two monthly token budgets: **`user_tokens`** for each bucket (each user's, and the client application's own) and **`client_tokens`** for all buckets of the client application together. Either can be empty (no budget of that kind). A row without a model (`model` null; `*` in the admin API) covers every registered model without its own budget of that kind, as one shared budget. A model with neither its own row nor a `*` row is refused with 403. `model` references `models`, so deleting a model deletes its limits. |
| **Role and groups** | `Gateway.Admin` in the access token's `roles` claim (an Entra app role) may use the admin API. Members of a client application's self-service group (the token's `groups` claim) may manage their own API keys in it. API keys have no roles or groups. |

A request must pass every budget that applies: the bucket's, the client application's and the model's global budget.

## Authentication

| Caller sends | Envoy | ext_authz |
|---|---|---|
| `Authorization: Bearer <JWT>` | `jwt_authn` validates the signature, issuer, audience and expiry. Invalid → 401, or 403 for the wrong audience. | Reads `client_id` and `oid` from the payload, then maps them to a bucket. The user is `oid`, the object ID: the same in every client application, and the ID the Entra admin center shows. `sub` isn't used: Entra makes it pairwise, different in every application. Unregistered client → 403. |
| `Authorization: Bearer GW_…` | Skips the JWT check (rule on the `GW_` prefix; the `Bearer` scheme is matched case-insensitively). | Looks up the key hash. Unknown, expired or revoked → 401. |
| `x-api-key: GW_…` | No token, so it's allowed through (`allow_missing`). | 401: API keys are only accepted in the Authorization header. |
| nothing | Allowed through. | 401. |

After authorizing an LLM call, Envoy removes `authorization`, `x-api-key` and `x-jwt-payload` and sets `x-gw-bucket`, `x-gw-client-app`, `x-gw-oid` and `x-gw-auth-method`, overwriting anything the client sent; one without a value is removed. Add the backend's own credentials on the route (see the comment in `envoy.yaml`). The Azure deployment adds a separate API key on each model's route.

## Role and self-service groups

| Who | From | Allows |
|---|---|---|
| Administrators | `Gateway.Admin` in the `roles` claim (`ACCESS_AUTH_ROLES_CLAIM`, `ACCESS_AUTH_ADMIN_ROLE`). On Azure an app role of the gateway's app registration, assigned to users, groups or applications in its enterprise application (see `infra/README.md`, *Identity*). | All of the [admin API](#admin-api): models, client applications, their limits, and the API keys of every user and client application. The token's client application doesn't have to be registered, so an admin tool needs no limits. |
| Self-service users | The client application's `self_service_group` in the `groups` claim (`ACCESS_AUTH_GROUPS_CLAIM`). On Azure the object ID of an Entra security group; the gateway's app registration puts the user's groups in the access token, nested memberships included, so members of a nested group count too. | Their own API keys in the admin API (`/v1/admin/clients/{client}/api-keys`, see *API keys* there): in each client application whose group they are in, whatever the token's client application, and only their own keys. |

Both claims may be a list or a space-separated string; values are compared exactly. A client application without a group has no self-service. The group is read on every request, so changing or clearing it takes effect at once; a change of membership takes effect with the user's next token. Keys a user created stay valid after they leave the group, until revoked or expired.

**Over 200 groups** Entra leaves the `groups` claim out of a JWT and points to Microsoft Graph instead (`_claim_names`, the *overage* claim). llm-access doesn't call Graph: such a user gets no self-service (403, and `groups_overage` in `GET /v1/me`). Keep users of self-service under 200 security groups.

Neither the role nor a group is needed to call models. The admin API and `GET /v1/me` need an OAuth2 token: an API key can't manage API keys or use the admin API. Envoy's `jwt_authn` rejects requests to them without a valid access token, and forwards the validated token's payload to llm-access in `x-jwt-payload` (base64url JSON; Envoy first removes any client-sent `x-jwt-payload`). ext_authz doesn't run there: llm-access reads `oid`, the client application, the roles and the groups from that payload and authorizes the request itself.

## Admin API

Needs an OAuth2 token with the `Gateway.Admin` role, except for users' own API keys (see *API keys* below). Bodies are JSON; unknown fields are refused (400). `PUT` creates (201) or replaces (200). Changes reach ext_authz within `ACCESS_CACHE_TTL`. llm-access logs every change with the caller's `oid` (`admin: PUT /v1/admin/models/gpt-4o -> 200 by <oid>`), and the access log has the request too.

**Models.** The id is the model as ext_authz sees it: `model` from the request body, or `<provider>/<model>` on Azure.

```http
GET    /v1/admin/models
GET    /v1/admin/models/{model}
PUT    /v1/admin/models/{model}     {"description": "GPT-4o", "enabled": true, "monthly_token_limit": 50000000}
DELETE /v1/admin/models/{model}     → 204; also removes every client application's limits for it
```

`monthly_token_limit` is the global limit: tokens per calendar month for all client applications together; `null` or left out means none. `enabled` defaults to `true`; a disabled model is refused (403) for everyone, with its limits kept.

**Client applications.**

```http
GET    /v1/admin/clients
GET    /v1/admin/clients/{client}   → the client application and its limits
PUT    /v1/admin/clients/{client}   {"name": "Chat application", "self_service_group": "<group object ID>"}
DELETE /v1/admin/clients/{client}   → 204; also removes its API keys and limits
```

`self_service_group` is a value of the `groups` claim (on Entra ID, a group's object ID; it isn't checked against the directory): its members may manage their own API keys in this client application. `null`, empty or left out: no self-service.

**Limits of a client application,** for one model or for `*` (every registered model without its own limits):

```http
GET    /v1/admin/clients/{client}/limits
PUT    /v1/admin/clients/{client}/limits/{model}   {"user_tokens": 2000000, "client_tokens": 50000000}
DELETE /v1/admin/clients/{client}/limits/{model}   → 204; takes the model away from the client (unless '*' covers it)
```

`PUT` replaces the token budgets of that client application for that model, per calendar month; give at least one. `user_tokens` applies to each bucket: each user's, and the client application's own. `client_tokens` is all buckets of the client application together. The model must be registered first.

**API keys** of a client application's users, and of the client application itself:

```http
GET    /v1/admin/clients/{client}/api-keys[?oid=<oid>][&type=client]
POST   /v1/admin/clients/{client}/api-keys    {"name": "ci", "expires_in_days": 90, "oid": "<oid>"}   → 201, key shown once
DELETE /v1/admin/clients/{client}/api-keys/{id}                                                             → 204
```

With `oid`, the key belongs to that user and counts against their bucket. Without `oid`, the key belongs to the client application and counts against the client application's own bucket; the access log has no `user.id` for it. `created_by` is the `oid` of whoever created it.

**Users** (without `Gateway.Admin`) may use these three endpoints for their own keys, and nothing else in the admin API:
- `{client}` must be a registered client application whose `self_service_group` is in their token's `groups` claim (the `self_service_clients` of `GET /v1/me`); otherwise 403. It doesn't have to be the client application of their token: `oid` identifies the same user in every client application, so a key they create for `{client}` counts against the same bucket as their own sign-ins to it.
- `GET` returns only their own keys, including those an administrator created for them. `?oid=` with someone else, or `?type=client`, is refused (403).
- `POST` always creates a key for themselves: leave `oid` out or give their own (403 for anyone else's).
- `DELETE` revokes only their own keys (404 for any other).

```http
POST   /v1/admin/clients/chat-app/api-keys    {"name": "laptop", "expires_in_days": 90}   → 201, key shown once
GET    /v1/admin/clients/chat-app/api-keys                                               → your keys
DELETE /v1/admin/clients/chat-app/api-keys/{id}                                          → 204
```

A revoked key stops working within `ACCESS_CACHE_TTL` (30 s by default).

## Portal

[`portal/`](portal/) is a single-page app (React) for these endpoints, served by nginx, which also proxies `/v1/me` and `/v1/admin/` to Envoy on the same origin. Users sign in with OpenID Connect (authorization code flow with PKCE). Members of a client application's self-service group manage their own API keys; administrators with `Gateway.Admin` manage models, client applications, limits and everyone's keys. Locally it runs on <http://localhost:3000> and signs in at the fake IdP. See [`portal/README.md`](portal/README.md) for the settings, the browser security measures and deployment.

When a user creates a key in the portal, they pick the client application it is for, from those whose self-service group they are in. The key belongs to their bucket in that client application, the same bucket as their own sign-ins to it, because `oid` identifies the user in every client application. The portal itself doesn't need a self-service group or limits unless users should create keys for it.

**Who am I.** `GET /v1/me` takes any valid access token (no role or group needed, and the client application needn't be registered) and returns what the portal needs to choose what to show:

```json
{"oid": "alice", "client_app": "gateway-portal", "roles": [], "self_service": true,
 "self_service_clients": [{"id": "chat-app", "name": "Chat application"}, {"id": "gateway-portal", "name": "Gateway portal"}],
 "groups_overage": false}
```

`roles` is `["admin"]` or empty. `self_service_clients` are the client applications, by name, in which the caller may manage their own API keys: those whose self-service group the token lists. `self_service` says the token's own client application is one of them. `groups_overage` says the token has too many groups to list them (see *Role and self-service groups*), so none counts. The groups themselves aren't returned.

## Rate limiting

All budgets are **tokens per calendar month**. They reset on the 1st at 00:00 UTC.

ext_authz returns, besides the identity, one entry per configured budget. A **slot** is `user_tokens_month` (per bucket), `client_tokens_month` (per client application) or `global_tokens_month` (per model):

```json
"bucket": "…", "client_app": "chat-app",
"model": "gpt-4o", "client_model": "*", "requested_model": "gpt-4o",
"rl_slot":  { "user_tokens_month": "user_tokens_month", "client_tokens_month": "client_tokens_month",
              "global_tokens_month": "global_tokens_month" },
"rl_limit": { "user_tokens_month":   { "requests_per_unit": 1000,     "unit": "MONTH" },
              "client_tokens_month": { "requests_per_unit": 50000,    "unit": "MONTH" },
              "global_tokens_month": { "requests_per_unit": 10000000, "unit": "MONTH" } }
```

`requests_per_unit` is the rate limit server's name for the amount; here each token is one hit. `model` and `client_model` are the rows the bucket and client budgets came from (the model itself or `*`), so a `*` budget is one counter for all the models it covers. The global budget is counted on `requested_model`.

`envoy.yaml` has six rules:

| Rule | Descriptor | Hits | Effect |
|---|---|---|---|
| `user_tokens_month`, check | `bucket, model, limit=user_tokens_month` + override `rl_limit.user_tokens_month` | 0 | Check only: rejected once the counter is over the budget. |
| `user_tokens_month`, stream done | same | `total_tokens` | Adds the real usage to the same counter. Never blocks this request. |
| `client_tokens_month`, check / stream done | `client_app, model=<client_model>, limit=client_tokens_month` | 0 / `total_tokens` | The same for all buckets of the client application together. |
| `global_tokens_month`, check / stream done | `model=<requested_model>, limit=global_tokens_month` | 0 / `total_tokens` | The same for all client applications together. |

How the rules and the server handle this:
- **Unconfigured slots are skipped.** A budget that isn't configured has no `rl_slot.<slot>` value, so Envoy doesn't generate that descriptor. A client app with only `user_tokens` gets no client-level counter.
- **Overrides work without server config.** The rate limit server applies the override even though `envoy/ratelimit/llm.yaml` has no descriptors; only the domain must exist.
- **Calendar months need a server setting.** The server only treats `MONTH` as a calendar month with `USE_CALENDAR_MONTH_RATE_LIMIT=true`. Without it, `MONTH` is a rolling 30-day window aligned to the Unix epoch, which doesn't match calendar months.
- **Counter keys.** The Redis key is built from the descriptor entries and the start of the month, e.g. `llm_bucket_<id>_model_gpt-4o_limit_user_tokens_month_1796083200` (2026-12-01), `llm_client_app_chat-app_model_gpt-4o_limit_client_tokens_month_…` and `llm_model_gpt-4o_limit_global_tokens_month_…`. It expires when the month ends. It doesn't include the limit value, so changing a limit mid-month keeps the current count.

## Configure

Use the [admin API](#admin-api), or SQL:

```sql
-- gpt-4o, at most 50,000,000 tokens a month for everyone together
insert into models (id, monthly_token_limit) values ('gpt-4o', 50000000);

-- members of this Entra group (object ID) may manage their own API keys in it
insert into client_applications (id, name, self_service_group)
  values ('chat-app', 'Chat application', '00000000-0000-0000-0000-000000000000');

-- tokens per month on gpt-4o: 2,000,000 per bucket, 20,000,000 for all of
-- chat-app's buckets together; every other registered model (null model = `*`):
-- 1,000,000 per bucket, one budget for all of them
insert into model_limits (client_app_id, model, user_tokens, client_tokens) values
  ('chat-app', 'gpt-4o', 2000000, 20000000),
  ('chat-app', null,     1000000, null);
```

Changes take effect within `ACCESS_CACHE_TTL`. Amounts are at most 4294967295, the API's uint32.

### llm-access settings

All settings come from `ACCESS_*` environment variables. [`llm-access/.env.example`](llm-access/.env.example) lists every variable with its default and an explanation; you can use it with `docker run --env-file` or compose's `env_file`.

| Variable | Default | |
|---|---|---|
| `ACCESS_LISTEN_GRPC` / `ACCESS_LISTEN_HTTP` | `:9001` / `:8080` | ext_authz / API key endpoints and admin API |
| `ACCESS_DATABASE_URL` | required | PostgreSQL connection URL, including the password (none with Entra auth) |
| `ACCESS_DATABASE_MAX_CONNS` | `10` | connection pool size |
| `ACCESS_DATABASE_ENTRA_AUTH` | `false` | sign in to Azure Database for PostgreSQL with a Microsoft Entra token for the app's managed identity instead of a password |
| `ACCESS_AUTH_CLIENT_ID_CLAIMS` | `client_id,azp` | first non-empty claim is the client application |
| `ACCESS_AUTH_ROLES_CLAIM` | `roles` | claim with the caller's roles: a list or a space-separated string |
| `ACCESS_AUTH_ADMIN_ROLE` | `Gateway.Admin` | role value for the admin API |
| `ACCESS_AUTH_GROUPS_CLAIM` | `groups` | claim with the caller's groups, for self-service groups: a list or a space-separated string |
| `ACCESS_CACHE_TTL` | `30s` | identities, key lookups and limits |
| `ACCESS_CACHE_MAX_PRINCIPALS` | `100000` | cache size |
| `ACCESS_CACHE_MAX_MODEL_LIMITS` | `10000` | cache size |
| `ACCESS_SHUTDOWN_TIMEOUT` | `10s` | wait for in-flight requests on shutdown |

- **Format:** lists are comma-separated, durations use Go syntax (`30s`, `5m`), booleans are `true`/`false`. Empty variables are ignored.
- **Errors:** a missing `ACCESS_DATABASE_URL` or an invalid value stops the service at startup, e.g. `ACCESS_CACHE_TTL: time: invalid duration "soon"`.
- **Startup log:** it names the variables that were set, never their values, e.g. `settings from defaults + ACCESS_DATABASE_URL, ACCESS_CACHE_TTL`.

Other places to configure:
- **Your authorization server:** set `issuer`, `audiences` and `remote_jwks` in `envoy.yaml`.
- **The rate limit server:** set `REDIS_URL` and other `envoyproxy/ratelimit` settings as environment variables on the Envoy container. Its fixed settings are in `envoy/Dockerfile`. See the `envoyproxy/ratelimit` README for Redis clustering, TLS and statsd.

### Envoy container

Envoy and the rate limit server run in one container, built by [`envoy/Dockerfile`](envoy/Dockerfile): the `envoyproxy/envoy` image plus the statically linked `/bin/ratelimit` binary copied from `envoyproxy/ratelimit`.

- **Network:** the rate limit server listens on 127.0.0.1 only (gRPC 8081, HTTP 8080, debug 6070), so only this Envoy can reach it. Envoy's `ratelimit` cluster points at `127.0.0.1:8081`.
- **Processes:** [`envoy/start.sh`](envoy/start.sh) starts both as the `envoy` user. If either one exits, it stops the other and the container exits with a non-zero code, so your orchestrator restarts the pair. `docker stop` stops both and exits 0.
- **Configuration:** `envoy.yaml` is mounted at `/etc/envoy/envoy.yaml`, as before. The rate limit server is configured with environment variables on the container: `REDIS_URL` (required) and `LOG_LEVEL` in `docker-compose.yaml`; the fixed ones (calendar months, loopback ports, runtime path) in the Dockerfile. Its domain file `envoy/ratelimit/llm.yaml` is built into the image.
- **Versions:** build arguments `ENVOY_IMAGE` and `RATELIMIT_IMAGE` pick the two source images; pin both in production.
- **Scaling:** each Envoy replica gets its own rate limit server, and they all share the counters in Redis, so limits stay global across replicas.

## Access logs (OpenTelemetry)

Envoy writes one OTLP log record per request, including requests that are refused (401, 403, 429). It sends the records over OTLP/HTTP to an OpenTelemetry Collector (`http_service`, cluster `otel_collector`, `otel-collector:4318/v1/logs`). The record is written when the request completes, so a streamed response's token usage is included. Envoy also keeps writing its access log line to stdout. On Azure without Azure Monitor OTLP ingestion, Envoy writes the same attributes as a JSON line to stdout instead, and no collector runs (see `infra/README.md`, *Access logs*).

| Attribute | Value | Source |
|---|---|---|
| record timestamp, `request.start_time` | when the request started (UTC) | Envoy |
| `request.duration_ms` | int | Envoy |
| `client.app_id` | OAuth2 client application | ext_authz `client_app` |
| `client.address` | caller's IP address | Envoy |
| `user.id` | `oid` claim (the user's object ID); for a user's API key, the `oid` of the user it belongs to | ext_authz `oid`; on the admin API and `/v1/me` (no ext_authz), or when ext_authz refused an OAuth2 call, the validated token's `oid` (`jwt_authn`) |
| `auth.method` | `oauth2` or `api_key` | ext_authz |
| `api_key.id` | `api_keys.id` of the key used. The key itself is never logged. | ext_authz `api_key_id` |
| `bucket.id` | bucket the request counts against | ext_authz |
| `gen_ai.request.model` | model from the request body | `json_to_metadata` |
| `gen_ai.request.body` | full request body as a string | Envoy Lua filter (`llm.request.body` dynamic metadata) |
| `gen_ai.usage.total_tokens` | int, `usage.total_tokens` from the last SSE event | `sse_to_metadata` |
| `gen_ai.limit.user_tokens_month` | int, monthly user budget used for this request's rate-limit descriptor (`rl_limit.user_tokens_month.requests_per_unit`) | ext_authz |
| `gen_ai.limit.client_tokens_month` | int, monthly client-application budget (`rl_limit.client_tokens_month.requests_per_unit`) | ext_authz |
| `gen_ai.limit.global_tokens_month` | int, monthly global model budget (`rl_limit.global_tokens_month.requests_per_unit`) | ext_authz |
| `gen_ai.ratelimit.limit`, `gen_ai.ratelimit.remaining`, `gen_ai.ratelimit.reset` | int, current `x-ratelimit-*` values on the response (limit, remaining tokens in the current window, seconds to reset) | Envoy rate limit filter response headers |
| `gen_ai.usage.tokens_month_consumed` | int, current consumed tokens in the window (`gen_ai.ratelimit.limit - gen_ai.ratelimit.remaining`) | OpenTelemetry Collector transform |
| `http.request.method`, `url.path`, `http.response.status_code`, `envoy.response_flags`, `request.id` | request details | Envoy |
| `upstream.url` | full URL the request was forwarded to: scheme, the `Host` header Envoy sent (for a model, the Foundry resource) and the rewritten path with its query string. Left out when nothing was forwarded. | Envoy (CEL) |

The resource has `service.name=llm-gateway` and `log_name=llm_gateway_requests`. An attribute without a value is left out: no `api_key.id` on OAuth2 calls, no identity on requests refused before ext_authz, no tokens on errors or non-streamed responses.

**Collector configuration** ([`otel-collector/`](otel-collector/)):
- `access-log.yaml`: shared by both setups, loaded as an extra `--config`. A `transform` processor drops the `-` Envoy writes for missing values, turns the numbers into integers and sets the observed time.
- `local.yaml`: local testing. Receives OTLP/HTTP and prints every record (`debug` exporter). `docker compose -p llmgw logs -f otel-collector` shows them.
- `azure.yaml`: production. Sends the records to Azure Monitor's native OTLP ingestion, which stores them in a Log Analytics workspace. Run it as `otelcol-contrib --config=access-log.yaml --config=azure.yaml`, with otelcol-contrib 0.148.0 or later.

**Azure setup for production:** [`infra/main.bicep`](infra/main.bicep) does all of this (see `infra/README.md`, *Access logs*). By hand:
1. Create an Application Insights resource with **OTLP support** turned on. This creates the data collection endpoint (DCE), the data collection rule (DCR) and the Log Analytics workspace. Alternatively, create the DCE and DCR yourself; see Microsoft's [OTLP ingestion](https://learn.microsoft.com/en-us/azure/azure-monitor/fundamentals/opentelemetry-protocol-ingestion) page.
2. Give the collector's managed identity the **Monitoring Metrics Publisher** role on the DCR.
3. Set `AZURE_MONITOR_LOGS_ENDPOINT` on the collector to the logs endpoint from **Overview > OTLP Connection Info**:
   `https://<dce-domain>/datacollectionRules/<dcr-immutable-id>/streams/Microsoft-OTLP-Logs/otlp/v1/logs`.
4. Point Envoy's `otel_collector` cluster at the collector (address and port 4318 in `envoy.yaml`, and the `http_uri` of the OpenTelemetry access logger).

For a service principal or workload identity instead of a managed identity, change the `azure_auth` extension in `azure.yaml` (see its README in opentelemetry-collector-contrib).

**Delivery:** the records are not persisted on the way. Envoy buffers them in memory and drops them if the collector can't be reached. The `access_logs.open_telemetry_access_log.logs_dropped` stat counts the dropped ones. The collector retries towards Azure for up to 10 minutes from an in-memory queue, so records are lost if it restarts during an outage.

## Deploy to Azure

[`infra/`](infra/) is a Bicep project built from Azure Verified Modules. It deploys:
- **Container Apps:** Envoy, llm-access and the management portal, plus a manually triggered **db-init** job that prepares the database.
- **Data stores:** Azure Managed Redis and Azure Database for PostgreSQL, on public endpoints (Redis with an access key over TLS, PostgreSQL with Entra sign-ins only).
- **LLM backend: model providers.** Two Microsoft Foundry instances, `primary` (`gpt-5.4`, `gpt-5.4-mini`, `gpt-5.4-nano`) and `secondary` (`gpt-5.4-mini`). Clients call `/v1/<provider>/<model>/...`, for example `/v1/secondary/gpt-5.4-mini/chat/completions`. `envoy/envoy.azure.yaml` has a static route per model, grouped by provider. Each model has its own Foundry resource and API key, and its own limits (`secondary/gpt-5.4-mini`).
- **Identity:** Microsoft Entra ID as the identity provider, with an app registration for the gateway and one for the portal. Workloads use system-assigned managed identities, and PostgreSQL accepts Entra sign-ins only.

`infra/deploy.sh <resource-group>` builds the images and deploys. See [`infra/README.md`](infra/README.md).

## Files

- `envoy/envoy.yaml`: filters, routes and the three rate limit rules.
- `envoy/envoy.azure.yaml`: the same for Azure (Entra ID, Container Apps addresses), with the model providers' routes and clusters; keep it in step with `envoy.yaml`.
- `envoy/Dockerfile`, `envoy/start.sh`: the Envoy image with the rate limit server added.
- `envoy/ratelimit/llm.yaml`: rate limit server domain (no descriptors), built into the image.
- `otel-collector/`: OpenTelemetry Collector configuration for the access logs (local, Azure Monitor).
- `infra/`: Bicep deployment to Azure and `deploy.sh`.
- `db-init/`: the init job's image: creates the database and roles, applies the migrations.
- `bruno/`: Bruno collection with test requests.
- `portal/`: the portal: React app, nginx configuration and Dockerfile (see its README).
- `llm-access/migrations/`: configuration tables (`001_schema.sql`): client applications, API keys, models and model limits.
- `llm-access/internal/authz`: ext_authz (JWT claims or API key → bucket, model check, limit metadata). The model is `model` from the request body, or the one a route names in its ext_authz `context_extensions` (the Azure provider routes).
- `llm-access/internal/admin`: admin API, including users' own API keys (`keys.go`).
- `llm-access/internal/me`: `GET /v1/me`.
- `llm-access/internal/store`: all SQL.
- `llm-access/internal/config`: reads the `ACCESS_*` environment variables.
- `llm-access/internal/entra`: Microsoft Entra token as the PostgreSQL password.
- `llm-access/.env.example`: every variable with its default.
- `llm-access/testing/`: fake IdP, fake LLM, example `seed.sql` and `e2e.sh`.

## Run the tests

```sh
docker compose -p llmgw up -d --build
bash llm-access/testing/e2e.sh
docker compose -p llmgw down -v
```

`e2e.sh` runs 197 checks: authentication failures, model access, OAuth2 and API key calls, the `GW_` prefix, API keys refused outside the Authorization header, credential stripping (also of the forwarded token payload), a monthly token budget shared by a user's OAuth2 calls and API key, separate budgets per user, the reset at the start of next month, the `'*'` fallback, forged `x-gw-*` and `x-jwt-payload` headers, key list/revoke, self-service groups (also a changed or cleared group, the old role, and a token with too many groups), a user's key for another client application created with the portal's token, the admin API (access, models, clients, limits, user and client keys), a global token limit shared by two client applications, a client-level token limit shared by three users, unregistered and disabled models, `/v1/me`, the portal container (security headers, `/config.json`, the API proxy and the paths it refuses), the fake IdP's authorization code flow with PKCE (no refresh tokens, as the portal requests no `offline_access`), the caller's `oid` in the access log (stdout and OTLP) for the admin API and `/v1/me`, and one OTLP log record per request with none dropped. The access log checks read `docker compose logs`. All passed on 2026-12-24 with `envoyproxy/envoy:dev` (1.41.0-dev), `envoyproxy/ratelimit:master` and `otel/opentelemetry-collector-contrib:0.167.0`. Run it on a fresh stack (`down -v`): the counters last the whole month.

### Bruno collection

[`bruno/`](bruno/) is a [Bruno](https://www.usebruno.com/) collection with the same flows as requests you can send by hand: tokens, chat calls, API key create/use/list/revoke, error cases, a token budget running out, and the OTLP access log counters. Open the folder in Bruno and pick the **local** environment, or run it from the command line:

```sh
cd bruno
npx @usebruno/cli run --env local
```

It can be run repeatedly on the same stack: chat calls use gpt-4.1 (chat-app's large `'*'` budget), and the rate limit folder uses a new user each run. On 2026-12-22, with `@usebruno/cli` 4.4.0, 37 of 41 tests passed; the 4 failures are all in `02 Chat/Chat completion (OAuth2)`, which uses an interactive authorization-code flow that the command-line runner can't complete.

## Known behaviour and limits

- **The token check rejects only when the counter is *over* the limit (`used > limit`).** At exactly the limit, one more request passes.
- **One request can overshoot the token budget.** The charge is sent after the stream, so the budget is enforced from the next request. Concurrent streams can all pass the check before any is charged.
- **A client that disconnects mid-stream is not charged tokens.**
- **Only `text/event-stream` responses are charged tokens.** Non-streaming responses are not.
- **The rate limit server needs a recent build.** Per-descriptor `hits_addend` (which the check and the charge rely on) was added in December 2024. Pin a commit tag of `envoyproxy/ratelimit` instead of `master` (build argument `RATELIMIT_IMAGE` in `envoy/Dockerfile`).
- **llm-access's HTTP port must only be reachable from Envoy.** The admin API (with the API key endpoints) and `/v1/me` trust the token payload in `x-jwt-payload` that Envoy's `jwt_authn` validated, including the roles and groups; they don't check the token's signature themselves.
- **Client-level and global limits overshoot more.** They are checked and charged like a bucket's token budget, but many buckets (or client applications) stream at the same time, so more requests can pass the check before the counter is charged.
- **Limits are uint32:** at most 4294967295 tokens a month, also for a global limit.
- **Admin changes take up to `ACCESS_CACHE_TTL` to reach ext_authz**, except a client application's self-service group, which is read on every API key request.
- **Only registered models can be called.** `'*'` limits don't make a model available: a model that isn't in `models` is refused (403), even with limits.
- **The request body is buffered** for `json_to_metadata`, to read the model. Responses still stream.
- **Budgets reset in full on the 1st.** A bucket can use its whole budget on the last day of a month and again on the 1st. There is no carry-over of unused budget.
- **Envoy marks `sse_to_metadata` and the JSON content parser as work-in-progress.**
- **Failure modes differ.** If ext_authz fails, requests are refused (503). If the rate limit server fails, requests are allowed (`failure_mode_deny: false`).
