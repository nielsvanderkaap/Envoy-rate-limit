# Azure deployment (Bicep)

Deploys the gateway to Azure with [Azure Verified Modules](https://aka.ms/avm) (AVM):

```
client ──HTTPS──► Container Apps ingress ──► Envoy app ──/v1/<provider>/<model>/, own API key──► Foundry resource per model
                                              │ envoy + rate limit server            primary:   gpt-5.4 · gpt-5.4-mini · gpt-5.4-nano
                                              │                                      secondary: gpt-5.4-mini
                                              │ otel-collector (sidecar) ──OTLP──► data collection endpoint/rule ──► Log Analytics
                                              ├─ JWKS ──► Microsoft Entra ID
                                              ├─ TCP ──► llm-access app ──Entra token──► PostgreSQL
                                              └─ TLS ──► Azure Managed Redis

browser ──HTTPS──► portal app (nginx + React) ──/v1/me, /v1/admin/──► Envoy app
   └──── sign-in (authorization code + PKCE) ──► Microsoft Entra ID

db-init job (manual trigger) ──Entra token──► PostgreSQL: database, roles, migrations, grants, portal client application
```

## What is deployed

| Resource | AVM module | Notes |
|---|---|---|
| Log Analytics workspace | `avm/res/operational-insights/workspace` | Access logs (OTLP) and Container Apps logs. |
| Data collection endpoint | `avm/res/insights/data-collection-endpoint` | OTLP ingestion endpoint for the access logs. Public. Only with `otlpAccessLogs`. |
| Data collection rule | none: `Microsoft.Insights/dataCollectionRules` | AVM's module has no OTLP sources (`directDataSources`). Takes OTLP logs (stream `Microsoft-OTel-Logs`) and writes them to the workspace. Only with `otlpAccessLogs`. |
| Container registry (Basic) | `avm/res/container-registry/registry` | Images; pulled with the apps' system-assigned identities (`AcrPull`). No admin user. |
| Key Vault | `avm/res/key-vault/vault` | Redis access key (a secret written by the template from the database's keys) and the models' API keys. Public endpoint, RBAC. No purge protection (`keyVaultPurgeProtection`), so a deleted vault can be purged and its name reused: `az keyvault purge -n <name>`. |
| Azure Managed Redis (`Balanced_B0`, high availability) | `avm/res/cache/redis-enterprise` | Rate limit counters. TLS on port 10000, Enterprise clustering (one endpoint), access key; public endpoint. Size: `redisSkuName`. |
| Azure Database for PostgreSQL | `avm/res/db-for-postgre-sql/flexible-server` | Configuration. **Entra authentication only**; public endpoint, firewall allows Azure services. |
| Microsoft Foundry (one per model, per provider) | `avm/res/cognitive-services/account` | Kind `AIServices`, one model deployment each (see *LLM backend*). API key authentication, public endpoint. The module writes key 1 to Key Vault. |
| Container Apps environment | `avm/res/app/managed-environment` | Workload profiles (Consumption), no virtual network. |
| Container app `envoy` | `avm/res/app/container-app` | Public HTTPS ingress → port 10000. Envoy + rate limit server; collector sidecar with `otlpAccessLogs`. |
| Container app `llm-access` | `avm/res/app/container-app` | Internal TCP ingress: 9001 (ext_authz), 8080 (API keys). |
| Container app `portal` | `avm/res/app/container-app` | Public HTTPS ingress → port 8080. The [management portal](../portal/) (nginx); proxies the management API to Envoy. Only with `deployPortal` (default on). |
| Container Apps job `db-init` | `avm/res/app/job` | Manual trigger; runs the init scripts. |
| Role assignments | `avm/ptn/authorization/resource-role-assignment` | For the apps' system-assigned identities: `AcrPull`, `Key Vault Secrets User`, and `Monitoring Metrics Publisher` on the data collection rule. |
| Entra app registration | none: Microsoft Graph Bicep extension | AVM has no Microsoft Graph modules. [`modules/entra-app.bicep`](modules/entra-app.bicep). Skipped when you pass an existing one. |
| Entra app registration for the portal | none: Microsoft Graph Bicep extension | Single-page application. [`modules/entra-portal-app.bicep`](modules/entra-portal-app.bicep). Only with `deployPortal`; skipped when you pass an existing one (`ENTRA_PORTAL_APP_ID`). |

## Identity

**Callers: Microsoft Entra ID.** `main.bicep` creates an app registration for the gateway (or uses yours: `ENTRA_API_APP_ID`) that issues **v2.0** access tokens. It has a delegated scope `Gateway.Access`, which **needs an administrator's consent for each client:** users can't consent to it themselves (admin-consent only), and no client is pre-authorized, the portal included. An LLM client is an app registration with the gateway's API permission `Gateway.Access`, for which an administrator granted consent (**API permissions → Grant admin consent for <tenant>**); it also needs to be registered in `client_applications`, with limits. Its only app role is the one llm-access checks, for users and applications: `Gateway.Admin` (the admin API). Assign it in the enterprise application (**Users and groups**, or an application permission for apps); Entra puts it in the token's `roles` claim. Its tokens also carry a `groups` claim (`groupMembershipClaims: SecurityGroup`): the object IDs of the security groups the user is a member of, nested memberships included, for the self-service groups of the client applications (below). Envoy's `jwt_authn` checks the following, taking the values from [`envoy/envoy.azure.yaml`](../envoy/envoy.azure.yaml):

- **Issuer:** `https://login.microsoftonline.com/<tenant>/v2.0`
- **Audience:** the app's client ID or its application ID URI
- **Signing keys:** Entra's JWKS

llm-access then works as it does locally:

- **Client application:** the `azp` claim, which is the caller's Entra **application (client) ID** (`ACCESS_AUTH_CLIENT_ID_CLAIMS=azp,appid`). The `id` in `client_applications` is therefore that GUID.
- **User:** the `oid` claim, the object ID: the same in every application, and the ID the Entra admin center shows for the user. For the client credentials flow, it is the calling app's service principal. Entra's `sub` isn't used: it is pairwise, different in every application.
- **API keys:** a user creates their own (in the portal, for example) for each client application whose self-service group they are in: set a client application's `self_service_group` to the **object ID** of an Entra security group, and its members, also through nested groups, may manage their own keys in it. Users in more than 200 groups get no `groups` claim (Entra's overage claim instead) and so no self-service. An administrator creates them for any user or client application. For a user, the admin API needs the user's object ID (Entra admin center, **Users**, or `az ad user show --id <upn> --query id`).

With `entraAppRoleAssignmentRequired=true`, Entra only issues tokens to users and apps assigned to the gateway's enterprise application. Without it, any app in the tenant can get a token, and `client_applications` decides who gets through. Entra's group-based assignment doesn't follow nested groups: with assignment required, members of a nested self-service group can't get a token unless they are assigned some other way.

**An existing gateway app registration** (`ENTRA_API_APP_ID`) needs the groups claim too: **Token configuration → Add groups claim → Security groups**, with **Group ID** for the access token.

**Applications (client credentials).** The gateway has no application permission to consent to. With `entraAppRoleAssignmentRequired=false` (the default) Entra still issues app-only tokens for the gateway to any application in the tenant, without a `roles` claim, so only `client_applications` decides which applications get through. With `entraAppRoleAssignmentRequired=true`, an application only gets a token when it is assigned an app role, and `Gateway.Admin` is the only one.

**`Gateway.Access.All` and `Gateway.User` are gone.** Self-service groups replace `Gateway.User`. An app registration from an earlier version still has both roles, and Entra only deletes disabled app roles, so the deploy fails until you disable them: **App registrations → <gateway app> → App roles**, edit each, clear **Do you want to enable this app role?**, save; then deploy. Remove their assignments in the enterprise application (and the `Gateway.Access.All` API permission and its consent on client apps) first. **A database created before self-service groups** has `001_schema.sql` applied already with the old `self_service` column, and db-init doesn't apply a migration twice. Change it once by hand (as an Entra administrator of PostgreSQL, see *After deploying*), then set a group on each client application that allowed self-service:

```sql
alter table client_applications
    add column self_service_group text check (self_service_group <> ''),
    drop column self_service;
```

**The portal** has its own app registration, a single-page application (no secret) with the redirect URIs `https://<portal>/callback` and `https://<portal>/signed-out`. It signs users in with the authorization code flow and PKCE and requests `openid profile <gateway app ID>/Gateway.Access` (no `offline_access`: it uses no refresh tokens) (output `entraApiUserScope`; the gateway app has no application ID URI, so scopes use its app ID). Like any client, it gets `Gateway.Access` only through an administrator's consent: its app registration declares `Gateway.Access` with `openid` and `profile`, so one **Grant admin consent** on it covers them all (see *After deploying*). Until then, users get Entra's *Need admin approval*. The role stays on the **gateway's** enterprise application: `Gateway.Admin` assigned there, and the groups claim of the gateway's app registration, end up in the portal's access token. With an existing gateway app (`ENTRA_API_APP_ID`), Bicep doesn't know its scope's ID: add `Gateway.Access` under **API permissions** of the portal's app registration yourself before granting consent. That gateway app's scope should be admin-consent only too (**Expose an API → Who can consent: Admins only**), without pre-authorized clients.

**Upgrading** from a version that pre-authorized the portal: the redeploy clears the pre-authorization and makes the scope admin-consent only. Grant admin consent on the portal's app registration right after, or users can't sign in to it. Consent users gave themselves to `Gateway.Access` for other clients stays until an administrator removes it (the client's enterprise application → **Permissions**).

**Workloads: system-assigned managed identities only, no passwords.** A system-assigned identity has the name of its app, and so does its PostgreSQL role.

| Identity of | Permissions |
|---|---|
| `ca-…-envoy` | `AcrPull`; `Key Vault Secrets User` (Redis key, the models' API keys); `Monitoring Metrics Publisher` on the DCR when access logs go to Azure Monitor (used by the collector). |
| `ca-…-llm-access` | `AcrPull`. A PostgreSQL role with the app's name, created by db-init, with read/write on the tables. llm-access signs in with an Entra token (`ACCESS_DATABASE_ENTRA_AUTH=true`). |
| `ca-…-portal` | `AcrPull` only. No secrets, Key Vault or database: it calls the gateway with the signed-in user's token. |
| `caj-…-db-init` | `AcrPull`. **Entra administrator** of the PostgreSQL server. |

A system-assigned identity only exists once its app does, but the app needs `AcrPull` (and Envoy needs Key Vault access) to start. So an app's first deployment is a **bootstrap**:
1. The app is created with a public placeholder image (`mcr.microsoft.com/k8se/quickstart`), without the registry or Key Vault.
2. Its role assignments are created, and for db-init, the PostgreSQL administrator.
3. The next deployment switches the app to the real image.

`deploy.sh` does this for every app or job that doesn't exist yet (`bootstrap` parameter).

Two kinds of secrets remain, both created by Azure, written to Key Vault by their modules and read from there by the Envoy app:
- **Redis access key:** the rate limit server (`envoyproxy/ratelimit`) can't sign in with Entra.
- **The models' API keys:** one per Foundry resource (see *LLM backend*).

## LLM backend: model providers

A **provider** is a backend with its own models: here two Microsoft Foundry instances, `primary` and `secondary`. Clients choose the provider and the model in the path: `/v1/<provider>/<model>/<OpenAI API path>`, for example `POST /v1/secondary/gpt-5.4-mini/chat/completions`. With an OpenAI SDK, that is the base URL `https://<gateway>/v1/secondary/gpt-5.4-mini`.

The providers and their models are set in `llmProviders` in [`main.bicepparam`](main.bicepparam). Each model gets its own Foundry resource (so its own API key) with one deployment named after the model:

| Provider | Path | Deployment (= `model` in the body) | Version | SKU | Capacity |
|---|---|---|---|---|---|
| `primary` | `/v1/primary/gpt-5.4/` | `gpt-5.4` | 2026-03-05 | GlobalStandard | 10 (10K tokens per minute) |
| | `/v1/primary/gpt-5.4-mini/` | `gpt-5.4-mini` | 2026-03-17 | GlobalStandard | 10 |
| | `/v1/primary/gpt-5.4-nano/` | `gpt-5.4-nano` | 2026-03-17 | GlobalStandard | 10 |
| `secondary` | `/v1/secondary/gpt-5.4-mini/` | `gpt-5.4-mini` | 2026-03-17 | GlobalStandard | 10 |

Auto-upgrade is off (`NoAutoUpgrade`), so a model only changes when you change its version here.

**In Envoy: static routes in [`envoy/envoy.azure.yaml`](../envoy/envoy.azure.yaml)**, a route and a cluster per model, grouped by provider. `main.bicep` only fills in the Foundry host names (`__HOST_<PROVIDER>_<MODEL>__`). For `/v1/secondary/gpt-5.4-mini/`:

| | |
|---|---|
| Route | matches the path prefix `/v1/secondary/gpt-5.4-mini/`; nothing is read from the body |
| Model for llm-access | `secondary/gpt-5.4-mini`, set by the route (ext_authz `context_extensions`). The access check, `model_limits`, the rate limits and the access logs use this name, so the same model at two providers has separate limits. |
| Cluster | `secondary/gpt-5.4-mini`: Foundry resource `ais-<env>-secondary-gpt-5-4-mini-<suffix>`, over TLS |
| Path | `/v1/secondary/gpt-5.4-mini/...` → `/openai/v1/...` (Foundry's OpenAI v1 API) |
| API key | Key Vault secret `llm-key-secondary-gpt-5-4-mini` → Container Apps secret → environment variable `LLM_KEY_SECONDARY_GPT_5_4_MINI` → `api-key` header (overwrites a client's) |
| Rate limits | per bucket, model and month. Set once on the virtual host for all model routes. |

The `model` in the request body goes to Foundry unchanged and must be the deployment name (`gpt-5.4-mini`). Each Foundry resource has only that one deployment, so a different `model` in the body gets an error from Foundry and can't reach another model.

**Any other path under `/v1/`** (unknown provider or model, or the old `/v1/chat/completions`) gets `404` with an OpenAI-style error (`"code": "model_not_found"`), without a call to llm-access or the rate limit server.

**Extending:**
- **A model:** add it to the provider's `models` in `main.bicepparam`. Add its route and cluster to `envoy/envoy.azure.yaml`: copy another model's and change the names, the API key variable and the host placeholder. Run `deploy.sh`. That creates its Foundry resource and key. Then give it limits in `model_limits` as `<provider>/<model>` (see *After deploying*).
- **A provider:** add an entry to `llmProviders`, and its routes and clusters to `envoy/envoy.azure.yaml`. The routes and clusters decide how Envoy calls the provider: path, authentication header, TLS. A provider that isn't Foundry also needs the resources that put its keys in Key Vault, next to the `foundry` module.
- **Keep the two in step:** a model in `llmProviders` without a route can't be called. A route without a model in `llmProviders` keeps its `__HOST_…__` placeholder, and its calls fail.
- **Availability:** check that the model and SKU are available in your region and that the subscription has quota: `az cognitiveservices model list -l <region>` and `az cognitiveservices usage list -l <region>`. `foundryLocation` can put Foundry in another region than the rest.

**Rotating a key:** regenerate key 1 of the model's Foundry resource (`az cognitiveservices account keys regenerate -g <rg> -n <foundry name> --key-name key1`) and run `deploy.sh`, which writes the new key to Key Vault. Container Apps picks up the new Key Vault version within 30 minutes and then restarts the Envoy revision, because the key is in an environment variable. To make that immediate: `az containerapp revision restart -g <rg> -n <envoyAppName> --revision <active revision>`. Calls to that model fail with `401` from Foundry until the restart.

## Deploy

Prerequisites:
- **Azure CLI:** signed in to the subscription (`az login`).
- **Bicep:** 0.38 or later (`az bicep upgrade`).
- **Docker:** builds the images.
- **Azure permissions:** Owner, or Contributor + User Access Administrator, on the resource group, because the deployment creates role assignments.
- **Entra permissions:** to create app registrations (for example Application Developer). Not needed if you pass `ENTRA_API_APP_ID` and either `ENTRA_PORTAL_APP_ID` or `DEPLOY_PORTAL=false`.

```sh
export LLMGW_ENV=dev                                  # in resource names
infra/deploy.sh rg-llmgw-dev westeurope
```

[`deploy.sh`](deploy.sh) runs four steps:
1. **Infrastructure:** deploys everything except the apps and the job (`DEPLOY_APPS=false`).
2. **Images:** builds `llm-envoy`, `llm-access`, `db-init` and, unless `DEPLOY_PORTAL=false`, `llm-portal`, and pushes them to the registry with tag `IMAGE_TAG` (default: the git commit). Imports the OpenTelemetry Collector image, unless `OTLP_ACCESS_LOGS=false`.
3. **Apps and job:** deploys again with the container apps, the db-init job and their role assignments. On the first run, the apps are bootstrapped first (see *Identity*). After that, the script waits two minutes for the role assignments to take effect.
4. **Init job:** starts db-init and waits for it.

Run it again for every change: all steps are safe to repeat. The parameters are in [`main.bicepparam`](main.bicepparam). Values that differ per environment, and secrets, are read from environment variables there. For the portal:

| Variable | Default | |
|---|---|---|
| `DEPLOY_PORTAL` | `true` | `false` leaves out the portal: its app registration, container app, image and client application. |
| `ENTRA_PORTAL_APP_ID` | empty | Application (client) ID of an existing single-page app registration for the portal, instead of creating one. Give it the redirect URIs from *Identity*. |

## After deploying

**1. Register the models and a client application.** db-init already registers every model in `llmProviders` (enabled, no global limit), and with `deployTestClients` the two test client applications (*4. Test client applications*). Any other client application, and its limits, you register yourself. The easiest way is the admin API (see the main README, *Admin API*): assign yourself the `Gateway.Admin` role in the gateway's enterprise application, get a token for `<entraApiScope>` from a client an administrator consented to `Gateway.Access` (for example the Azure CLI, `04b07795-8ddb-461a-bbee-02f9e1bf7b46`: consent once with `az ad app permission grant --id 04b07795-8ddb-461a-bbee-02f9e1bf7b46 --api <entraApiAppId> --scope Gateway.Access`, then `token=$(az account get-access-token --scope <entraApiScope> --query accessToken -o tsv)`), and call `https://<gateway>/v1/admin/...`. The model ids are `<provider>/<model>`, and a client application's `id` is its Entra application (client) ID:

```sh
admin() { curl -s -X "$1" "https://<gateway>/v1/admin/$2" -H "Authorization: Bearer $token" -H 'content-type: application/json' ${3:+-d "$3"}; }
for m in primary/gpt-5.4 primary/gpt-5.4-mini primary/gpt-5.4-nano secondary/gpt-5.4-mini; do
  admin PUT "models/$m" '{"monthly_token_limit": 50000000}'      # global limit, optional
done
admin PUT 'clients/<client app id>' '{"name": "Chat application", "self_service_group": "<Entra group object ID>"}'
admin PUT 'clients/<client app id>/limits/primary/gpt-5.4' '{"bucket_tokens": 2000000, "client_tokens": 20000000}'
admin PUT 'clients/<client app id>/limits/*' '{"bucket_tokens": 5000000}'
```

Or with SQL:

```sql
insert into models (id) values
  ('primary/gpt-5.4'), ('primary/gpt-5.4-mini'), ('primary/gpt-5.4-nano'), ('secondary/gpt-5.4-mini');
insert into client_applications (id, name, self_service_group) values ('<client app id>', 'Chat application', '<Entra group object ID>');
insert into model_limits (client_app_id, model, bucket_tokens, client_tokens) values
  ('<client app id>', 'primary/gpt-5.4',        2000000, 20000000),
  ('<client app id>', 'primary/gpt-5.4-mini',   5000000, null),
  ('<client app id>', 'secondary/gpt-5.4-mini', 5000000, null);
```

PostgreSQL accepts Entra sign-ins only. To run SQL:
- **Who can sign in:** add yourself or an operator group to `postgresEntraAdmins` in `main.bicepparam`. Entra administrators can change the tables (db-init grants them access).
- **Network:** the firewall only allows Azure services. Add a firewall rule for your IP (`az postgres flexible-server firewall-rule create`), or connect from inside Azure such as Cloud Shell.
- **Connect** with an Entra token as the password:

```sh
export PGPASSWORD=$(az account get-access-token --resource-type oss-rdbms --query accessToken -o tsv)
psql "host=<postgresFqdn> dbname=access user=<your UPN or group name> sslmode=require"
```

**2. Get a token and call the gateway.** For example, an application with the client credentials flow (see *Applications* under *Identity*: no application permission is involved, `client_applications` decides). `deploy.sh` prints the token endpoint and the scope:

```sh
token=$(curl -s <entraTokenEndpoint> -d grant_type=client_credentials \
  -d client_id=<client app id> -d client_secret=<secret> -d scope=<entraApiScope> | jq -r .access_token)
curl https://<gateway>/v1/primary/gpt-5.4/chat/completions -H "Authorization: Bearer $token" \
  -H 'content-type: application/json' -d '{"model":"gpt-5.4","stream":true,"messages":[...]}'
```

For a user, the client app requests the delegated scope `<application ID URI>/Gateway.Access` (output `entraApiUserScope`); an administrator must have granted consent for it on the client's app registration, or the user gets *Need admin approval*.

**3. The portal.** `deploy.sh` prints its URL (output `portalUrl`) and its application ID (`entraPortalAppId`). Before it is useful:
- **Administrators and users:** assign `Gateway.Admin` to administrators (users or groups) in the **gateway's** enterprise application, not the portal's. Users who manage their own API keys need to be in the self-service group of a client application (**Client applications → Edit**). A user with neither sees *Nothing to manage yet*.
- **Limits:** db-init registers the portal's application ID as a client application *Gateway portal*, without a self-service group and with **no limits**. Users pick the client application a key is for, from those whose self-service group they are in. Give the portal a group and limits only if users should create keys for the portal itself: those keys count against their bucket in the portal's client application. An administrator sets them in the portal itself (**Client applications → Gateway portal**) or with the admin API (`clients/<entraPortalAppId>`). db-init doesn't change the client application once it exists, so a rename or a group stays.
- **Consent:** an administrator grants consent on the portal's app registration (**API permissions → Grant admin consent for <tenant>**): `Gateway.Access`, `openid` and `profile`. Users can't sign in to the portal before that.

The portal's settings are described in [`portal/README.md`](../portal/README.md).

**4. Test client applications.** With `deployTestClients` (`DEPLOY_TEST_CLIENTS`, on by default in `main.bicepparam`; turn it off for production), [`modules/entra-test-clients.bicep`](modules/entra-test-clients.bicep) creates two app registrations and a group, and grants tenant-wide **admin consent** for `Gateway.Access` (and the OpenID Connect scopes they sign in with) itself. The deploying user therefore needs a role that may grant tenant-wide consent, such as **Cloud Application Administrator**, and must be allowed to create security groups. db-init registers both as client applications, with limits for `testClientModels`, once; later changes in the portal or the admin API are kept.

| | Agentic development | Open WebUI chatbot |
|---|---|---|
| App registration | *LLM gateway test: agentic development (<env>)*, a public client: the device code flow, or the authorization code flow with PKCE on `http://localhost` (any port) | *LLM gateway test: Open WebUI (<env>)*, a web app with the redirect URI `<openWebUiUrl>/oauth/oidc/callback` (`OPEN_WEBUI_URL`, default `http://localhost:3000`) |
| Client application | *Agentic development (test)* | *Open WebUI (test)* |
| Models | `primary/gpt-5.4` and `primary/gpt-5.4-mini`: 2,000,000 tokens a month per developer, 20,000,000 together | `primary/gpt-5.4-mini`: 200,000 tokens a month per user, 5,000,000 together |
| Self-service group | **agentic-developers (<env>)**: its members, also through nested groups, create their own API keys for it in the portal | none |

- **agentic-developers:** a security group owned by the deploying user. Add members in Entra ID, or with `AGENTIC_DEVELOPER_IDS` (object IDs of users or groups, comma-separated). Members need a new token (sign out and in) before the portal offers the client application.
- **Agentic development:** developers either create an API key for it in the portal (**My API keys**) and give that to their tool, or sign in with the device code flow: `curl <login endpoint>/<tenant>/oauth2/v2.0/devicecode -d client_id=<testAgenticAppId> -d scope="<entraApiUserScope> offline_access"`.
- **Open WebUI:** create its client secret (Bicep can't): `az ad app credential reset --id <testOpenWebUiAppId> --display-name open-webui --years 1`. Configure Open WebUI's OpenID Connect sign-in with that client ID and secret and the issuer `https://login.microsoftonline.com/<tenant>/v2.0`. For model calls it needs a token of its own client application: an API key of the client application itself (admin API, without `oid`; all its users share one budget), or each user's access token for `Gateway.Access`, so that every user has their own budget.
- `deploy.sh` prints both application IDs and the group's object ID (outputs `testAgenticAppId`, `testOpenWebUiAppId`, `agenticDevelopersGroupId`).

## The db-init job

[`db-init/`](../db-init/) is an image (`postgres:17-alpine` + `curl` + `jq`) that gets an Entra token for the job's system-assigned identity and runs [`db-init/init.d/*.sh`](../db-init/init.d/) in name order:

| Script | |
|---|---|
| `10-database.sh` | Creates the `access` database, owned by the job identity. |
| `20-app-role.sh` | Creates the Entra role for llm-access's identity (`pgaadauth_create_principal_with_oid`). |
| `30-migrations.sh` | Applies `llm-access/migrations/*.sql` in order, each once and in its own transaction, recorded in `db_init_migrations`. |
| `40-grants.sh` | Read/write on the tables for llm-access and the Entra administrators, also for later tables. |
| `50-portal-client.sh` | Registers the portal's application ID (`PORTAL_CLIENT_ID`) as a client application, without a self-service group, if it doesn't exist yet. Skipped without the portal. |
| `60-seed.sh` | Registers the models in `llmProviders` (`SEED_MODELS`) and the test client applications with their limits (`SEED_CLIENTS`), each only if it doesn't exist yet. A deleted model comes back on the next run: disable it instead, or remove it from `llmProviders`. |

The job has a manual trigger. `deploy.sh` starts it after every deployment, and every script is safe to run again. To run it by hand:

```sh
az containerapp job start -g <rg> -n <dbInitJobName>
```

- **Schema changes:** add a new file in `llm-access/migrations/` (`002_….sql`). Don't change one that has already been applied, because it won't run again.
- **Other init work:** add a script to `init.d/`.

## Access logs

Envoy writes one record per request, with the attributes listed in the main README under *Access logs*. Where it goes depends on `otlpAccessLogs` (`OTLP_ACCESS_LOGS`):
- **Default (true): OTLP through a data collection rule.** The OpenTelemetry Collector runs as a sidecar with `otel-collector/azure.yaml`. Envoy sends OTLP/HTTP to it on `127.0.0.1:4318`, and the collector sends it to the data collection endpoint `dce-llmgw-<env>`. The rule `dcr-llmgw-<env>-otlp` writes the records to the Log Analytics workspace, with every attribute as its own field. The collector signs in with Envoy's system-assigned identity, which has `Monitoring Metrics Publisher` on the rule; no keys. Bicep builds the collector's URL from the endpoint's logs ingestion host and the rule's immutable ID (`https://<dce host>/datacollectionRules/<immutable id>/streams/Microsoft-OTLP-Logs/otlp/v1/logs`). The rule is a logs-only version of Microsoft's [OTLP DCE/DCR template](https://github.com/microsoft/AzureMonitorCommunity/blob/master/Azure%20Services/Azure%20Monitor/OpenTelemetry/OTLP_DCE_DCR_ARM_Template.txt), without Application Insights and the Azure Monitor workspace.
- **`OTLP_ACCESS_LOGS=false`: stdout.** No collector runs. Envoy writes each record as one JSON line to stdout, and Container Apps sends it to the environment's Log Analytics workspace, table `ContainerAppConsoleLogs_CL`. Query it with:

  ```kusto
  ContainerAppConsoleLogs_CL
  | where ContainerAppName_s == "ca-llmgw-<env>-envoy" and ContainerName_s == "envoy"
  | extend r = parse_json(Log_s)
  | where r.log_name == "llm_gateway_requests"
  | project TimeGenerated, app = r["client.app_id"], model = r["gen_ai.request.model"],
            status = toint(r["http.response.status_code"]), tokens = toint(r["gen_ai.usage.total_tokens"])
  ```

  Container Apps sends these with the workspace's shared key. The workspace has local authentication turned off (the AVM module's default, `disableLocalAuth: true`), so it refuses them, without an error: turn it on (`features: { disableLocalAuth: false }`), or send the environment's logs with a diagnostic setting (`destination: 'azure-monitor'`).

Bicep picks the logger by setting the sampling of the two loggers in `envoy.azure.yaml` to 100 and 0 percent (`__STDOUT_ACCESS_LOG_PERCENT__`, `__OTLP_ACCESS_LOG_PERCENT__`).

## How the configuration gets to the containers

- **Envoy:** `envoy/envoy.azure.yaml` is a copy of `envoy.yaml` for Azure, plus the provider routes and clusters. Bicep fills in its `__PLACEHOLDERS__` and mounts it as a Container Apps secret volume at `/etc/envoy-azure/envoy.yaml`. **Keep it in step with `envoy.yaml`.**
- **Collector** (only with `otlpAccessLogs`): its configuration is mounted the same way at `/etc/otelcol/`.
- **Redeploys:** a change to either configuration starts a new revision (`CONFIG_HASH`).
- **llm-access:** configured with `ACCESS_*` environment variables, as in `.env.example`.

## Validation

Not yet deployed to Azure. Checked locally:
- **Bicep:** `bicep build` (0.50.24) of `main.bicep` without warnings, and `bicep build-params` of `main.bicepparam`.
- **Envoy:** `envoy --mode validate` on `envoy.azure.yaml` with the host names filled in. The same rendering, with local addresses and test models, ran in the local stack against a fake Foundry with TLS for four models on two providers:
  - **Routing:** each path reached its own host on `/openai/v1/...` with its own `api-key`, a client's `api-key` header was overwritten, and the body's `model` was unchanged.
  - **Separate limits:** a used-up limit on `secondary/gpt-4o-mini` gave `429`, while `primary/gpt-4o-mini` went on.
  - **Authentication:** API keys and OAuth2 worked on the model paths. A missing or invalid token got `401`.
  - **Unknown paths:** got the JSON `404` without calls to llm-access or the rate limit server.
  - **Access logs:** showed the path the client called and the model `secondary/gpt-4o-mini`.
- **Collector:** `otelcol-contrib validate` on `azure.yaml`.
- **Access log switch:** `envoy --mode validate` on both renderings (stdout on, OTLP off and the reverse). The stdout rendering wrote one JSON line per request in a local run, with numbers as numbers and empty values left out.
- **db-init:** run twice against PostgreSQL 17, with a stub for Azure's `pgaadauth_create_principal_with_oid`. `50-portal-client.sh`: inserts the portal once, keeps an administrator's changes on a rerun, and skips without `PORTAL_CLIENT_ID`.
- **Portal:** the image, started with the settings Bicep gives it, serves the Entra configuration and a CSP that allows only `login.microsoftonline.com`. Sign-in, the API proxy and the browser security were tested in the local stack against the fake IdP (see `portal/README.md`), not against Entra. Whether Entra accepts the pre-authorization in the same deployment that creates the `Gateway.Access` scope is untested.
- **llm-access:** `go test` (including the model set by the route), and `e2e.sh` (130 checks) on the local stack.
- **Not checked:** model availability and quota in your region. Foundry's model catalogue changes often.

## Known limits

- **Redis high availability** (`redisHighAvailability`, default on) keeps a replica, so a restart or patch doesn't lose the counters. Turned off (cheaper, for dev), the counters can be lost, which resets the month's budgets.
- **Container Apps ingress ends a request after 240 seconds,** so longer streams are cut off. Such a stream is not charged tokens (see *Known behaviour* in the main README).
- **Key Vault purge protection** (default on) keeps a deleted vault's name for 90 days. Set `keyVaultPurgeProtection=false` for short-lived environments.
- **Model capacity is small:** 10K tokens per minute per deployment. Foundry answers `429` above that, separately from the gateway's own limits. Raise `capacity` within your quota.
- **The gpt-5.4 models retire in September 2027** (Microsoft's announced date). Plan the switch to a newer version in `llmProviders` and `envoy.azure.yaml`.
- **API keys are long-lived secrets.** Anyone with a key can call that model directly from the internet. Rotate them regularly (see *LLM backend*).
- **Paths differ from OpenAI's:** clients set the base URL per model (`https://<gateway>/v1/<provider>/<model>`). The local setup (`envoy.yaml`) keeps `/v1/...` with the model from the body.
- **Requests without a body** (for example `GET /v1/primary/gpt-5.4/models`) pass the gateway, because the route names the model, and go to that model's Foundry resource as they are. They need a budget for the model but use none of it.
- **The PostgreSQL defaults are small:** Burstable `Standard_B1ms`, no high availability. Change `postgresSkuName`, `postgresTier` and the module's `highAvailability` for production.
