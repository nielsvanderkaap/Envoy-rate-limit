// Runtime configuration, served by nginx as /config.json from the container's
// PORTAL_OIDC_* environment variables, so one image works in every environment.
export interface PortalConfig {
  /** OpenID Connect issuer URL; its /.well-known/openid-configuration is fetched. */
  authority: string
  /** The portal's client ID at the identity provider (a public client: no secret). */
  client_id: string
  /** Scopes: openid, offline_access (refresh tokens) and the gateway API's scope. */
  scope: string
}

export async function loadConfig(): Promise<PortalConfig> {
  const res = await fetch('/config.json', { cache: 'no-store', credentials: 'omit', redirect: 'error' })
  if (!res.ok) throw new Error(`could not load /config.json (${res.status})`)
  const c = (await res.json()) as Partial<PortalConfig>
  for (const k of ['authority', 'client_id', 'scope'] as const) {
    if (typeof c[k] !== 'string' || c[k] === '') throw new Error(`/config.json: ${k} is missing`)
  }
  const authority = new URL(c.authority!)
  const local = authority.hostname === 'localhost' || authority.hostname === '127.0.0.1'
  if (authority.protocol !== 'https:' && !local) throw new Error('/config.json: authority must use https')
  return c as PortalConfig
}
