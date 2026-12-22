// Client for the gateway's management API: /v1/me, /v1/api-keys and /v1/admin/...
// nginx serves the portal and proxies these paths to Envoy on the same origin, so
// there is no CORS, and no cookie is ever sent: the access token goes in the
// Authorization header. Envoy and llm-access enforce every permission; the portal
// only hides what the caller can't use.

export interface Me {
  subject: string
  client_app: string
  /** "admin" and/or "user". */
  roles: string[]
  /** The portal's client application lets its users manage their own API keys. */
  self_service: boolean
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
  self_service: boolean
  created_at: string
}

export interface Amounts {
  requests?: number
  tokens?: number
}

export interface ModelLimits {
  model: string
  bucket?: Amounts
  client?: Amounts
}

export interface APIKey {
  id: string
  name: string
  prefix: string
  client_app_id: string
  bucket_id: string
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

  return {
    me: () => request<Me>('GET', '/v1/me'),

    // Self-service: the caller's own keys.
    myKeys: () => list<APIKey>('/v1/api-keys'),
    createMyKey: (k: NewKey) => request<CreatedKey>('POST', '/v1/api-keys', k),
    revokeMyKey: (id: string) => request<void>('DELETE', `/v1/api-keys/${seg(id)}`),

    // Admin: models.
    models: () => list<Model>('/v1/admin/models'),
    putModel: (id: string, m: { description: string; enabled: boolean; monthly_token_limit: number | null }) =>
      request<Model>('PUT', `/v1/admin/models/${modelPath(id)}`, m),
    deleteModel: (id: string) => request<void>('DELETE', `/v1/admin/models/${modelPath(id)}`),

    // Admin: client applications and their limits.
    clients: () => list<ClientApp>('/v1/admin/clients'),
    client: (id: string) => request<ClientApp & { limits: ModelLimits[] }>('GET', `/v1/admin/clients/${seg(id)}`),
    putClient: (id: string, c: { name: string; self_service: boolean }) =>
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
      return list<APIKey>(`/v1/admin/clients/${seg(client)}/api-keys${qs}`)
    },
    createClientKey: (client: string, k: NewKey & { subject?: string }) =>
      request<CreatedKey>('POST', `/v1/admin/clients/${seg(client)}/api-keys`, k),
    revokeClientKey: (client: string, id: string) =>
      request<void>('DELETE', `/v1/admin/clients/${seg(client)}/api-keys/${seg(id)}`),
  }
}

export type Api = ReturnType<typeof createApi>
