import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { ApiError, type APIKey, type CreatedKey, type ModelLimits } from '../api'
import { useSession } from '../auth'
import { CreateKeyDialog, KeyRevealDialog, KeyTable, RevokeKeyDialog } from '../components/keys'
import { Badge, ConfirmDialog, ErrorBox, FormDialog, Loading } from '../components/ui'
import { fmtDate, fmtNumber, parseAmount } from '../format'
import { useLoad } from '../hooks'
import { ClientDialog } from './Clients'

/** Admin: one client application, its limits and its API keys. */
export function ClientDetail() {
  const id = useParams().id ?? ''
  const { api } = useSession()
  const navigate = useNavigate()
  const client = useLoad(() => api.client(id), [api, id])
  const [editing, setEditing] = useState(false)
  const [deleting, setDeleting] = useState(false)

  if (client.error && !client.data) {
    return (
      <section>
        <p>
          <Link to="/admin/clients">← Client applications</Link>
        </p>
        <ErrorBox error={client.error === 'not found' ? `There is no client application ${id}.` : client.error} />
      </section>
    )
  }
  const c = client.data
  return (
    <section>
      <p>
        <Link to="/admin/clients">← Client applications</Link>
      </p>
      <Loading show={!c} />
      {c && (
        <>
          <div className="page-head">
            <div>
              <h1>{c.name}</h1>
              <p className="muted">
                <code>{c.id}</code> · created {fmtDate(c.created_at)} ·{' '}
                {c.self_service_group ? (
                  <span title="Members of this group may manage their own API keys">
                    self-service group <code>{c.self_service_group}</code>
                  </span>
                ) : (
                  <Badge kind="off">no self-service</Badge>
                )}
              </p>
            </div>
            <div className="row-actions">
              <button onClick={() => setEditing(true)}>Edit</button>
              <button className="danger" onClick={() => setDeleting(true)}>
                Delete
              </button>
            </div>
          </div>
          <ErrorBox error={client.error} />
          <Limits clientId={c.id} limits={c.limits} reload={client.reload} />
          <ClientKeys clientId={c.id} />

          {editing && (
            <ClientDialog
              existing={c}
              onClose={() => setEditing(false)}
              onSave={async (_, v) => {
                await api.putClient(c.id, v)
                client.reload()
              }}
            />
          )}
          {deleting && (
            <ConfirmDialog
              title="Delete client application"
              confirmLabel="Delete client application"
              confirmText={c.id}
              onClose={() => setDeleting(false)}
              onConfirm={async () => {
                await api.deleteClient(c.id)
                navigate('/admin/clients', { replace: true })
              }}
            >
              <p>
                Delete <strong>{c.name}</strong>? This also removes all its API keys and its limits. Its users can
                no longer call the gateway.
              </p>
            </ConfirmDialog>
          )}
        </>
      )}
    </section>
  )
}

