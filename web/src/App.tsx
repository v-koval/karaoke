import { useState } from 'react'
import { createBrowserRouter, Navigate, NavLink, Outlet, RouterProvider, type RouteObject } from 'react-router-dom'
import { AuthProvider, useAuth } from './auth/AuthProvider'
import { LoginPage } from './auth/LoginPage'
import { PasswordChangePage } from './auth/PasswordChangePage'
import { PasswordGate } from './auth/PasswordGate'
import { RequireStaff } from './auth/RequireStaff'
import { RequireUser } from './auth/RequireUser'
import { EditorPage } from './editor/EditorPage'
import { PackagePlayerPage } from './packages/KaraokePlayer'
import { PackagesPage } from './packages/PackagesPage'
import { ProductionPage } from './productions/ProductionPage'
import { ProductionsPage } from './productions/ProductionsPage'
import { UploadPage } from './productions/UploadPage'

// Task 11 adds the route. Preloading the page packages its local Worker/WASM
// assets now without mounting /register or starting a worker.
void import('./auth/RegisterPage')

function Shell() {
  const { state, logout } = useAuth()
  const [logoutError, setLogoutError] = useState(false)
  const email = state.status === 'authenticated' ? state.user.email : ''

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
          <NavLink to="/productions" end>
            Постановки
          </NavLink>
          <NavLink to="/productions/new">Новая постановка</NavLink>
          <NavLink to="/packages" end>
            Пакеты
          </NavLink>
        </nav>
        <div className="account">
          <span className="user-email" title={email}>
            {email}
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
        path: '/account/password',
        element: (
          <RequireUser>
            <PasswordChangePage />
          </RequireUser>
        ),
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
      { path: '/', element: <Navigate to="/productions" replace /> },
      { path: '*', element: <p className="page">Страница не найдена.</p> },
    ],
  },
]

export function App() {
  const [router] = useState(() => createBrowserRouter(routes))
  return <RouterProvider router={router} />
}
