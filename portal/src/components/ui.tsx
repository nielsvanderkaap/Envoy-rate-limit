import { useLayoutEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { errorText } from '../auth'

export function ErrorBox({ error }: { error: string | undefined | null }) {
  if (!error) return null
  return (
    <p role="alert" className="error">
      {error}
    </p>
  )
}

export function Loading({ show }: { show: boolean }) {
  return show ? <p className="muted" aria-live="polite">Loading…</p> : null
}

/**
 * A modal native <dialog>, open while it is mounted: render it only when it should
 * show, so its form starts fresh every time. Focus is trapped while it is open,
 * Escape closes it, and focus returns to where it was when it closes.
 */
export function Dialog({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null)
  useLayoutEffect(() => {
    const d = ref.current!
    d.showModal()
    return () => d.close() // before it leaves the DOM, so the browser restores focus
  }, [])
  return (
    <dialog
      ref={ref}
      aria-labelledby="dialog-title"
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
    >
      <h2 id="dialog-title">{title}</h2>
      {children}
    </dialog>
  )
}

/**
 * A form in a dialog. onSubmit may throw: its message is shown and the dialog stays
 * open. It closes when onSubmit resolves.
 */
export function FormDialog({
  title,
  submitLabel,
  danger,
  onSubmit,
  onClose,
  children,
}: {
  title: string
  submitLabel: string
  danger?: boolean
  onSubmit: () => Promise<void>
  onClose: () => void
  children: ReactNode
}) {
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      await onSubmit()
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }

  return (
    <Dialog title={title} onClose={onClose}>
      <form onSubmit={submit} noValidate>
        {children}
        <ErrorBox error={error} />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className={danger ? 'danger' : 'primary'} disabled={busy}>
            {busy ? 'Working…' : submitLabel}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

/** Asks before an irreversible action. With confirmText, the user must type it. */
export function ConfirmDialog({
  title,
  confirmLabel,
  confirmText,
  onConfirm,
  onClose,
  children,
}: {
  title: string
  confirmLabel: string
  confirmText?: string
  onConfirm: () => Promise<void>
  onClose: () => void
  children: ReactNode
}) {
  const [typed, setTyped] = useState('')
  return (
    <FormDialog
      title={title}
      submitLabel={confirmLabel}
      danger
      onClose={onClose}
      onSubmit={async () => {
        if (confirmText !== undefined && typed !== confirmText) throw new Error(`Type ${confirmText} to confirm.`)
        await onConfirm()
      }}
    >
      {children}
      {confirmText !== undefined && (
        <label>
          Type <code>{confirmText}</code> to confirm
          <input value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} />
        </label>
      )}
    </FormDialog>
  )
}

export function Badge({ kind, children }: { kind: 'ok' | 'warn' | 'off' | 'info'; children: ReactNode }) {
  return <span className={`badge badge-${kind}`}>{children}</span>
}
