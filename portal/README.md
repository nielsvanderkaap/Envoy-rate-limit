# Portal

A single-page app (React, TypeScript, Vite) for the gateway's management API, served by nginx in one container. Users sign in with OpenID Connect.

| Who | Needs | Can |
|---|---|---|
| User | Membership of a client application's self-service group (the token's `groups` claim; nested groups count on Entra ID) | Create, list and revoke their **own** API keys in those client applications (`/v1/admin/clients/<client>/api-keys`, where the admin API lets users manage their own keys). |
| Administrator | The `Gateway.Admin` role | Manage models, client applications and their limits, and every user's and client application's API keys (`/v1/admin/...`). |

Someone with both sees both. The portal only hides what a user can't use: Envoy and llm-access check every request, as they do for any other client.

```
browser ──► nginx (portal container, :8080)
             /                  index.html, /assets/*   the app
             /config.json       runtime settings from PORTAL_* variables
             /v1/me             ┐
                                ├─► Envoy ─► llm-access     same origin: no CORS
             /v1/admin/         ┘
             any other /v1/     404: the LLM API isn't reachable through the portal
browser ──► identity provider: sign-in (redirect), discovery and token endpoint (fetch)
```

## Which API keys a user manages

When users create a key, they pick the client application it is for: any registered client application whose self-service group they are in (the `self_service_clients` of `GET /v1/me`). The key belongs to **their bucket in that client application** and counts against the limits configured for it, the same bucket as their own sign-ins to it: `oid` (their Entra object ID) identifies the user in every client application. **My API keys** lists their keys in all of those client applications.

To let users create keys for a client application:

1. Set its self-service group to the group of users who may (in the portal: **Client applications → Edit**, or `self_service_group` in `PUT /v1/admin/clients/<id>`). On Entra ID that is the group's **object ID**; members of nested groups count too. Users need a new token (sign out and in) after a membership change.
2. Give it limits for the models its users' keys may call, for example `*` with a token budget per bucket.

The portal's own client ID (`client_id` locally, `azp` on Entra ID) only needs to be registered with a self-service group if users should also be able to pick the portal itself.

Administrators can still create keys in any client application, for a user (by object ID, `oid`) or for the application itself.

## Sign-in and browser security

