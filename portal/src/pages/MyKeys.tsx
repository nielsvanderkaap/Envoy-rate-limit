import { useState } from 'react'
import type { APIKey, CreatedKey } from '../api'
import { errorText, useSession } from '../auth'
import { CreateKeyDialog, KeyRevealDialog, KeyTable, RevokeKeyDialog } from '../components/keys'
import { ErrorBox, Loading } from '../components/ui'
import { useLoad } from '../hooks'

/** The signed-in user's own API keys (self-service), in every client application that allows it. */
export function MyKeys() {
  const { api, me } = useSession()
  const clients = me.self_service_clients
  // One list per client application; one that fails (say, self-service was just
  // switched off) doesn't hide the others.
  const keys = useLoad(async () => {
    const results = await Promise.all(
      clients.map((c) =>
        api.myKeys(me, c.id).then(
          (keys) => ({ keys }),
          (e: unknown) => ({ error: `${c.name}: ${errorText(e)}` }),
        ),
      ),
    )
    const all: APIKey[] = []
    const errors: string[] = []
    for (const r of results) {
      if ('keys' in r) all.push(...r.keys)
      else errors.push(r.error)
    }
    if (errors.length > 0 && errors.length === results.length) throw new Error(errors.join('; '))
    all.sort((a, b) => b.created_at.localeCompare(a.created_at))
    return { keys: all, errors }
  }, [api, me.subject, clients.map((c) => c.id).join('\n')])
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<CreatedKey | null>(null)
  const [revoking, setRevoking] = useState<APIKey | null>(null)
  const [showInactive, setShowInactive] = useState(false)

  return (
    <section>
      <div className="page-head">
        <h1>My API keys</h1>
        <button className="primary" onClick={() => setCreating(true)}>
          Create API key
        </button>
      </div>
      <p className="muted">
        Use an API key where you can't sign in, such as a script or a tool. Each key is for one client application: calls with it count
        against your own budget in that client application, the same as when you sign in to it.
      </p>
      <label className="inline">
        <input type="checkbox" checked={showInactive} onChange={(e) => setShowInactive(e.target.checked)} /> Show revoked and expired keys
      </label>
      <ErrorBox error={keys.error} />
      <ErrorBox error={keys.data?.errors.length ? `Some keys couldn't be loaded. ${keys.data.errors.join('; ')}` : undefined} />
      <Loading show={keys.loading && !keys.data} />
      {keys.data && (
        <KeyTable
          keys={keys.data.keys}
          clients={clients.length > 1 ? clients : undefined}
          showInactive={showInactive}
          ownSubject={me.subject}
          onRevoke={setRevoking}
        />
      )}

      {creating && (
        <CreateKeyDialog
          clients={clients}
          defaultClient={me.client_app}
          onClose={() => setCreating(false)}
          onCreate={async ({ client, ...k }) => {
            setCreated(await api.createMyKey(me, client!, k))
            keys.reload()
          }}
        />
      )}
      {created && <KeyRevealDialog created={created} onClose={() => setCreated(null)} />}
      {revoking && (
        <RevokeKeyDialog
          apiKey={revoking}
          onClose={() => setRevoking(null)}
          onRevoke={async (k) => {
            await api.revokeMyKey(k.client_app_id, k.id)
            keys.reload()
          }}
        />
      )}
    </section>
  )
}
