// Client for the gateway's management API: /v1/me and /v1/admin/...
// nginx serves the portal and proxies these paths to Envoy on the same origin, so
// there is no CORS, and no cookie is ever sent: the access token goes in the
// Authorization header. Envoy and llm-access enforce every permission; the portal
// only hides what the caller can't use.

export interface Me {
  subject: string
  client_app: string
  /** "admin", or none. */
  roles: string[]
  /** The caller may manage their own API keys in the portal's client application. */
  self_service: boolean
  /** The client applications in which the caller may manage their own API keys: those whose self-service group they are in. */
  self_service_clients: ClientRef[]
  /** The access token has too many groups to list them (over 200), so no self-service group counts. */
  groups_overage: boolean
}

export interface ClientRef {
  id: string
  name: string
}

export interface Model {
  id: string
  description: string
  enabled: boolean
  monthly_token_limit: number | null
  created_at: string
  updated_at: string
}

export interface ClientApp {
  id: string
  name: string
  /** Members of this group (an Entra group object ID) may manage their own API keys; null: no self-service. */
  self_service_group: string | null
  created_at: string
}

/** Monthly token budgets of a client application for one model, or for "*". */
export interface ModelLimits {
  model: string
  /** Per bucket: each user's, and the application's own keys. */
  bucket_tokens?: number
  /** All buckets of the application together. */
  client_tokens?: number
}

export interface APIKey {
  id: string
  name: string
  prefix: string
  client_app_id: string
  subject?: string
  created_by: string
  created_at: string
  expires_at?: string
  revoked_at?: string
  last_used_at?: string
}

/** A key as created: the key itself is in this response only. */
export interface CreatedKey extends APIKey {
  key: string
}

export interface NewKey {
  name: string
  /** 0: no expiry. */
  expires_in_days: number
}

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message)
  }
}

/** One path segment. */
const seg = encodeURIComponent

/** A model id, which may contain slashes (<provider>/<model>): each part encoded. */
export function modelPath(id: string): string {
  return id.split('/').map(seg).join('/')
}

export type TokenSource = () => Promise<string>

export function createApi(token: TokenSource) {
  async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const headers: Record<string, string> = { Accept: 'application/json', Authorization: `Bearer ${await token()}` }
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    const res = await fetch(path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      mode: 'same-origin',
      credentials: 'omit',
      cache: 'no-store',
      redirect: 'error',
      referrerPolicy: 'no-referrer',
    })
    const json = (res.headers.get('content-type') ?? '').includes('application/json')
    const data: unknown = res.status === 204 || !json ? undefined : await res.json()
    if (!res.ok) {
      const msg = (data as { error?: { message?: string } } | undefined)?.error?.message
      throw new ApiError(res.status, msg ?? `${res.status} ${res.statusText}`)
    }
    return data as T
  }
  const list = async <T>(path: string) => (await request<{ data: T[] }>('GET', path)).data
  const keysPath = (client: string) => `/v1/admin/clients/${seg(client)}/api-keys`

  return {
    me: () => request<Me>('GET', '/v1/me'),

    // The caller's own keys in a client application whose self-service group they are in (one of
    // me.self_service_clients). A user may only use these; the subject also keeps an
    // administrator to their own keys.
    myKeys: (me: Me, client: string) => list<APIKey>(`${keysPath(client)}?subject=${encodeURIComponent(me.subject)}`),
    createMyKey: (me: Me, client: string, k: NewKey) => request<CreatedKey>('POST', keysPath(client), { ...k, subject: me.subject }),
    revokeMyKey: (client: string, id: string) => request<void>('DELETE', `${keysPath(client)}/${seg(id)}`),

    // Admin: models.
    models: () => list<Model>('/v1/admin/models'),
    putModel: (id: string, m: { description: string; enabled: boolean; monthly_token_limit: number | null }) =>
      request<Model>('PUT', `/v1/admin/models/${modelPath(id)}`, m),
    deleteModel: (id: string) => request<void>('DELETE', `/v1/admin/models/${modelPath(id)}`),

    // Admin: client applications and their limits.
    clients: () => list<ClientApp>('/v1/admin/clients'),
    client: (id: string) => request<ClientApp & { limits: ModelLimits[] }>('GET', `/v1/admin/clients/${seg(id)}`),
    putClient: (id: string, c: { name: string; self_service_group: string | null }) =>
      request<ClientApp>('PUT', `/v1/admin/clients/${seg(id)}`, c),
    deleteClient: (id: string) => request<void>('DELETE', `/v1/admin/clients/${seg(id)}`),
    putLimits: (client: string, model: string, l: Omit<ModelLimits, 'model'>) =>
      request<ModelLimits>('PUT', `/v1/admin/clients/${seg(client)}/limits/${modelPath(model)}`, l),
    deleteLimits: (client: string, model: string) =>
      request<void>('DELETE', `/v1/admin/clients/${seg(client)}/limits/${modelPath(model)}`),

    // Admin: API keys of a client application's users and of the application itself.
    clientKeys: (client: string, f: { subject?: string; clientOnly?: boolean } = {}) => {
      const q = new URLSearchParams()
      if (f.subject) q.set('subject', f.subject)
      if (f.clientOnly) q.set('type', 'client')
      const qs = q.size ? `?${q}` : ''
      return list<APIKey>(`${keysPath(client)}${qs}`)
    },
    createClientKey: (client: string, k: NewKey & { subject?: string }) => request<CreatedKey>('POST', keysPath(client), k),
    revokeClientKey: (client: string, id: string) => request<void>('DELETE', `${keysPath(client)}/${seg(id)}`),
  }
}

export type Api = ReturnType<typeof createApi>