| Measure | How |
|---|---|
| **OpenID Connect, authorization code flow with PKCE (S256)** | [`oidc-client-ts`](https://github.com/authts/oidc-client-ts). The portal is a public client: no secret in the browser. |
| **Tokens in memory only** | Never in `localStorage`, `sessionStorage` or cookies, so nothing is left behind when the tab closes and there is no stored token for injected script or a browser extension to read. A reload signs in again: a redirect without a prompt while the identity provider's session lasts. `sessionStorage` holds only the PKCE verifier and state during the redirect. |
| **No refresh tokens, no iframes** | The portal doesn't request `offline_access`, so it gets no refresh tokens, and it has no silent-renew or session-check iframe: the CSP forbids frames, and third-party cookies are going away. When the access token expires (60 to 90 minutes on Entra ID), the portal says so and the user signs in again: a redirect without a prompt while the identity provider's session lasts. |
| **Safe return path** | After sign-in, only a path on the portal itself is accepted as the place to return to. The authorization code is removed from the address bar at once. |
| **Same-origin API** | nginx proxies only the management paths to Envoy, so the browser needs no CORS. Requests carry the token in `Authorization`, with `credentials: 'omit'`; nginx strips any `Cookie` header and `Set-Cookie` response. No cookies means no CSRF. |
| **Content Security Policy** | `default-src 'none'`; scripts, styles, images and fonts only from the portal itself, without `'unsafe-inline'` or `eval`; `connect-src` only the portal and the identity provider's origin; no frames either way (`frame-src`, `frame-ancestors 'none'`); `object-src 'none'`, `base-uri 'none'`, `form-action 'self'`. |
| **Trusted Types** | `require-trusted-types-for 'script'; trusted-types 'none'`: DOM XSS sinks such as `innerHTML` refuse strings. React renders text, never HTML. |
| **Subresource Integrity** | The build adds `integrity="sha384-…"` to the script and stylesheet tags. Build assets are files only (no `data:` URIs, no inline module preload). |
| **Other headers** | `Strict-Transport-Security` (2 years), `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer` (the code in `/callback?code=…` never leaks), `Cross-Origin-Opener-Policy: same-origin`, `Cross-Origin-Embedder-Policy: require-corp`, `Cross-Origin-Resource-Policy: same-origin`, `Origin-Agent-Cluster`, and a `Permissions-Policy` that turns off camera, microphone, geolocation, payment and other features. On every response, including errors and proxied API responses. |
| **Caching** | `index.html` is revalidated on every load; `/assets/*` (content-hashed names) cached for a year; `/config.json` and the API `no-store`. |
| **API keys shown once** | A new key is shown in a dialog once, with a copy button, and dropped from memory when the dialog closes. Lists show only the prefix. |
| **Container** | `nginxinc/nginx-unprivileged`: runs as uid 101 on port 8080. In compose it runs with a read-only file system (tmpfs for `/tmp` and the rendered config), all capabilities dropped and `no-new-privileges`. `server_tokens off`; only `GET` on the app; bodies up to 8 KiB. |
| **Fails closed** | A missing or invalid setting, or a config that wasn't rendered or doesn't pass `nginx -t`, stops the container instead of serving a half-configured portal. |

## Settings

Environment variables of the container, checked at startup by [`nginx/16-portal-config.envsh`](nginx/16-portal-config.envsh):

| Variable | Example | |
|---|---|---|
| `PORTAL_OIDC_AUTHORITY` | `https://login.microsoftonline.com/<tenant>/v2.0` | OpenID Connect issuer URL, as the browser reaches it. `https`; `http` only for `localhost`. Its origin goes into the CSP's `connect-src`. |
| `PORTAL_OIDC_CLIENT_ID` | `<portal app id>` | The portal's client ID at the identity provider. |
| `PORTAL_OIDC_SCOPE` | `openid profile <gateway app id>/Gateway.Access` | the last scope is the gateway API's, so the access token's audience is the gateway. The portal doesn't use refresh tokens: leave `offline_access` out. |
| `PORTAL_API_UPSTREAM` | `https://<envoy fqdn>` | The gateway (Envoy): `http(s)://host[:port]`, no path. An `https` upstream's certificate is verified. |
| `PORTAL_CSP_CONNECT_EXTRA` | `https://login.example.com` | Optional: more origins, space-separated, if the identity provider's token endpoint is on another origin than the issuer. |

Values may not contain quotes, backslashes, `$` or braces: they go into nginx strings and JSON.

The portal's redirect URIs at the identity provider are `<portal URL>/callback` (sign-in) and `<portal URL>/signed-out` (after sign-out).

## Run locally

`docker compose -p llmgw up -d --build` (from the repository root) starts the portal on <http://localhost:3000>. It signs in at the fake IdP as client `gateway-portal`, which the seed registers with the self-service group `portal-key-users` and a token budget (`chat-app` has `chat-app-key-users`). On the fake IdP's form, type any user and their groups (comma-separated) and tick `Gateway.Admin` for an administrator; it remembers you until you sign out.

For development with hot reload, against the same stack:

```sh
cd portal
npm ci
npm run dev        # http://localhost:5173, proxies /v1/me and /v1/admin/ to Envoy
```

`npm run build` type-checks and builds to `dist/`. The dev server has no CSP (Vite injects inline scripts); test the headers in the container.

## Deploy to Azure

[`infra/deploy.sh`](../infra/deploy.sh) deploys the portal with the rest of the gateway (turn it off with `DEPLOY_PORTAL=false`). The Bicep creates the portal's single-page app registration with the API permissions `Gateway.Access`, `openid` and `profile`, runs this image as a container app with the settings above, and db-init registers the portal as a client application (without a self-service group). You still grant admin consent on the portal's app registration (`Gateway.Access` is admin-consent only, and nothing is pre-authorized), assign `Gateway.Admin`, and set the client applications' self-service groups and limits: see *After deploying* in [`infra/README.md`](../infra/README.md).

Elsewhere, by hand:

1. **App registration for the portal** in the gateway's tenant: platform **Single-page application**, redirect URIs `https://<portal>/callback` and `https://<portal>/signed-out`. Under **API permissions**, add the gateway's delegated scope `Gateway.Access` (and `openid`, `profile`) and grant admin consent: users can't consent to `Gateway.Access` themselves.
2. **Role and groups:** assign `Gateway.Admin` to administrators in the **gateway's** enterprise application (not the portal's), and add the groups claim (security groups, group ID) to the **gateway's** app registration: both belong in the access token for the gateway.
3. **Container app** from this image, with external ingress on port 8080 and the settings above (`PORTAL_API_UPSTREAM` is the Envoy app's URL). It needs no identity, secrets or registry access beyond pulling its image.
4. **Set a self-service group** on the client applications users should create keys for, and give them limits (see *Which API keys a user manages*). An administrator can do that in the portal itself: the admin pages don't need the portal to be registered.

## Files

- `src/auth.tsx`: sign-in, token handling and the session (`useSession`).
- `src/api.ts`: the management API client.
- `src/pages/`: My API keys, Models, Client applications, a client application's limits and keys.
- `src/components/`: dialogs, key table, create/reveal/revoke key.
- `nginx/portal.conf.template`: the server: app, `/config.json`, API proxy. `nginx/security-headers.conf.template`: CSP and the other headers. `nginx/api-proxy.conf`: proxy settings.
- `nginx/16-portal-config.envsh`, `nginx/25-portal-verify.sh`: startup checks.
- `vite.config.ts`: build settings, Subresource Integrity, the dev server's proxy and config.
