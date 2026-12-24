import type { APIKey } from './api'

const numberFormat = new Intl.NumberFormat()
const dateFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

export const fmtNumber = (n: number | null | undefined) => (n == null ? '—' : numberFormat.format(n))
export const fmtDate = (s: string | null | undefined) => (s ? dateFormat.format(new Date(s)) : '—')

export type KeyStatus = 'active' | 'expired' | 'revoked'

export function keyStatus(k: APIKey, now = Date.now()): KeyStatus {
  if (k.revoked_at) return 'revoked'
  if (k.expires_at && Date.parse(k.expires_at) <= now) return 'expired'
  return 'active'
}

/** Limits are uint32 in the rate limit API. */
export const MAX_AMOUNT = 4294967295

/** Parses an optional amount: '' is undefined; otherwise a whole number 0..MAX_AMOUNT. */
export function parseAmount(label: string, v: string): number | undefined {
  const s = v.replaceAll(/[\s_]/g, '')
  if (s === '') return undefined
  if (!/^\d+$/.test(s) || Number(s) > MAX_AMOUNT) {
    throw new Error(`${label} must be a whole number from 0 to ${numberFormat.format(MAX_AMOUNT)}`)
  }
  return Number(s)
}

/** As the admin API: 1 to 200 printable characters without spaces, and not "*". */
export function checkId(label: string, id: string, model = false): string | null {
  if (id === '' || id === '*' || id.length > 200 || /[\s\p{C}]/u.test(id)) {
    return `${label} must be 1 to 200 printable characters without spaces, and not *`
  }
  if (model && id.split('/').some((p) => p === '' || p === '.' || p === '..')) {
    return `${label} can't have empty, "." or ".." parts between slashes`
  }
  return null
}
