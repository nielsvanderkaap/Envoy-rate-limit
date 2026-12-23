import { useEffect, useRef, useState } from 'react'
import type { APIKey, ClientRef, CreatedKey, NewKey } from '../api'
import { fmtDate, keyStatus } from '../format'
import { Badge, ConfirmDialog, Dialog, FormDialog } from './ui'

const statusBadge = { active: 'ok', expired: 'warn', revoked: 'off' } as const

/** API keys, newest first. Revoked and expired keys are hidden unless showInactive. */
export function KeyTable({
  keys,
  showOwner,
  clients,
  showInactive,
  ownSubject,
  onRevoke,
}: {
  keys: APIKey[]
  showOwner?: boolean
  /** Shows each key's client application, by these names. */
  clients?: ClientRef[]
  showInactive: boolean
  /** The signed-in user: keys created by someone else are marked. */
  ownSubject?: string
  onRevoke: (k: APIKey) => void
}) {
  const shown = showInactive ? keys : keys.filter((k) => keyStatus(k) === 'active')
  if (shown.length === 0) return <p className="muted">No {showInactive ? '' : 'active '}API keys.</p>
  return (
    <div className="table-wrap">
      <table>
        <thead>
          <tr>
            <th>Name</th>
            <th>Key</th>
            {clients && <th>Client application</th>}
            {showOwner && <th>Belongs to</th>}
            <th>Created</th>
            <th>Expires</th>
            <th>Last used</th>
            <th>Status</th>
            <th>
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {shown.map((k) => {
            const status = keyStatus(k)
            return (
              <tr key={k.id}>
                <td>{k.name}</td>
                <td>
                  <code>{k.prefix}…</code>
                </td>
                {clients && (
                  <td>
                    {clients.find((c) => c.id === k.client_app_id)?.name ?? k.client_app_id}
                    <div className="muted small">
                      <code>{k.client_app_id}</code>
                    </div>
                  </td>
                )}
                {showOwner && <td>{k.subject ? <code>{k.subject}</code> : <Badge kind="info">client application</Badge>}</td>}
                <td>
                  {fmtDate(k.created_at)}
                  {ownSubject !== undefined && k.created_by !== ownSubject && <div className="muted small">by an administrator</div>}
                  {ownSubject === undefined && <div className="muted small">by {k.created_by}</div>}
                </td>
                <td>{k.expires_at ? fmtDate(k.expires_at) : 'never'}</td>
                <td>{fmtDate(k.last_used_at)}</td>
                <td>
                  <Badge kind={statusBadge[status]}>{status}</Badge>
                </td>
                <td className="row-actions">
                  {status === 'active' && (
                    <button className="danger small" onClick={() => onRevoke(k)}>
                      Revoke
                    </button>
                  )}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

const expiryChoices = [
  { days: 7, label: '7 days' },
  { days: 30, label: '30 days' },
  { days: 90, label: '90 days' },
  { days: 180, label: '180 days' },
  { days: 365, label: '1 year' },
  { days: 0, label: 'Never' },
]

/** A new key, with the client application picked in the dialog when it offered a choice. */
export type KeyToCreate = NewKey & { subject?: string; client?: string }

/**
 * Creates a key. With forClient, an administrator picks a user (subject) or the
 * client application. With clients, the user picks the client application the key
 * is for, defaultClient first. Render it only while it is open.
 */
export function CreateKeyDialog({
  forClient,
  clients,
  defaultClient,
  onCreate,
  onClose,
}: {
  forClient?: boolean
  clients?: ClientRef[]
  defaultClient?: string
  onCreate: (k: KeyToCreate) => Promise<void>
  onClose: () => void
}) {
  const [name, setName] = useState('')
  const [days, setDays] = useState(90)
  const [owner, setOwner] = useState<'user' | 'client'>('user')
  const [subject, setSubject] = useState('')
  const [client, setClient] = useState(() =>
    clients?.some((c) => c.id === defaultClient) ? defaultClient! : (clients?.[0]?.id ?? ''),
  )

  return (
    <FormDialog
      title="Create an API key"
      submitLabel="Create key"
      onClose={onClose}
      onSubmit={async () => {
        const n = name.trim()
        if (n === '' || n.length > 100) throw new Error('Name is required (at most 100 characters).')
        const k: KeyToCreate = { name: n, expires_in_days: days }
        if (clients) {
          if (!clients.some((c) => c.id === client)) throw new Error('Choose a client application.')
          k.client = client
        }
        if (forClient && owner === 'user') {
          const s = subject.trim()
          if (s === '' || s.length > 200) throw new Error('Enter the user (sub claim), at most 200 characters.')
          k.subject = s
        }
        await onCreate(k)
      }}
    >
      {clients && (
        <label>
          Client application
          <select value={client} onChange={(e) => setClient(e.target.value)} required>
            {clients.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name === c.id ? c.id : `${c.name} (${c.id})`}
              </option>
            ))}
          </select>
          <span className="muted small">Calls with the key count against your own budget in this client application.</span>
        </label>
      )}
      <label>
        Name
        <input value={name} onChange={(e) => setName(e.target.value)} maxLength={100} required placeholder="e.g. laptop" autoComplete="off" />
      </label>
      <label>
        Expires after
        <select value={days} onChange={(e) => setDays(Number(e.target.value))}>
          {expiryChoices.map((c) => (
            <option key={c.days} value={c.days}>
              {c.label}
            </option>
          ))}
        </select>
      </label>
      {forClient && (
        <fieldset>
          <legend>Belongs to</legend>
          <label className="inline">
            <input type="radio" name="owner" checked={owner === 'user'} onChange={() => setOwner('user')} /> A user: counts against their bucket
          </label>
          {owner === 'user' && (
            <label>
              User (the <code>sub</code> claim as the gateway sees it)
              <input value={subject} onChange={(e) => setSubject(e.target.value)} maxLength={200} autoComplete="off" spellCheck={false} />
            </label>
          )}
          <label className="inline">
            <input type="radio" name="owner" checked={owner === 'client'} onChange={() => setOwner('client')} /> The client application itself
          </label>
        </fieldset>
      )}
    </FormDialog>
  )
}

/** Shows a new key once; render it only while there is one. The key leaves memory when it closes. */
export function KeyRevealDialog({ created, onClose }: { created: CreatedKey; onClose: () => void }) {
  const [copied, setCopied] = useState<'no' | 'yes' | 'failed'>('no')
  const input = useRef<HTMLInputElement>(null)
  useEffect(() => input.current?.select(), [])

  return (
    <Dialog title="Your new API key" onClose={onClose}>
      <p>
        Copy the key <strong>{created.name}</strong> now and store it somewhere safe, such as a password manager.{' '}
        <strong>It is shown only once</strong>: the gateway keeps only a hash of it.
      </p>
      <p className="muted small">
        Client application: <code>{created.client_app_id}</code>
      </p>
      <div className="key-reveal">
        <input ref={input} readOnly value={created.key} aria-label="API key" spellCheck={false} autoComplete="off" onFocus={(e) => e.target.select()} />
        <button
          type="button"
          onClick={() =>
            navigator.clipboard.writeText(created.key).then(
              () => setCopied('yes'),
              () => setCopied('failed'),
            )
          }
        >
          {copied === 'yes' ? 'Copied' : 'Copy'}
        </button>
      </div>
      {copied === 'failed' && <p className="error">Copying failed: select the key and copy it yourself.</p>}
      <p className="muted small">
        Send it as <code>Authorization: Bearer {created.prefix}…</code>
      </p>
      <div className="actions">
        <button type="button" className="primary" onClick={onClose}>
          I have stored the key
        </button>
      </div>
    </Dialog>
  )
}

export function RevokeKeyDialog({ apiKey, onRevoke, onClose }: { apiKey: APIKey; onRevoke: (k: APIKey) => Promise<void>; onClose: () => void }) {
  return (
    <ConfirmDialog title="Revoke API key" confirmLabel="Revoke" onClose={onClose} onConfirm={() => onRevoke(apiKey)}>
      <p>
        Revoke <strong>{apiKey.name}</strong> (<code>{apiKey.prefix}…</code>)? Calls with it stop working within the gateway's cache time (30
        seconds by default). This can't be undone.
      </p>
    </ConfirmDialog>
  )
}
