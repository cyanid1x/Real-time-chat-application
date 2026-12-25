import { useEffect, useState } from 'react'
import { setOnUnauthorized } from './api'
import RegisterPage from './components/RegisterPage'
import LoginPage from './components/LoginPage'
import ChatDashboard from './components/ChatDashboard'
import ProfilePage from './components/ProfilePage'
import Avatar from './components/Avatar'
import './App.css'

const SESSION_STORAGE_KEY = 'realtime_chat_session'

function loadSavedSession() {
  try {
    const raw = localStorage.getItem(SESSION_STORAGE_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw)
    if (parsed?.token && parsed?.user?.id) return parsed
    return null
  } catch {
    return null
  }
}

export default function App() {
  const [session, setSession] = useState(() => loadSavedSession())
  const [authMode, setAuthMode] = useState('login')
  const [activeView, setActiveView] = useState('chat')
  const [prefillUsername, setPrefillUsername] = useState('')
  const [registrationNotice, setRegistrationNotice] = useState('')

  function handleRegistered(user) {
    setPrefillUsername(user.username)
    setRegistrationNotice(`Account "${user.username}" created. Sign in below to open your dashboard.`)
    setAuthMode('login')
  }

  function handleLoggedIn(nextSession) {
    localStorage.setItem(SESSION_STORAGE_KEY, JSON.stringify(nextSession))
    setSession(nextSession)
    setActiveView('chat')
    setRegistrationNotice('')
  }

  function handleProfileUpdated(updatedUser) {
    setSession((prev) => {
      if (!prev) return prev
      const next = { ...prev, user: updatedUser }
      localStorage.setItem(SESSION_STORAGE_KEY, JSON.stringify(next))
      return next
    })
  }

  function handleLogout() {
    localStorage.removeItem(SESSION_STORAGE_KEY)
    setSession(null)
    setAuthMode('login')
    setActiveView('chat')
  }

  useEffect(() => {
    setOnUnauthorized(() => {
      localStorage.removeItem(SESSION_STORAGE_KEY)
      setSession(null)
      setAuthMode('login')
      setActiveView('chat')
      setRegistrationNotice('Your session expired. Please sign in again.')
    })
    return () => setOnUnauthorized(null)
  }, [])

  return (
    <div className="app-shell">
      <header className="topbar">
        <div className="brand">
          <span className="brand-dot" aria-hidden="true" />
          <span>Real-Time Chat</span>
        </div>

        <nav className="topbar-nav" aria-label="Primary">
          {session ? (
            <>
              <button
                type="button"
                className="btn-secondary"
                aria-current={activeView === 'chat' ? 'page' : undefined}
                onClick={() => setActiveView('chat')}
              >
                Chat
              </button>
              <button
                type="button"
                className="btn-secondary btn-user-chip"
                aria-current={activeView === 'profile' ? 'page' : undefined}
                onClick={() => setActiveView('profile')}
              >
                <Avatar
                  username={session.user.username}
                  avatarUrl={session.user.avatar_url}
                  size="sm"
                />
                <span>Profile ({session.user.username})</span>
              </button>
              <button type="button" className="btn-secondary" onClick={handleLogout}>
                Sign out
              </button>
            </>
          ) : (
            <>
              <button
                type="button"
                className="btn-secondary"
                aria-current={authMode === 'login' ? 'page' : undefined}
                onClick={() => setAuthMode('login')}
              >
                Sign in
              </button>
              <button
                type="button"
                className="btn-secondary"
                aria-current={authMode === 'register' ? 'page' : undefined}
                onClick={() => {
                  setRegistrationNotice('')
                  setAuthMode('register')
                }}
              >
                Create account
              </button>
            </>
          )}
        </nav>
      </header>

      <main className="app-main" style={{ display: 'flex', flex: 1 }}>
        {session ? (
          activeView === 'profile' ? (
            <ProfilePage
              token={session.token}
              initialUser={session.user}
              onProfileUpdated={handleProfileUpdated}
            />
          ) : (
            <ChatDashboard user={session.user} token={session.token} />
          )
        ) : authMode === 'register' ? (
          <RegisterPage
            onRegistered={handleRegistered}
            onSwitchToLogin={() => setAuthMode('login')}
          />
        ) : (
          <LoginPage
            key={prefillUsername}
            initialUsername={prefillUsername}
            statusBanner={registrationNotice}
            onLoggedIn={handleLoggedIn}
            onSwitchToRegister={() => {
              setRegistrationNotice('')
              setAuthMode('register')
            }}
          />
        )}
      </main>
    </div>
  )
}
