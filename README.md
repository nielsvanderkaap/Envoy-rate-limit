# LLM gateway: authentication and rate limiting with Envoy

Envoy sits in front of the LLM backends. Callers authenticate with an OAuth2 access token or an API key. Each caller maps to a **bucket**. Limits are configured in PostgreSQL at three levels: per **bucket**, per **client application** and per **model** globally. The stock Envoy rate limit server (`envoyproxy/ratelimit`, Redis-backed) does the counting, per calendar month. Requests are limited before they go upstream; tokens are charged from the usage in the last SSE event of each streamed response. Administrators manage models, client applications, limits and API keys through an [admin API](#admin-api); users manage their own API keys where the client application allows it. A [portal](#portal) (React, in an nginx container) puts both in a browser, with OpenID Connect sign-in.

```
client ──► Envoy ─────────────────────────────────────────────► LLM backend (SSE)
            1 jwt_authn         validate OAuth2 JWT (JWKS)
            2 json_to_metadata  "model" from the request body
            3 ext_authz ────────► llm-access (Go) ───────► PostgreSQL
            │                       identity → bucket, model check,      (configuration)
            │                       bucket, client and global limits
            │                       as metadata; roles for the admin API
            4 sse_to_metadata   usage.total_tokens from the last SSE event
            5 ratelimit ────────► envoyproxy/ratelimit ──► Redis
                                    limits arrive as limit overrides     (counters)
            └───────── one container ─────────┘
```

**The split:**
- **llm-access** decides *who* the caller is, *which* bucket they count against, and *what* their limits are.
- **envoyproxy/ratelimit** only counts and compares. Its config declares the domain and no descriptors. It runs in the Envoy container (see [Envoy container](#envoy-container)).

## Concepts

| | |
|---|---|
| **Model** | A row in `models`, managed by administrators. Only registered, enabled models can be called. A model can have a **global** monthly token limit for all client applications together (`monthly_token_limit`). |
| **Client application** | An OAuth2 client (`client_id` claim, or `azp`). Limits are configured per client application and model. `self_service` decides whether its users may manage their own API keys. |
| **Bucket** | What usage is counted against. Belongs to one client application. `(client_id, sub)` maps to a bucket through `bucket_members`, so several users can share one. A user without a mapping gets a personal bucket on first use (`ACCESS_AUTH_AUTO_CREATE_BUCKETS=true`) or is refused (`false`). |
| **API key** | Belongs to a user (counted against their bucket, so OAuth2 calls and API key calls share the same budget) or to a client application itself (counted against its bucket named `client`). Users create their own (self-service); administrators create them for anyone. Every key starts with `GW_` and is only accepted as `Authorization: Bearer GW_…`. Only the SHA-256 of the key is stored. |
| **Model limits** | Rows in `model_limits` for `(client_app, model)`, at most `amount` per calendar month, in one of two scopes. **`bucket`**: `requests` and/or `tokens` for each bucket (a user's personal bucket, or a team's shared one). **`client`**: `tokens` for all buckets of the client application together. `model = '*'` covers every registered model without its own rows in that scope, as one shared budget. A model with no rows and no `'*'` rows (in either scope) is refused with 403. |
| **Roles** | From the access token's `roles` claim (Entra app roles). `Gateway.Admin` may use the admin API. `Gateway.User` may manage their own API keys, on client applications with `self_service`. API keys have no roles. |

A request must pass every limit that applies: the bucket's, the client application's and the model's global limit.

## Authentication

| Caller sends | Envoy | ext_authz |
|---|---|---|
| `Authorization: Bearer <JWT>` | `jwt_authn` validates the signature, issuer, audience and expiry. Invalid → 401, or 403 for the wrong audience. | Reads `client_id` and `sub` from the payload, then maps them to a bucket. Unregistered client → 403. |
| `Authorization: Bearer GW_…` | Skips the JWT check (rule on the `GW_` prefix; the `Bearer` scheme is matched case-insensitively). | Looks up the key hash. Unknown, expired or revoked → 401. |
| `x-api-key: GW_…` | No token, so it's allowed through (`allow_missing`). | 401: API keys are only accepted in the Authorization header. |
| nothing | Allowed through. | 401. |

After authorization, Envoy removes `authorization` and `x-api-key` and sets `x-gw-bucket`, `x-gw-client-app`, `x-gw-subject`, `x-gw-auth-method` and, on the API key and admin endpoints, `x-gw-roles`, overwriting anything the client sent; one without a value is removed. Add the backend's own credentials on the route (see the comment in `envoy.yaml`). The Azure deployment adds a separate API key on each model's route.

## Roles

llm-access reads roles from the access token's `roles` claim (a list, or a space-separated string; `ACCESS_AUTH_ROLES_CLAIM`). On Azure these are app roles of the gateway's app registration, assigned to users, groups or applications in its enterprise application (see `infra/README.md`, *Identity*).

| Role value | Setting | Allows |
|---|---|---|
| `Gateway.Admin` | `ACCESS_AUTH_ADMIN_ROLE` | The [admin API](#admin-api): models, client applications, their limits, and the API keys of every user and client application. The token's client application doesn't have to be registered, so an admin tool needs no limits. |
| `Gateway.User` | `ACCESS_AUTH_USER_ROLE` | [Self-service API keys](#self-service-api-keys): the caller's own keys, for the client application of the token, if that client application has `self_service = true`. |

Neither role is needed to call models. Both endpoints, and `GET /v1/me`, need an OAuth2 token: an API key can't manage API keys or use the admin API. ext_authz checks the role and passes it to llm-access's HTTP endpoints in `x-gw-roles` (`admin`, `user`), which they check again.

## Self-service API keys

Needs an OAuth2 token with the `Gateway.User` role, of a client application with `self_service = true` (403 otherwise).

```http
POST   /v1/api-keys        {"name": "laptop", "expires_in_days": 90}   → 201, key shown once
GET    /v1/api-keys                                                    → your keys in your bucket, including those an admin created for you
DELETE /v1/api-keys/{id}                                               → 204
```

A revoked key stops working within `ACCESS_CACHE_TTL` (30 s by default).

## Admin API

Needs an OAuth2 token with the `Gateway.Admin` role. Bodies are JSON; unknown fields are refused (400). `PUT` creates (201) or replaces (200). Changes reach ext_authz within `ACCESS_CACHE_TTL`. llm-access logs every change with the administrator's `sub` (`admin: PUT /v1/admin/models/gpt-4o -> 200 by <sub>`), and the access log has the request too.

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
PUT    /v1/admin/clients/{client}   {"name": "Chat application", "self_service": true}
DELETE /v1/admin/clients/{client}   → 204; also removes its buckets, members, API keys and limits
```

**Limits of a client application,** for one model or for `*` (every registered model without its own limits):

```http
GET    /v1/admin/clients/{client}/limits
PUT    /v1/admin/clients/{client}/limits/{model}   {"bucket": {"requests": 500, "tokens": 2000000}, "client": {"tokens": 50000000}}
DELETE /v1/admin/clients/{client}/limits/{model}   → 204; takes the model away from the client (unless '*' covers it)
```

`PUT` replaces all limits of that client application for that model; give at least one. `bucket` applies to each bucket: a user's personal bucket or a team's shared one. `client` is all buckets of the client application together, tokens only. The model must be registered first.

**API keys** of a client application's users, and of the client application itself:

```http
GET    /v1/admin/clients/{client}/api-keys[?subject=<sub>][&type=client]
POST   /v1/admin/clients/{client}/api-keys    {"name": "ci", "expires_in_days": 90, "subject": "<sub>"}   → 201, key shown once
DELETE /v1/admin/clients/{client}/api-keys/{id}                                                             → 204
```

With `subject`, the key belongs to that user and counts against their bucket; a user without one gets a personal bucket, as on first sign-in (409 with `ACCESS_AUTH_AUTO_CREATE_BUCKETS=false`). The user sees it in their own `GET /v1/api-keys`. Without `subject`, the key belongs to the client application and counts against its bucket named `client`; the access log has no `user.sub` for it. `created_by` is the administrator's `sub`.

## Portal

[`portal/`](portal/) is a single-page app (React) for these endpoints, served by nginx, which also proxies `/v1/me`, `/v1/api-keys` and `/v1/admin/` to Envoy on the same origin. Users sign in with OpenID Connect (authorization code flow with PKCE). Users with `Gateway.User` manage their own API keys; administrators with `Gateway.Admin` manage models, client applications, limits and everyone's keys. Locally it runs on <http://localhost:3000> and signs in at the fake IdP. See [`portal/README.md`](portal/README.md) for the settings, the browser security measures and deployment.

The portal is a client application like any other: a key a user creates there belongs to their bucket in the **portal's** client application (its client ID), so register the portal with `self_service` and give it limits. Entra ID makes `sub` unique per user and application, so the portal can't create a key for the same user in another client application's bucket.

**Who am I.** `GET /v1/me` takes any valid access token (no role needed, and the client application needn't be registered) and returns what the portal needs to choose what to show:

```json
{"subject": "alice", "client_app": "gateway-portal", "roles": ["user"], "self_service": true}
```

`roles` are `admin` and/or `user`. `self_service` says the token's client application is registered and allows self-service keys.

## Rate limiting

All limits are **per calendar month**. They reset on the 1st at 00:00 UTC.

ext_authz returns, besides the identity, one entry per configured limit. A **slot** is `requests_month` or `tokens_month` (per bucket), `client_tokens_month` (per client application) or `global_tokens_month` (per model):

```json
"bucket": "…", "client_app": "chat-app",
"model": "gpt-4o", "client_model": "*", "requested_model": "gpt-4o",
"rl_slot":  { "requests_month": "requests_month", "tokens_month": "tokens_month",
              "client_tokens_month": "client_tokens_month", "global_tokens_month": "global_tokens_month" },
"rl_limit": { "requests_month":      { "requests_per_unit": 5,        "unit": "MONTH" },
              "tokens_month":        { "requests_per_unit": 1000,     "unit": "MONTH" },
              "client_tokens_month": { "requests_per_unit": 50000,    "unit": "MONTH" },
              "global_tokens_month": { "requests_per_unit": 10000000, "unit": "MONTH" } }
```

`model` and `client_model` are the row sets the bucket and client limits came from (the model itself or `*`), so a `*` budget is one counter for all the models it covers. The global limit is counted on `requested_model`.

`envoy.yaml` has seven rules:

| Rule | Descriptor | Hits | Effect |
|---|---|---|---|
| `requests_month` | `bucket, model, limit=requests_month` + override `rl_limit.requests_month` | 1 | Counts and checks requests. |
| `tokens_month`, check | `bucket, model, limit=tokens_month` + override `rl_limit.tokens_month` | 0 | Check only: rejected once the counter is over the limit. |
| `tokens_month`, stream done | same | `total_tokens` | Adds the real usage to the same counter. Never blocks this request. |
| `client_tokens_month`, check / stream done | `client_app, model=<client_model>, limit=client_tokens_month` | 0 / `total_tokens` | The same for all buckets of the client application together. |
| `global_tokens_month`, check / stream done | `model=<requested_model>, limit=global_tokens_month` | 0 / `total_tokens` | The same for all client applications together. |

How the rules and the server handle this:
- **Unconfigured slots are skipped.** A slot that isn't configured has no `rl_slot.<slot>` value, so Envoy doesn't generate that descriptor. A client app with only a token limit gets no request counter.
- **Overrides work without server config.** The rate limit server applies the override even though `envoy/ratelimit/llm.yaml` has no descriptors; only the domain must exist.
- **Calendar months need a server setting.** The server only treats `MONTH` as a calendar month with `USE_CALENDAR_MONTH_RATE_LIMIT=true`. Without it, `MONTH` is a rolling 30-day window aligned to the Unix epoch, which doesn't match calendar months.
- **Counter keys.** The Redis key is built from the descriptor entries and the start of the month, e.g. `llm_bucket_<id>_model_gpt-4o_limit_tokens_month_1796083200` (2026-12-01), `llm_client_app_chat-app_model_gpt-4o_limit_client_tokens_month_…` and `llm_model_gpt-4o_limit_global_tokens_month_…`. It expires when the month ends. It doesn't include the limit value, so changing a limit mid-month keeps the current count.

## Configure

Use the [admin API](#admin-api), or SQL:

```sql
-- gpt-4o, at most 50,000,000 tokens a month for everyone together
insert into models (id, monthly_token_limit) values ('gpt-4o', 50000000);

-- its users may manage their own API keys (with the Gateway.User role)
insert into client_applications (id, name, self_service) values ('chat-app', 'Chat application', true);

-- shared bucket for a team
insert into buckets (client_app_id, name) values ('chat-app', 'team-a') returning id;
insert into bucket_members (client_app_id, subject, bucket_id) values ('chat-app', 'alice', '<id>');

-- per month, per bucket: 500 requests AND 2,000,000 tokens on gpt-4o;
-- all of chat-app's buckets together: 20,000,000 tokens
insert into model_limits (client_app_id, model, scope, kind, amount) values
  ('chat-app', 'gpt-4o', 'bucket', 'requests', 500),
  ('chat-app', 'gpt-4o', 'bucket', 'tokens',   2000000),
  ('chat-app', 'gpt-4o', 'client', 'tokens',   20000000);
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
| `ACCESS_AUTH_AUTO_CREATE_BUCKETS` | `true` | personal bucket for unmapped users; `false` → 403 |
| `ACCESS_AUTH_ROLES_CLAIM` | `roles` | claim with the caller's roles: a list or a space-separated string |
| `ACCESS_AUTH_ADMIN_ROLE` | `Gateway.Admin` | role value for the admin API |
| `ACCESS_AUTH_USER_ROLE` | `Gateway.User` | role value for self-service API keys |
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
| `user.sub` | `sub` claim; for an API key, the `sub` of the user who created it | ext_authz `subject` |
| `auth.method` | `oauth2` or `api_key` | ext_authz |
| `api_key.id` | `api_keys.id` of the key used. The key itself is never logged. | ext_authz `api_key_id` |
| `bucket.id` | bucket the request counts against | ext_authz |
| `gen_ai.request.model` | model from the request body | `json_to_metadata` |
| `gen_ai.usage.total_tokens` | int, `usage.total_tokens` from the last SSE event | `sse_to_metadata` |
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
- `llm-access/migrations/`: configuration tables (`001_schema.sql`): client applications, buckets, API keys, models and model limits.
- `llm-access/internal/authz`: ext_authz (JWT claims or API key → bucket, model check, limit metadata). The model is `model` from the request body, or the one a route names in its ext_authz `context_extensions` (the Azure provider routes).
- `llm-access/internal/apikeys`: self-service API key endpoints.
- `llm-access/internal/admin`: admin API.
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

`e2e.sh` runs 130 checks: authentication failures, model access, OAuth2 and API key calls, the `GW_` prefix, API keys refused outside the Authorization header, credential stripping, a monthly token budget shared by two users and an API key, a monthly request limit, the reset at the start of next month, the `'*'` fallback, forged `x-gw-*` headers, key list/revoke, the user role and the self-service switch, the admin API (access, models, clients, limits, user and client keys), a global token limit shared by two client applications, a client-level token limit shared by three users, unregistered and disabled models, `/v1/me`, the portal container (security headers, `/config.json`, the API proxy and the paths it refuses), the fake IdP's authorization code flow with PKCE and refresh token rotation, and one OTLP log record per request with none dropped. All passed on 2026-12-22 with `envoyproxy/envoy:dev` (1.41.0-dev), `envoyproxy/ratelimit:master` and `otel/opentelemetry-collector-contrib:0.167.0`. Run it on a fresh stack (`down -v`): the counters last the whole month.

### Bruno collection

[`bruno/`](bruno/) is a [Bruno](https://www.usebruno.com/) collection with the same flows as requests you can send by hand: tokens, chat calls, API key create/use/list/revoke, error cases, a token budget running out, and the OTLP access log counters. Open the folder in Bruno and pick the **local** environment, or run it from the command line:

```sh
cd bruno
npx @usebruno/cli run --env local
```

It can be run repeatedly on the same stack: chat calls use gpt-4.1 (chat-app's large `'*'` budget), and the rate limit folder uses a new user each run. On 2026-12-22, with `@usebruno/cli` 4.4.0, 37 of 41 tests passed; the 4 failures are all in `02 Chat/Chat completion (OAuth2)`, which uses an interactive authorization-code flow that the command-line runner can't complete.

## Known behaviour and limits

- **Rejected requests are still counted.** This is how the stock server works: it always increments. A request refused because the token budget is used up still counts towards the monthly request limit. `STOP_CACHE_KEY_INCREMENT_WHEN_OVERLIMIT=true` on the rate limit server changes this, but it also stops counting when another key is only *near* its limit.
- **The token check rejects only when the counter is *over* the limit (`used > limit`).** At exactly the limit, one more request passes.
- **One request can overshoot the token budget.** The charge is sent after the stream, so the budget is enforced from the next request. Concurrent streams can all pass the check before any is charged.
- **A client that disconnects mid-stream is not charged tokens.**
- **Only `text/event-stream` responses are charged tokens.** Non-streaming responses are not.
- **The rate limit server needs a recent build.** Per-descriptor `hits_addend` (which the check and the charge rely on) was added in December 2024. Pin a commit tag of `envoyproxy/ratelimit` instead of `master` (build argument `RATELIMIT_IMAGE` in `envoy/Dockerfile`).
- **llm-access's HTTP port must only be reachable from Envoy.** The API key endpoints, the admin API and `/v1/me` trust the `x-gw-*` headers that ext_authz sets, including the roles.
- **Client-level and global limits overshoot more.** They are checked and charged like a bucket's token budget, but many buckets (or client applications) stream at the same time, so more requests can pass the check before the counter is charged.
- **Limits are uint32:** at most 4294967295 tokens a month, also for a global limit.
- **Admin changes take up to `ACCESS_CACHE_TTL` to reach ext_authz**, except the self-service switch, which is read on every API key request.
- **Only registered models can be called.** `'*'` limits don't make a model available: a model that isn't in `models` is refused (403), even with limits.
- **The request body is buffered** for `json_to_metadata`, to read the model. Responses still stream.
- **Budgets reset in full on the 1st.** A bucket can use its whole budget on the last day of a month and again on the 1st. There is no carry-over of unused budget.
- **Envoy marks `sse_to_metadata` and the JSON content parser as work-in-progress.**
- **Failure modes differ.** If ext_authz fails, requests are refused (503). If the rate limit server fails, requests are allowed (`failure_mode_deny: false`).
