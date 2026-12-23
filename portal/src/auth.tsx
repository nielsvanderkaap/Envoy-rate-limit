// Sign-in with OpenID Connect: the authorization code flow with PKCE, as a public
// client (no secret in the browser).
//
// Browser security choices:
//   - Tokens live in memory only (InMemoryWebStorage), never in localStorage or
//     sessionStorage, so nothing is left behind when the tab closes and there is no
//     stored token for injected script or a browser extension to pick up. A reload
//     signs in again, which is a redirect without a prompt while the identity
//     provider's session lasts.
//   - sessionStorage holds only the PKCE verifier and state during the redirect, and
//     oidc-client-ts removes them on return.
//   - Access tokens are renewed with the refresh token (offline_access) when they are
//     about to expire, never with a hidden iframe: the CSP forbids frames, and
//     third-party cookies are going away.
//   - Only same-origin paths are accepted as the place to return to after sign-in.
import { InMemoryWebStorage, User, UserManager, WebStorageStateStore } from 'oidc-client-ts'
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useLocation, useNavigate } from 'react-router'
import { ApiError, createApi, type Api, type Me } from './api'
import type { PortalConfig } from './config'

function createUserManager(cfg: PortalConfig): UserManager {
  return new UserManager({
    authority: cfg.authority,
    client_id: cfg.client_id,
    scope: cfg.scope,
    response_type: 'code',
    redirect_uri: `${window.location.origin}/callback`,
    post_logout_redirect_uri: `${window.location.origin}/signed-out`,
    userStore: new WebStorageStateStore({ store: new InMemoryWebStorage() }),
    stateStore: new WebStorageStateStore({ store: window.sessionStorage, prefix: 'portal.oidc.' }),
    automaticSilentRenew: false, // renewed on demand in getToken, with the refresh token
    monitorSession: false, // would need the IdP's check-session iframe
    loadUserInfo: false, // the profile comes from the ID token
    staleStateAgeInSeconds: 300,
  })
}

/** A path within the portal to return to after sign-in, or "/". */
function safeReturnTo(state: unknown): string {
  const to = (state as { returnTo?: unknown } | undefined)?.returnTo
  if (typeof to !== 'string' || !to.startsWith('/') || to.startsWith('//') || to.startsWith('/\\')) return '/'
  if (to.startsWith('/callback') || to.startsWith('/signed-out')) return '/'
  return to
}

type State =
  | { kind: 'loading' }
  | { kind: 'signed-in'; user: User; me: Me }
  | { kind: 'signed-out' }
  | { kind: 'error'; message: string }

export interface Session {
  user: User
  me: Me
  api: Api
  /** Display name from the ID token. */
  name: string
  isAdmin: boolean
  /** May manage their own API keys: the user role, and at least one client app with self-service. */
  canManageOwnKeys: boolean
  /** The access token expired and couldn't be renewed. */
  expired: boolean
  signIn: () => void
  signOut: () => void
}

const SessionContext = createContext<Session | null>(null)

export function useSession(): Session {
  const s = useContext(SessionContext)
  if (!s) throw new Error('useSession outside AuthProvider')
  return s
}

export function AuthProvider({ config, children }: { config: PortalConfig; children: ReactNode }) {
  const um = useMemo(() => createUserManager(config), [config])
  const navigate = useNavigate()
  const location = useLocation()
  const [state, setState] = useState<State>({ kind: 'loading' })
  const [expired, setExpired] = useState(false)
  const started = useRef(false)

  const signIn = useCallback(() => {
    const returnTo = window.location.pathname + window.location.search
    um.signinRedirect({ state: { returnTo } }).catch((e: unknown) => setState({ kind: 'error', message: errorText(e) }))
  }, [um])

  // A valid access token, renewed with the refresh token when it has less than a
  // minute left. Without one the session has expired: the user signs in again.
  // One refresh at a time: refresh tokens are single-use where the IdP rotates them.
  const refreshing = useRef<Promise<User | null> | null>(null)
  const getToken = useCallback(async () => {
    let user = await um.getUser()
    if (user && (user.expires_in ?? 0) < 60) {
      if (!user.refresh_token) user = null
      else {
        refreshing.current ??= um
          .signinSilent()
          .catch(() => null)
          .finally(() => (refreshing.current = null))
        user = await refreshing.current
      }
    }
    if (!user || user.expired) {
      setExpired(true)
      throw new ApiError(401, 'Your session has expired. Sign in again.')
    }
    return user.access_token
  }, [um])

  const api = useMemo(() => createApi(getToken), [getToken])

  useEffect(() => {
    const loaded = (user: User) => setState((s) => (s.kind === 'signed-in' ? { ...s, user } : s))
    um.events.addUserLoaded(loaded)
    return () => um.events.removeUserLoaded(loaded)
  }, [um])

  useEffect(() => {
    if (started.current) return // StrictMode runs effects twice; a code is single-use
    started.current = true
    void (async () => {
      const path = window.location.pathname
      if (path === '/signed-out') {
        setState({ kind: 'signed-out' })
        return
      }
      let user: User | null
      if (path === '/callback') {
        user = await um.signinRedirectCallback()
        navigate(safeReturnTo(user.state), { replace: true }) // also drops the code from the URL
      } else {
        user = await um.getUser()
        if (!user || user.expired) {
          await um.signinRedirect({ state: { returnTo: path + window.location.search } })
          return
        }
      }
      setState({ kind: 'signed-in', user, me: await api.me() })
    })().catch((e: unknown) => setState({ kind: 'error', message: errorText(e) }))
  }, [um, api, navigate])

  const signOut = useCallback(() => {
    void (async () => {
      const user = await um.getUser()
      try {
        await um.signoutRedirect({ id_token_hint: user?.id_token })
      } catch {
        // No end_session_endpoint at the IdP: forget the tokens here at least.
        await um.removeUser()
        window.location.assign('/signed-out')
      }
    })()
  }, [um])

  if (state.kind === 'loading') return <Splash>Signing in…</Splash>
  if (state.kind === 'signed-out' || location.pathname === '/signed-out') {
    return (
      <Splash>
        <p>You are signed out.</p>
        <button className="primary" onClick={() => um.signinRedirect({ state: { returnTo: '/' } })}>
          Sign in
        </button>
      </Splash>
    )
  }
  if (state.kind === 'error') {
    return (
      <Splash>
        <p role="alert" className="error">
          Sign-in failed: {state.message}
        </p>
        <button className="primary" onClick={() => um.signinRedirect({ state: { returnTo: '/' } })}>
          Try again
        </button>
      </Splash>
    )
  }

  const { user, me } = state
  const session: Session = {
    user,
    me,
    api,
    name: String(user.profile.name ?? user.profile.preferred_username ?? me.subject),
    isAdmin: me.roles.includes('admin'),
    canManageOwnKeys: me.roles.includes('user') && me.self_service_clients.length > 0,
    expired,
    signIn,
    signOut,
  }
  return <SessionContext.Provider value={session}>{children}</SessionContext.Provider>
}

function Splash({ children }: { children: ReactNode }) {
  return (
    <main className="splash">
      <h1>LLM gateway portal</h1>
      {children}
    </main>
  )
}

export function errorText(e: unknown): string {
  if (e instanceof Error) return e.message
  return String(e)
}
