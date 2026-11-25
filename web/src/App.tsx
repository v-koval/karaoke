import { useState } from 'react'
import { BrowserRouter, Navigate, NavLink, Outlet, Route, Routes } from 'react-router-dom'
import { AuthProvider, useAuth } from './auth/AuthProvider'
import { LoginPage } from './auth/LoginPage'
import { RequireStaff } from './auth/RequireStaff'
import { EditorPage } from './editor/EditorPage'
import { ProductionPage } from './productions/ProductionPage'
import { ProductionsPage } from './productions/ProductionsPage'
import { UploadPage } from './productions/UploadPage'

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

export function AppRoutes() {
  return (
    <Routes>
      <Route path="/login" element={<LoginPage />} />
      <Route
        element={
          <RequireStaff>
            <Shell />
          </RequireStaff>
        }
      >
        <Route path="/productions" element={<ProductionsPage />} />
        <Route path="/productions/new" element={<UploadPage />} />
        <Route path="/productions/:id" element={<ProductionPage />} />
        <Route path="/productions/:id/editor" element={<EditorPage />} />
      </Route>
      <Route path="/" element={<Navigate to="/productions" replace />} />
      <Route path="*" element={<p className="page">Страница не найдена.</p>} />
    </Routes>
  )
}

export function App() {
  return (
    <BrowserRouter>
      <AuthProvider>
        <AppRoutes />
      </AuthProvider>
    </BrowserRouter>
  )
}
