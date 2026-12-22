import { useState } from 'react'
import type { Model } from '../api'
import { useSession } from '../auth'
import { Badge, ConfirmDialog, ErrorBox, FormDialog, Loading } from '../components/ui'
import { checkId, fmtDate, fmtNumber, parseAmount } from '../format'
import { useLoad } from '../hooks'

/** Admin: the models that can be called, with their global monthly token limits. */
export function Models() {
  const { api } = useSession()
  const models = useLoad(() => api.models(), [api])
  const [editing, setEditing] = useState<Model | 'new' | null>(null)
  const [deleting, setDeleting] = useState<Model | null>(null)

  return (
    <section>
      <div className="page-head">
        <h1>Models</h1>
        <button className="primary" onClick={() => setEditing('new')}>
          Add model
        </button>
      </div>
      <p className="muted">
        Only registered, enabled models can be called. The id is the model as the gateway sees it: <code>model</code> in the request body,
        or <code>&lt;provider&gt;/&lt;model&gt;</code> on Azure. The global limit counts tokens per calendar month for all client
        applications together.
      </p>
      <ErrorBox error={models.error} />
      <Loading show={models.loading && !models.data} />
      {models.data && models.data.length === 0 && <p className="muted">No models yet.</p>}
      {models.data && models.data.length > 0 && (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Model</th>
                <th>Description</th>
                <th>Status</th>
                <th className="num">Global tokens / month</th>
                <th>Updated</th>
                <th>
                  <span className="visually-hidden">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {models.data.map((m) => (
                <tr key={m.id}>
                  <td>
                    <code>{m.id}</code>
                  </td>
                  <td>{m.description}</td>
                  <td>{m.enabled ? <Badge kind="ok">enabled</Badge> : <Badge kind="off">disabled</Badge>}</td>
                  <td className="num">{m.monthly_token_limit == null ? 'no limit' : fmtNumber(m.monthly_token_limit)}</td>
                  <td>{fmtDate(m.updated_at)}</td>
                  <td className="row-actions">
                    <button className="small" onClick={() => setEditing(m)}>
                      Edit
                    </button>
                    <button className="danger small" onClick={() => setDeleting(m)}>
                      Delete
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {editing && (
        <ModelDialog
          model={editing}
          onClose={() => setEditing(null)}
          onSave={async (id, m) => {
            // PUT replaces: don't overwrite an existing model by accident.
            if (editing === 'new' && (await api.models()).some((x) => x.id === id)) throw new Error(`Model ${id} already exists.`)
            await api.putModel(id, m)
            models.reload()
          }}
        />
      )}
      {deleting && (
        <ConfirmDialog
          title="Delete model"
          confirmLabel="Delete model"
          confirmText={deleting.id}
          onClose={() => setDeleting(null)}
          onConfirm={async () => {
            await api.deleteModel(deleting.id)
            models.reload()
          }}
        >
          <p>
            Delete <code>{deleting.id}</code>? This also removes every client application's limits for it, and it can no longer be called. To
            stop calls but keep the limits, disable it instead.
          </p>
        </ConfirmDialog>
      )}
    </section>
  )
}

/** Adds or edits a model. Render it only while it is open. */
function ModelDialog({
  model,
  onSave,
  onClose,
}: {
  model: Model | 'new'
  onSave: (id: string, m: { description: string; enabled: boolean; monthly_token_limit: number | null }) => Promise<void>
  onClose: () => void
}) {
  const isNew = model === 'new'
  const m = isNew ? undefined : model
  const [id, setId] = useState(m?.id ?? '')
  const [description, setDescription] = useState(m?.description ?? '')
  const [enabled, setEnabled] = useState(m?.enabled ?? true)
  const [limit, setLimit] = useState(m?.monthly_token_limit == null ? '' : String(m.monthly_token_limit))

  return (
    <FormDialog
      title={isNew ? 'Add model' : `Edit ${id}`}
      submitLabel={isNew ? 'Add model' : 'Save'}
      onClose={onClose}
      onSubmit={async () => {
        const modelId = id.trim()
        const bad = checkId('Model id', modelId, true)
        if (bad) throw new Error(bad)
        if (description.length > 500) throw new Error('Description is at most 500 characters.')
        await onSave(modelId, { description, enabled, monthly_token_limit: parseAmount('Global limit', limit) ?? null })
      }}
    >
      {isNew && (
        <label>
          Model id
          <input value={id} onChange={(e) => setId(e.target.value)} required maxLength={200} placeholder="gpt-4o or primary/gpt-5.4" autoComplete="off" spellCheck={false} />
        </label>
      )}
      <label>
        Description
        <input value={description} onChange={(e) => setDescription(e.target.value)} maxLength={500} autoComplete="off" />
      </label>
      <label>
        Global limit: tokens per month, all client applications together
        <input value={limit} onChange={(e) => setLimit(e.target.value)} inputMode="numeric" placeholder="empty: no limit" autoComplete="off" />
      </label>
      <label className="inline">
        <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Enabled: a disabled model is refused for
        everyone, and keeps its limits
      </label>
    </FormDialog>
  )
}
