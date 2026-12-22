import { useState } from 'react'
import type { APIKey, CreatedKey } from '../api'
import { useSession } from '../auth'
import { CreateKeyDialog, KeyRevealDialog, KeyTable, RevokeKeyDialog } from '../components/keys'
import { ErrorBox, Loading } from '../components/ui'
import { useLoad } from '../hooks'

/** The signed-in user's own API keys (self-service). */
export function MyKeys() {
  const { api, me } = useSession()
  const keys = useLoad(() => api.myKeys(me), [api, me.client_app, me.subject])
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
        Use an API key where you can't sign in, such as a script or a tool. Calls with your keys count against your own budget in{' '}
        <code>{me.client_app}</code>, the same as when you sign in.
      </p>
      <label className="inline">
        <input type="checkbox" checked={showInactive} onChange={(e) => setShowInactive(e.target.checked)} /> Show revoked and expired keys
      </label>
      <ErrorBox error={keys.error} />
      <Loading show={keys.loading && !keys.data} />
      {keys.data && <KeyTable keys={keys.data} showInactive={showInactive} ownSubject={me.subject} onRevoke={setRevoking} />}

      {creating && (
        <CreateKeyDialog
          onClose={() => setCreating(false)}
          onCreate={async (k) => {
            setCreated(await api.createMyKey(me, k))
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
            await api.revokeMyKey(me, k.id)
            keys.reload()
          }}
        />
      )}
    </section>
  )
}
