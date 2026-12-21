# Azure deployment (Bicep)

Deploys the gateway to Azure with [Azure Verified Modules](https://aka.ms/avm) (AVM):

```
client ──HTTPS──► Container Apps ingress ──► Envoy app ─────────────────────────► LLM backend
                                              │ envoy + rate limit server        (llmBackendHost)
                                              │ otel-collector (sidecar)
                                              ├─ JWKS ──► Microsoft Entra ID
                                              ├─ TCP ──► llm-access app ──Entra token──► PostgreSQL (private endpoint)
                                              └─ TLS ──► Azure Cache for Redis, Basic (private endpoint)

db-init job (manual trigger) ──Entra token──► PostgreSQL: database, roles, migrations, grants
```

## What is deployed

| Resource | AVM module | Notes |
|---|---|---|
| Log Analytics workspace | `avm/res/operational-insights/workspace` | Container Apps console and system logs. |
| Virtual network | `avm/res/network/virtual-network` | `/23` delegated to Container Apps, `/24` for private endpoints. |
| Private DNS zones (3) | `avm/res/network/private-dns-zone` | PostgreSQL, Redis, Key Vault. |
| Container registry (Basic) | `avm/res/container-registry/registry` | Images; pulled with the apps' system-assigned identities (`AcrPull`). No admin user. |
| Key Vault | `avm/res/key-vault/vault` | Redis access key and the optional LLM backend credential. Private endpoint only, RBAC. |
| Azure Cache for Redis (Basic) | `avm/res/cache/redis` | Rate limit counters. TLS only, private endpoint only. |
| Azure Database for PostgreSQL | `avm/res/db-for-postgre-sql/flexible-server` | Configuration. **Entra authentication only**, private endpoint only. |
| Container Apps environment | `avm/res/app/managed-environment` | Workload profiles (Consumption), in the virtual network. |
| Container app `envoy` | `avm/res/app/container-app` | Public HTTPS ingress → port 10000. Envoy + rate limit server, collector sidecar. |
| Container app `llm-access` | `avm/res/app/container-app` | Internal TCP ingress: 9001 (ext_authz), 8080 (API keys). |
| Container Apps job `db-init` | `avm/res/app/job` | Manual trigger; runs the init scripts. |
| Role assignments | `avm/ptn/authorization/resource-role-assignment` | For the apps' system-assigned identities: `AcrPull`, `Key Vault Secrets User`, and optionally `Monitoring Metrics Publisher` on the DCR. |
| Entra app registration | none: Microsoft Graph Bicep extension | AVM has no Microsoft Graph modules. [`modules/entra-app.bicep`](modules/entra-app.bicep). Skipped when you pass an existing one. |

## Identity

**Callers: Microsoft Entra ID.** `main.bicep` creates an app registration for the gateway (or uses yours: `ENTRA_API_APP_ID`) that issues **v2.0** access tokens. It has a delegated scope and an application role, both `Gateway.Access`. Envoy's `jwt_authn` checks the following, taking the values from [`envoy/envoy.azure.yaml`](../envoy/envoy.azure.yaml):

- **Issuer:** `https://login.microsoftonline.com/<tenant>/v2.0`
- **Audience:** the app's client ID or its application ID URI
- **Signing keys:** Entra's JWKS

llm-access then works as it does locally:

- **Client application:** the `azp` claim, which is the caller's Entra **application (client) ID** (`ACCESS_AUTH_CLIENT_ID_CLAIMS=azp,appid`). The `id` in `client_applications` is therefore that GUID.
- **User:** the `sub` claim. For users, Entra makes `sub` unique per user *and* application. For the client credentials flow, it is the calling app's service principal.
- **API keys:** work as before, created with an Entra token.

With `entraAppRoleAssignmentRequired=true`, Entra only issues tokens to users and apps assigned to the gateway's enterprise application. Without it, any app in the tenant can get a token, and `client_applications` decides who gets through.

**Workloads: system-assigned managed identities only, no passwords.** A system-assigned identity has the name of its app, and so does its PostgreSQL role.

| Identity of | Permissions |
|---|---|
| `ca-…-envoy` | `AcrPull`; `Key Vault Secrets User` (Redis key, backend credential); `Monitoring Metrics Publisher` on the DCR when access logs go to Azure Monitor (used by the collector). |
| `ca-…-llm-access` | `AcrPull`. A PostgreSQL role with the app's name, created by db-init, with read/write on the tables. llm-access signs in with an Entra token (`ACCESS_DATABASE_ENTRA_AUTH=true`). |
| `caj-…-db-init` | `AcrPull`. **Entra administrator** of the PostgreSQL server. |

A system-assigned identity only exists once its app does, but the app needs `AcrPull` (and Envoy needs Key Vault access) to start. So an app's first deployment is a **bootstrap**:
1. The app is created with a public placeholder image (`mcr.microsoft.com/k8se/quickstart`), without the registry or Key Vault.
2. Its role assignments are created, and for db-init, the PostgreSQL administrator.
3. The next deployment switches the app to the real image.

`deploy.sh` does this for every app or job that doesn't exist yet (`bootstrap` parameter).

The only secret is the Redis access key: the rate limit server (`envoyproxy/ratelimit`) can't sign in with Entra. The Redis module writes the key to Key Vault, and the Envoy app reads it from there.

## Deploy

Prerequisites:
- **Azure CLI:** signed in to the subscription (`az login`).
- **Bicep:** 0.38 or later (`az bicep upgrade`).
- **Docker:** builds the images.
- **Azure permissions:** Owner, or Contributor + User Access Administrator, on the resource group, because the deployment creates role assignments.
- **Entra permissions:** to create app registrations (for example Application Developer). Not needed if you pass `ENTRA_API_APP_ID`.

```sh
export LLMGW_ENV=dev                                  # in resource names
export LLM_BACKEND_HOST=myresource.openai.azure.com   # required
export UPSTREAM_AUTH_HEADER=api-key                   # optional backend credential
export UPSTREAM_AUTH_VALUE=...                        #   (stored in Key Vault)
infra/deploy.sh rg-llmgw-dev westeurope
```

[`deploy.sh`](deploy.sh) runs four steps:
1. **Infrastructure:** deploys everything except the apps and the job (`DEPLOY_APPS=false`).
2. **Images:** builds `llm-envoy`, `llm-access` and `db-init` and pushes them to the registry with tag `IMAGE_TAG` (default: the git commit). Imports the OpenTelemetry Collector image.
3. **Apps and job:** deploys again with the container apps, the db-init job and their role assignments. On the first run, the apps are bootstrapped first (see *Identity*). After that, the script waits two minutes for the role assignments to take effect.
4. **Init job:** starts db-init and waits for it.

Run it again for every change: all steps are safe to repeat. The parameters are in [`main.bicepparam`](main.bicepparam). Values that differ per environment, and secrets, are read from environment variables there.

For an LLM backend without TLS (for example an internal service), set `llmBackendTls=false` and `llmBackendPort` in `main.bicepparam`.

## After deploying

**1. Register a client application.** Its `id` is the client's Entra application (client) ID:

```sql
insert into client_applications (id, name) values ('<client app id>', 'Chat application');
insert into model_limits (client_app_id, model, kind, amount) values
  ('<client app id>', 'gpt-4o', 'requests', 500),
  ('<client app id>', 'gpt-4o', 'tokens',   2000000);
```

PostgreSQL has no public endpoint and accepts Entra sign-ins only. To run SQL:
- **Who can sign in:** add yourself or an operator group to `postgresEntraAdmins` in `main.bicepparam`. Entra administrators can change the tables (db-init grants them access).
- **Network:** connect from a network that reaches the private endpoint, such as a peered network, a VPN or a jump host. For a dev environment, you can briefly turn on public access with a firewall rule for your IP instead.
- **Connect** with an Entra token as the password:

```sh
export PGPASSWORD=$(az account get-access-token --resource-type oss-rdbms --query accessToken -o tsv)
psql "host=<postgresFqdn> dbname=access user=<your UPN or group name> sslmode=require"
```

**2. Get a token and call the gateway.** For example, an application with the client credentials flow. `deploy.sh` prints the token endpoint and the scope:

```sh
token=$(curl -s <entraTokenEndpoint> -d grant_type=client_credentials \
  -d client_id=<client app id> -d client_secret=<secret> -d scope=<entraApiScope> | jq -r .access_token)
curl https://<gateway>/v1/chat/completions -H "Authorization: Bearer $token" \
  -H 'content-type: application/json' -d '{"model":"gpt-4o","stream":true,"messages":[...]}'
```

For a user, the client app requests the delegated scope `<application ID URI>/Gateway.Access`.

## The db-init job

[`db-init/`](../db-init/) is an image (`postgres:17-alpine` + `curl` + `jq`) that gets an Entra token for the job's system-assigned identity and runs [`db-init/init.d/*.sh`](../db-init/init.d/) in name order:

| Script | |
|---|---|
| `10-database.sh` | Creates the `access` database, owned by the job identity. |
| `20-app-role.sh` | Creates the Entra role for llm-access's identity (`pgaadauth_create_principal_with_oid`). |
| `30-migrations.sh` | Applies `llm-access/migrations/*.sql` in order, each once and in its own transaction, recorded in `db_init_migrations`. |
| `40-grants.sh` | Read/write on the tables for llm-access and the Entra administrators, also for later tables. |

The job has a manual trigger. `deploy.sh` starts it after every deployment, and every script is safe to run again. To run it by hand:

```sh
az containerapp job start -g <rg> -n <dbInitJobName>
```

- **Schema changes:** add a new file in `llm-access/migrations/` (`002_….sql`). Don't change one that has already been applied, because it won't run again.
- **Other init work:** add a script to `init.d/`.

## Access logs

The collector runs as a sidecar in the Envoy app, and Envoy sends to `127.0.0.1:4317`.
- **Default:** it writes one line per record to the console (`otel-collector/console.yaml`). The lines end up in Log Analytics, table `ContainerAppConsoleLogs_CL`.
- **Structured records in Azure Monitor:** create Application Insights with OTLP support, as described in the main README under *Access logs*. Then set `OTLP_LOGS_ENDPOINT` and `OTLP_DCR_RESOURCE_ID`. The collector switches to `otel-collector/azure.yaml`, and Envoy's system-assigned identity gets `Monitoring Metrics Publisher` on the DCR.

## How the configuration gets to the containers

- **Envoy:** `envoy/envoy.azure.yaml` is a copy of `envoy.yaml` for Azure. Bicep fills in its `__PLACEHOLDERS__` and mounts it as a Container Apps secret volume at `/etc/envoy-azure/envoy.yaml`. **Keep it in step with `envoy.yaml`.**
- **Collector:** its configuration is mounted the same way at `/etc/otelcol/`.
- **Redeploys:** a change to either configuration starts a new revision (`CONFIG_HASH`).
- **llm-access:** configured with `ACCESS_*` environment variables, as in `.env.example`.

## Validation

Not yet deployed to Azure. Checked locally:
- **Bicep:** `bicep build` (0.50.24) of `main.bicep` without warnings, and `bicep build-params` of `main.bicepparam`.
- **Envoy:** `envoy --mode validate` on `envoy.azure.yaml`, rendered with TLS + credential header and without.
- **Collector:** `otelcol-contrib validate` on `console.yaml` and `azure.yaml`.
- **db-init:** run twice against PostgreSQL 17, with a stub for Azure's `pgaadauth_create_principal_with_oid`.
- **llm-access:** `go test`, and `e2e.sh` (39 checks) on the local stack.

## Known limits

- **Basic Redis has no replica and no SLA.** If the node is restarted or patched, the counters can be lost, which resets the month's budgets. Use Standard (`skuName` in the Redis module) to keep them.
- **Azure Cache for Redis is being retired** in favour of Azure Managed Redis. Check that your subscription can still create new caches, and plan the move.
- **Container Apps ingress ends a request after 240 seconds,** so longer streams are cut off. Such a stream is not charged tokens (see *Known behaviour* in the main README).
- **Key Vault purge protection** (default on) keeps a deleted vault's name for 90 days. Set `keyVaultPurgeProtection=false` for short-lived environments.
- **The PostgreSQL defaults are small:** Burstable `Standard_B1ms`, no high availability. Change `postgresSkuName`, `postgresTier` and the module's `highAvailability` for production.
