import { useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { useSession } from '../auth'
import { Badge, ErrorBox, FormDialog, Loading } from '../components/ui'
import { checkId, fmtDate } from '../format'
import { useLoad } from '../hooks'

/** Admin: the client applications (OAuth2 clients) that may call the gateway. */
export function Clients() {
  const { api } = useSession()
  const clients = useLoad(() => api.clients(), [api])
  const [adding, setAdding] = useState(false)
  const navigate = useNavigate()

  return (
    <section>
      <div className="page-head">
        <h1>Client applications</h1>
        <button className="primary" onClick={() => setAdding(true)}>
          Add client application
        </button>
      </div>
      <p className="muted">
        A client application is an OAuth2 client: the <code>client_id</code> or <code>azp</code> claim of its tokens (on Entra ID, its
        application ID). Its limits decide which models its users may call.
      </p>
      <ErrorBox error={clients.error} />
      <Loading show={clients.loading && !clients.data} />
      {clients.data && clients.data.length === 0 && <p className="muted">No client applications yet.</p>}
      {clients.data && clients.data.length > 0 && (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>Client id</th>
                <th>Self-service group</th>
                <th>Created</th>
              </tr>
            </thead>
            <tbody>
              {clients.data.map((c) => (
                <tr key={c.id}>
                  <td>
                    <Link to={`/admin/clients/${encodeURIComponent(c.id)}`}>{c.name}</Link>
                  </td>
                  <td>
                    <code>{c.id}</code>
                  </td>
                  <td>{c.self_service_group ? <code>{c.self_service_group}</code> : <Badge kind="off">none</Badge>}</td>
                  <td>{fmtDate(c.created_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {adding && (
        <ClientDialog
          onClose={() => setAdding(false)}
          onSave={async (id, c) => {
            // PUT replaces: don't overwrite an existing client application by accident.
            if ((await api.clients()).some((x) => x.id === id)) throw new Error(`Client application ${id} already exists.`)
            await api.putClient(id, c)
            navigate(`/admin/clients/${encodeURIComponent(id)}`)
          }}
        />
      )}
    </section>
  )
}

/** Adds a client application, or edits one (with existing). Render it only while it is open. */
export function ClientDialog({
  existing,
  onSave,
  onClose,
}: {
  existing?: { id: string; name: string; self_service_group: string | null }
  onSave: (id: string, c: { name: string; self_service_group: string | null }) => Promise<void>
  onClose: () => void
}) {
  const [id, setId] = useState(existing?.id ?? '')
  const [name, setName] = useState(existing?.name ?? '')
  const [group, setGroup] = useState(existing?.self_service_group ?? '')

  return (
    <FormDialog
      title={existing ? `Edit ${existing.name}` : 'Add client application'}
      submitLabel={existing ? 'Save' : 'Add'}
      onClose={onClose}
      onSubmit={async () => {
        const clientId = id.trim()
        const bad = checkId('Client id', clientId)
        if (bad) throw new Error(bad)
        const n = name.trim()
        if (n === '' || n.length > 200) throw new Error('Name is required (at most 200 characters).')
        const g = group.trim()
        if (/\s/.test(g)) throw new Error('The self-service group has no spaces.')
        await onSave(clientId, { name: n, self_service_group: g === '' ? null : g })
      }}
    >
      {!existing && (
        <label>
          Client id
          <input value={id} onChange={(e) => setId(e.target.value)} required maxLength={200} autoComplete="off" spellCheck={false} />
        </label>
      )}
      <label>
        Name
        <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={200} autoComplete="off" />
      </label>
      <label>
        Self-service group
        <input
          value={group}
          onChange={(e) => setGroup(e.target.value)}
          maxLength={200}
          autoComplete="off"
          spellCheck={false}
          placeholder="Entra group object ID"
        />
        <span className="muted small">
          Members of this group, also through nested groups, may manage their own API keys. Leave it empty for no self-service.
        </span>
      </label>
    </FormDialog>
  )
}
