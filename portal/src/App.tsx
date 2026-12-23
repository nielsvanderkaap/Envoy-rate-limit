import type { ReactNode } from 'react'
import { Navigate, NavLink, Outlet, Route, Routes } from 'react-router'
import { useSession } from './auth'
import { ClientDetail } from './pages/ClientDetail'
import { Clients } from './pages/Clients'
import { Models } from './pages/Models'
import { MyKeys } from './pages/MyKeys'

export function App() {
  return (
    <Routes>
      <Route element={<Layout />}>
        <Route index element={<Home />} />
        <Route path="keys" element={<RequireOwnKeys><MyKeys /></RequireOwnKeys>} />
        <Route path="admin/models" element={<RequireAdmin><Models /></RequireAdmin>} />
        <Route path="admin/clients" element={<RequireAdmin><Clients /></RequireAdmin>} />
        <Route path="admin/clients/:id" element={<RequireAdmin><ClientDetail /></RequireAdmin>} />
        <Route path="*" element={<p>This page doesn't exist.</p>} />
      </Route>
    </Routes>
  )
}

function Layout() {
  const { name, me, isAdmin, canManageOwnKeys, expired, signIn, signOut } = useSession()
  return (
    <>
      <header className="topbar">
        <span className="brand">LLM gateway</span>
        <nav aria-label="Main">
          {canManageOwnKeys && <NavLink to="/keys">My API keys</NavLink>}
          {isAdmin && <NavLink to="/admin/models">Models</NavLink>}
          {isAdmin && <NavLink to="/admin/clients">Client applications</NavLink>}
        </nav>
        <div className="user">
          <span title={`sub: ${me.subject}`}>{name}</span>
          {me.roles.map((r) => (
            <span key={r} className="badge badge-info">
              {r}
            </span>
          ))}
          <button className="small" onClick={signOut}>
            Sign out
          </button>
        </div>
      </header>
      {expired && (
        <div className="banner" role="alert">
          Your session has expired.{' '}
          <button className="small primary" onClick={signIn}>
            Sign in again
          </button>
        </div>
      )}
      <main className="content">
        <Outlet />
      </main>
    </>
  )
}

function Home() {
  const { me, isAdmin, canManageOwnKeys } = useSession()
  if (canManageOwnKeys) return <Navigate to="/keys" replace />
  if (isAdmin) return <Navigate to="/admin/models" replace />
  return <NoAccess roles={me.roles} />
}

function NoAccess({ roles }: { roles: string[] }) {
  return (
    <section>
      <h1>Nothing to manage yet</h1>
      {roles.includes('user') ? (
        <p>
          You have the user role, but no client application allows self-service API keys yet. Ask an administrator to allow it for the
          client application you need.
        </p>
      ) : (
        <p>
          To manage your own API keys you need the <strong>Gateway.User</strong> role; administrators need <strong>Gateway.Admin</strong>.
          Ask your administrator to assign one to you, then sign out and in again.
        </p>
      )}
    </section>
  )
}

function RequireAdmin({ children }: { children: ReactNode }) {
  const { isAdmin } = useSession()
  return isAdmin ? children : <p role="alert">This page is for administrators.</p>
}

function RequireOwnKeys({ children }: { children: ReactNode }) {
  const { me, canManageOwnKeys } = useSession()
  return canManageOwnKeys ? children : <NoAccess roles={me.roles} />
}
