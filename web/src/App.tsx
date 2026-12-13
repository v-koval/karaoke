import { lazy, Suspense, useState } from 'react'
import { createBrowserRouter, Navigate, NavLink, Outlet, RouterProvider, type RouteObject } from 'react-router-dom'
import { AdminParticipantsPage } from './admin/AdminParticipantsPage'
import { AuthProvider, useAuth } from './auth/AuthProvider'
import { defaultRouteFor, LoginPage } from './auth/LoginPage'
import { ThemeSwitch } from './theme'
import { PasswordChangePage } from './auth/PasswordChangePage'
import { PasswordGate } from './auth/PasswordGate'
import { RequireStaff } from './auth/RequireStaff'
import { RequireAdmin, RequireUser } from './auth/RequireUser'
import { CatalogPage } from './catalog/CatalogPage'
import { ParticipantPlayerPage } from './catalog/ParticipantPlayerPage'
import { EditorPage } from './editor/EditorPage'
import { PackagePlayerPage } from './packages/KaraokePlayer'
import { PackagesPage } from './packages/PackagesPage'
import { ProductionPage } from './productions/ProductionPage'
import { ProductionsPage } from './productions/ProductionsPage'
import { UploadPage } from './productions/UploadPage'

const RegisterPage = lazy(() => import('./auth/RegisterPage').then((module) => ({ default: module.RegisterPage })))

function Shell() {
  const { state, logout } = useAuth()
  const [logoutError, setLogoutError] = useState(false)
  const user = state.status === 'authenticated' ? state.user : null
  const email = user?.email ?? ''
  const participant = user?.role === 'participant'
  const staff = user?.role === 'admin' || user?.role === 'editor'
  const identity = participant ? email.split('@', 1)[0] : email

  const onLogout = async () => {
    setLogoutError(false)
    try {
      await logout()
    } catch {
      setLogoutError(true)
    }
  }

  return (
    <div className="shell">
      <a className="skip-link" href="#main">
        К содержимому
      </a>
      <header className="topbar">
        <span className="brand">Karaoke</span>
        <nav aria-label="Основная навигация">
          <NavLink to="/catalog" end>
            Каталог
          </NavLink>
          {staff && (
            <>
              <NavLink to="/productions" end>
                Постановки
              </NavLink>
              <NavLink to="/productions/new">Новая постановка</NavLink>
              <NavLink to="/packages" end>
                Пакеты
              </NavLink>
            </>
          )}
          {user?.role === 'admin' && <NavLink to="/admin/participants">Участники</NavLink>}
        </nav>
        <div className="account">
          <ThemeSwitch />
          <span className="user-email" title={identity}>
            {identity}
          </span>
          <button type="button" onClick={() => void onLogout()}>
            Выйти
          </button>
        </div>
      </header>
      {logoutError && (
        <p role="alert" className="banner">
          Не удалось выйти. Повторите попытку.
        </p>
      )}
      <main id="main" tabIndex={-1}>
        <Outlet />
      </main>
    </div>
  )
}

function HomeRedirect() {
  const { state } = useAuth()
  return <Navigate to={state.status === 'authenticated' ? defaultRouteFor(state.user) : '/login'} replace />
}

/**
 * The app's route tree. A data router (createBrowserRouter in the app,
 * createMemoryRouter in tests) is required: the editor blocks navigation
 * with useBlocker while it holds unsaved work.
 */
export const routes: RouteObject[] = [
  {
    element: (
      <AuthProvider>
        <Outlet />
      </AuthProvider>
    ),
    children: [
      { path: '/login', element: <LoginPage /> },
      {
        path: '/register',
        element: (
          <Suspense fallback={<p className="page muted" role="status">Загрузка…</p>}>
            <RegisterPage />
          </Suspense>
        ),
      },
      {
        path: '/account/password',
        element: (
          <RequireUser>
            <PasswordChangePage />
          </RequireUser>
        ),
      },
      {
        path: '/',
        element: (
          <PasswordGate>
            <RequireUser>
              <HomeRedirect />
            </RequireUser>
          </PasswordGate>
        ),
      },
      {
        path: '/catalog',
        element: (
          <PasswordGate>
            <RequireUser>
              <Shell />
            </RequireUser>
          </PasswordGate>
        ),
        children: [
          { index: true, element: <CatalogPage /> },
          { path: ':productionId', element: <ParticipantPlayerPage /> },
        ],
      },
      {
        element: (
          <PasswordGate>
            <RequireStaff>
              <Shell />
            </RequireStaff>
          </PasswordGate>
        ),
        children: [
          { path: '/productions', element: <ProductionsPage /> },
          { path: '/productions/new', element: <UploadPage /> },
          { path: '/productions/:id', element: <ProductionPage /> },
          { path: '/productions/:id/editor', element: <EditorPage /> },
          { path: '/packages', element: <PackagesPage /> },
          { path: '/packages/:id', element: <PackagePlayerPage /> },
        ],
      },
      {
        path: '/admin/participants',
        element: (
          <PasswordGate>
            <RequireUser>
              <RequireAdmin>
                <Shell />
              </RequireAdmin>
            </RequireUser>
          </PasswordGate>
        ),
        children: [{ index: true, element: <AdminParticipantsPage /> }],
      },
      { path: '*', element: <p className="page">Страница не найдена.</p> },
    ],
  },
]

export function App() {
  const [router] = useState(() => createBrowserRouter(routes))
  return <RouterProvider router={router} />
}