function Limits({ clientId, limits, reload }: { clientId: string; limits: ModelLimits[]; reload: () => void }) {
  const { api } = useSession()
  const [editing, setEditing] = useState<ModelLimits | 'new' | null>(null)
  const [deleting, setDeleting] = useState<ModelLimits | null>(null)

  return (
    <section className="card">
      <div className="page-head">
        <h2>Limits</h2>
        <button className="primary" onClick={() => setEditing('new')}>
          Add limits
        </button>
      </div>
      <p className="muted">
        Token budgets per calendar month. <strong>Per bucket</strong> applies to each user's bucket and the application's own;{' '}
        <strong>client total</strong> is all buckets of this application together. <code>*</code> covers every registered model without its own
        limits, as one shared budget. A model without limits (and no <code>*</code>) is refused.
      </p>
      {limits.length === 0 ? (
        <p className="muted">No limits: this client application can't call any model.</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Model</th>
                <th className="num">Tokens per bucket</th>
                <th className="num">Tokens, client total</th>
                <th>
                  <span className="visually-hidden">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {limits.map((l) => (
                <tr key={l.model}>
                  <td>
                    <code>{l.model}</code>
                    {l.model === '*' && <span className="muted small"> every other model</span>}
                  </td>
                  <td className="num">{fmtNumber(l.bucket_tokens)}</td>
                  <td className="num">{fmtNumber(l.client_tokens)}</td>
                  <td className="row-actions">
                    <button className="small" onClick={() => setEditing(l)}>
                      Edit
                    </button>
                    <button className="danger small" onClick={() => setDeleting(l)}>
                      Remove
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {editing && (
        <LimitsDialog
          clientId={clientId}
          limits={editing}
          taken={limits.map((l) => l.model)}
          onClose={() => setEditing(null)}
          onSaved={reload}
        />
      )}
      {deleting && (
        <ConfirmDialog
          title="Remove limits"
          confirmLabel="Remove"
          onClose={() => setDeleting(null)}
          onConfirm={async () => {
            await api.deleteLimits(clientId, deleting.model)
            reload()
          }}
        >
          <p>
            Remove the limits for <code>{deleting.model}</code>?{' '}
            {deleting.model === '*'
              ? 'Models without their own limits are then refused for this client application.'
              : 'The model is then refused for this client application, unless * covers it.'}
          </p>
        </ConfirmDialog>
      )}
    </section>
  )
}

/** Adds or edits a client application's limits for one model. Render it only while it is open. */
function LimitsDialog({
  clientId,
  limits,
  taken,
  onSaved,
  onClose,
}: {
  clientId: string
  limits: ModelLimits | 'new'
  taken: string[]
  onSaved: () => void
  onClose: () => void
}) {
  const { api } = useSession()
  const isNew = limits === 'new'
  const l = isNew ? undefined : limits
  const str = (n: number | undefined) => (n === undefined ? '' : String(n))
  const models = useLoad(() => (isNew ? api.models() : Promise.resolve([])), [api, isNew])
  const [model, setModel] = useState(l?.model ?? '')
  const [bucketTokens, setBucketTokens] = useState(str(l?.bucket_tokens))
  const [clientTokens, setClientTokens] = useState(str(l?.client_tokens))

  const choices = ['*', ...(models.data ?? []).map((m) => m.id)].filter((m) => !taken.includes(m))

  return (
    <FormDialog
      title={isNew ? 'Add limits' : `Limits for ${model}`}
      submitLabel="Save"
      onClose={onClose}
      onSubmit={async () => {
        if (model === '') throw new Error('Choose a model.')
        const budgets = {
          bucket_tokens: parseAmount('Tokens per bucket', bucketTokens),
          client_tokens: parseAmount('Tokens for the whole application', clientTokens),
        }
        if (budgets.bucket_tokens === undefined && budgets.client_tokens === undefined) {
          throw new Error('Set at least one budget. To take the model away, remove its limits instead.')
        }
        await api.putLimits(clientId, model, budgets)
        onSaved()
      }}
    >
      {isNew && (
        <label>
          Model
          <select value={model} onChange={(e) => setModel(e.target.value)} required>
            <option value="">Choose a model…</option>
            {choices.map((m) => (
              <option key={m} value={m}>
                {m === '*' ? '* (every registered model without its own limits)' : m}
              </option>
            ))}
          </select>
        </label>
      )}
      <ErrorBox error={models.error} />
      <p className="muted small">Tokens per calendar month. Leave a field empty for no budget of that kind.</p>
      <label>
        Tokens per bucket
        <input value={bucketTokens} onChange={(e) => setBucketTokens(e.target.value)} inputMode="numeric" autoComplete="off" />
      </label>
      <label>
        Tokens for all buckets of this client application together
        <input value={clientTokens} onChange={(e) => setClientTokens(e.target.value)} inputMode="numeric" autoComplete="off" />
      </label>
    </FormDialog>
  )
}

type KeyFilter = { kind: 'all' } | { kind: 'client' } | { kind: 'user'; subject: string }

function ClientKeys({ clientId }: { clientId: string }) {
  const { api } = useSession()
  const [filter, setFilter] = useState<KeyFilter>({ kind: 'all' })
  const [subjectInput, setSubjectInput] = useState('')
  const keys = useLoad(
    () =>
      api.clientKeys(clientId, {
        clientOnly: filter.kind === 'client',
        subject: filter.kind === 'user' ? filter.subject : undefined,
      }),
    [api, clientId, filter],
  )
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<CreatedKey | null>(null)
  const [revoking, setRevoking] = useState<APIKey | null>(null)
  const [showInactive, setShowInactive] = useState(false)

  return (
    <section className="card">
      <div className="page-head">
        <h2>API keys</h2>
        <button className="primary" onClick={() => setCreating(true)}>
          Create API key
        </button>
      </div>
      <p className="muted">
        Keys of this application's users count against their bucket; the application's own keys count against the application's own
        bucket.
      </p>
      <form
        className="filters"
        onSubmit={(e) => {
          e.preventDefault()
          const s = subjectInput.trim()
          setFilter(s ? { kind: 'user', subject: s } : { kind: 'all' })
        }}
      >
        <label className="inline">
          <input type="radio" name="keyfilter" checked={filter.kind === 'all'} onChange={() => setFilter({ kind: 'all' })} /> All
        </label>
        <label className="inline">
          <input type="radio" name="keyfilter" checked={filter.kind === 'client'} onChange={() => setFilter({ kind: 'client' })} /> The
          application's own
        </label>
        <label className="inline">
          User
          <input
            value={subjectInput}
            onChange={(e) => setSubjectInput(e.target.value)}
            placeholder="sub"
            aria-label="Filter by user (sub)"
            autoComplete="off"
            spellCheck={false}
          />
        </label>
        <button type="submit" className="small">
          Filter
        </button>
        <label className="inline">
          <input type="checkbox" checked={showInactive} onChange={(e) => setShowInactive(e.target.checked)} /> Show revoked and expired
        </label>
      </form>
      <ErrorBox error={keys.error} />
      <Loading show={keys.loading && !keys.data} />
      {keys.data && <KeyTable keys={keys.data} showOwner showInactive={showInactive} onRevoke={setRevoking} />}

      {creating && (
        <CreateKeyDialog
          forClient
          onClose={() => setCreating(false)}
          onCreate={async (k) => {
            try {
              setCreated(await api.createClientKey(clientId, k))
            } catch (e) {
              if (e instanceof ApiError && e.status === 409) {
                throw new Error('This user has no bucket, and the gateway does not create one automatically. Add them to a bucket first.')
              }
              throw e
            }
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
            await api.revokeClientKey(clientId, k.id)
            keys.reload()
          }}
        />
      )}
    </section>
  )
}
