# LLM gateway: authentication and rate limiting with Envoy

Envoy sits in front of the LLM backends. Callers authenticate with an OAuth2 access token or an API key. Each caller maps to a **bucket**. Limits are configured in PostgreSQL per **client application and model**. The stock Envoy rate limit server (`envoyproxy/ratelimit`, Redis-backed) does the counting, per bucket, model and calendar month. Requests are limited before they go upstream; tokens are charged from the usage in the last SSE event of each streamed response.

```
client ──► Envoy ─────────────────────────────────────────────► LLM backend (SSE)
            1 jwt_authn         validate OAuth2 JWT (JWKS)
            2 json_to_metadata  "model" from the request body
            3 ext_authz ────────► gateway-service (Go) ──► PostgreSQL
            │                       identity → bucket, model check,      (configuration)
            │                       limits for (client app, model) as metadata
            4 sse_to_metadata   usage.total_tokens from the last SSE event
            5 ratelimit ────────► envoyproxy/ratelimit ──► Redis
                                    limits arrive as limit overrides     (counters)
            └───────── one container ─────────┘
```

**The split:**
- **gateway-service** decides *who* the caller is, *which* bucket they count against, and *what* their limits are.
- **envoyproxy/ratelimit** only counts and compares. Its config declares the domain and no descriptors. It runs in the Envoy container (see [Envoy container](#envoy-container)).

## Concepts

| | |
|---|---|
| **Client application** | An OAuth2 client (`client_id` claim, or `azp`). Limits are configured per client application and model. |
| **Bucket** | What usage is counted against. Belongs to one client application. `(client_id, sub)` maps to a bucket through `bucket_members`, so several users can share one. A user without a mapping gets a personal bucket on first use (`GATEWAY_AUTH_AUTO_CREATE_BUCKETS=true`) or is refused (`false`). |
| **API key** | Created by a user with their OAuth2 token. It maps to that user's bucket, so OAuth2 calls and API key calls share the same budget. Every key starts with `GW_` and is only accepted as `Authorization: Bearer GW_…`. Only the SHA-256 of the key is stored. |
| **Model limits** | Rows in `model_limits` for `(client_app, model)`: at most `amount` `requests` and/or `tokens` per calendar month, per bucket. Both must allow a request. `model = '*'` covers every model without its own rows, as one shared budget. A model with neither its own rows nor `'*'` rows is refused with 403. |

## Authentication

| Caller sends | Envoy | ext_authz |
|---|---|---|
| `Authorization: Bearer <JWT>` | `jwt_authn` validates the signature, issuer, audience and expiry. Invalid → 401, or 403 for the wrong audience. | Reads `client_id` and `sub` from the payload, then maps them to a bucket. Unregistered client → 403. |
| `Authorization: Bearer GW_…` | Skips the JWT check (rule on the `GW_` prefix; the `Bearer` scheme is matched case-insensitively). | Looks up the key hash. Unknown, expired or revoked → 401. |
| `x-api-key: GW_…` | No token, so it's allowed through (`allow_missing`). | 401: API keys are only accepted in the Authorization header. |
| nothing | Allowed through. | 401. |

After authorization, Envoy removes `authorization` and `x-api-key` and sets `x-gw-bucket`, `x-gw-client-app`, `x-gw-subject` and `x-gw-auth-method`, overwriting anything the client sent. Add the backend's own credentials on the route (see the comment in `envoy.yaml`).

## API keys (OAuth2 token required)

```http
POST   /v1/api-keys        {"name": "laptop", "expires_in_days": 90}   → 201, key shown once
GET    /v1/api-keys                                                    → keys you created in your bucket
DELETE /v1/api-keys/{id}                                               → 204
```

An API key can't be used to manage API keys. A revoked key stops working within `GATEWAY_CACHE_TTL` (30 s by default).

## Rate limiting

All limits are **per calendar month**. They reset on the 1st at 00:00 UTC.

ext_authz returns, besides the identity, one entry per configured limit. A **slot** is `requests_month` or `tokens_month`:

```json
"bucket": "…", "model": "gpt-4o",
"rl_slot":  { "requests_month": "requests_month", "tokens_month": "tokens_month" },
"rl_limit": { "requests_month": { "requests_per_unit": 5,    "unit": "MONTH" },
              "tokens_month":   { "requests_per_unit": 1000, "unit": "MONTH" } }
```

`envoy.yaml` has three rules:

| Rule | Descriptor | Hits | Effect |
|---|---|---|---|
| `requests_month` | `bucket, model, limit=requests_month` + override `rl_limit.requests_month` | 1 | Counts and checks requests. |
| `tokens_month`, check | `bucket, model, limit=tokens_month` + override `rl_limit.tokens_month` | 0 | Check only: rejected once the counter is over the limit. |
| `tokens_month`, stream done | same | `total_tokens` | Adds the real usage to the same counter. Never blocks this request. |

How the rules and the server handle this:
- **Unconfigured slots are skipped.** A slot that isn't configured has no `rl_slot.<slot>` value, so Envoy doesn't generate that descriptor. A client app with only a token limit gets no request counter.
- **Overrides work without server config.** The rate limit server applies the override even though `envoy/ratelimit/llm.yaml` has no descriptors; only the domain must exist.
- **Calendar months need a server setting.** The server only treats `MONTH` as a calendar month with `USE_CALENDAR_MONTH_RATE_LIMIT=true`. Without it, `MONTH` is a rolling 30-day window aligned to the Unix epoch, which doesn't match calendar months.
- **Counter keys.** The Redis key is built from the descriptor entries and the start of the month, e.g. `llm_bucket_<id>_model_gpt-4o_limit_tokens_month_1796083200` (2026-12-01). It expires when the month ends. It doesn't include the limit value, so changing a limit mid-month keeps the current count.

## Configure

```sql
insert into client_applications (id, name) values ('chat-app', 'Chat application');

-- shared bucket for a team
insert into buckets (client_app_id, name) values ('chat-app', 'team-a') returning id;
insert into bucket_members (client_app_id, subject, bucket_id) values ('chat-app', 'alice', '<id>');

-- per month, per bucket: 500 requests AND 2,000,000 tokens on gpt-4o
insert into model_limits (client_app_id, model, kind, amount) values
  ('chat-app', 'gpt-4o', 'requests', 500),
  ('chat-app', 'gpt-4o', 'tokens',   2000000);
```

Changes take effect within `GATEWAY_CACHE_TTL`. Amounts are at most 4294967295, the API's uint32.

### Gateway service settings

All settings come from `GATEWAY_*` environment variables. [`gateway-service/.env.example`](gateway-service/.env.example) lists every variable with its default and an explanation; you can use it with `docker run --env-file` or compose's `env_file`.

| Variable | Default | |
|---|---|---|
| `GATEWAY_LISTEN_GRPC` / `GATEWAY_LISTEN_HTTP` | `:9001` / `:8080` | ext_authz / API key endpoints |
| `GATEWAY_DATABASE_URL` | required | PostgreSQL connection URL, including the password |
| `GATEWAY_DATABASE_MAX_CONNS` | `10` | connection pool size |
| `GATEWAY_AUTH_CLIENT_ID_CLAIMS` | `client_id,azp` | first non-empty claim is the client application |
| `GATEWAY_AUTH_AUTO_CREATE_BUCKETS` | `true` | personal bucket for unmapped users; `false` → 403 |
| `GATEWAY_CACHE_TTL` | `30s` | identities, key lookups and limits |
| `GATEWAY_CACHE_MAX_PRINCIPALS` | `100000` | cache size |
| `GATEWAY_CACHE_MAX_MODEL_LIMITS` | `10000` | cache size |
| `GATEWAY_SHUTDOWN_TIMEOUT` | `10s` | wait for in-flight requests on shutdown |

- **Format:** lists are comma-separated, durations use Go syntax (`30s`, `5m`), booleans are `true`/`false`. Empty variables are ignored.
- **Errors:** a missing `GATEWAY_DATABASE_URL` or an invalid value stops the service at startup, e.g. `GATEWAY_CACHE_TTL: time: invalid duration "soon"`.
- **Startup log:** it names the variables that were set, never their values, e.g. `settings from defaults + GATEWAY_DATABASE_URL, GATEWAY_CACHE_TTL`.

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

## Files

- `envoy/envoy.yaml`: filters, routes and the three rate limit rules.
- `envoy/Dockerfile`, `envoy/start.sh`: the Envoy image with the rate limit server added.
- `envoy/ratelimit/llm.yaml`: rate limit server domain (no descriptors), built into the image.
- `gateway-service/migrations/001_schema.sql`: configuration tables.
- `gateway-service/internal/authz`: ext_authz (JWT claims or API key → bucket, model check, limit metadata).
- `gateway-service/internal/apikeys`: API key endpoints.
- `gateway-service/internal/store`: all SQL.
- `gateway-service/internal/config`: reads the `GATEWAY_*` environment variables.
- `gateway-service/.env.example`: every variable with its default.
- `gateway-service/testing/`: fake IdP, fake LLM, example `seed.sql` and `e2e.sh`.

## Run the tests

```sh
docker compose -p llmgw up -d --build
bash gateway-service/testing/e2e.sh
docker compose -p llmgw down -v
```

`e2e.sh` runs 37 checks: authentication failures, model access, OAuth2 and API key calls, the `GW_` prefix, API keys refused outside the Authorization header, credential stripping, a monthly token budget shared by two users and an API key, a monthly request limit, the reset at the start of next month, the `'*'` fallback, forged `x-gw-*` headers, and key list/revoke. All passed on 2026-12-21 with `envoyproxy/envoy:dev` and `envoyproxy/ratelimit:master`. Run it on a fresh stack (`down -v`): the counters last the whole month.

## Known behaviour and limits

- **Rejected requests are still counted.** This is how the stock server works: it always increments. A request refused because the token budget is used up still counts towards the monthly request limit. `STOP_CACHE_KEY_INCREMENT_WHEN_OVERLIMIT=true` on the rate limit server changes this, but it also stops counting when another key is only *near* its limit.
- **The token check rejects only when the counter is *over* the limit (`used > limit`).** At exactly the limit, one more request passes.
- **One request can overshoot the token budget.** The charge is sent after the stream, so the budget is enforced from the next request. Concurrent streams can all pass the check before any is charged.
- **A client that disconnects mid-stream is not charged tokens.**
- **Only `text/event-stream` responses are charged tokens.** Non-streaming responses are not.
- **The rate limit server needs a recent build.** Per-descriptor `hits_addend` (which the check and the charge rely on) was added in December 2024. Pin a commit tag of `envoyproxy/ratelimit` instead of `master` (build argument `RATELIMIT_IMAGE` in `envoy/Dockerfile`).
- **The gateway's HTTP port must only be reachable from Envoy.** The API key endpoints trust the `x-gw-*` headers that ext_authz sets.
- **The request body is buffered** for `json_to_metadata`, to read the model. Responses still stream.
- **Budgets reset in full on the 1st.** A bucket can use its whole budget on the last day of a month and again on the 1st. There is no carry-over of unused budget.
- **Envoy marks `sse_to_metadata` and the JSON content parser as work-in-progress.**
- **Failure modes differ.** If ext_authz fails, requests are refused (503). If the rate limit server fails, requests are allowed (`failure_mode_deny: false`).
