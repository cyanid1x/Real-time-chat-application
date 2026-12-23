import { useRef, useState } from 'react'
import { loginUser } from '../api'

export default function LoginPage({
  initialUsername = '',
  statusBanner = '',
  onLoggedIn,
  onSwitchToRegister,
}) {
  const [username, setUsername] = useState(initialUsername)
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [fieldErrors, setFieldErrors] = useState({ username: '', password: '' })
  const [serverError, setServerError] = useState('')
  const [isSubmitting, setIsSubmitting] = useState(false)

  const usernameRef = useRef(null)
  const passwordRef = useRef(null)

  async function handleSubmit(e) {
    e.preventDefault()
    setServerError('')

    const trimmed = username.trim()
    const uErr = trimmed ? '' : 'Please enter your username.'
    const pErr = password ? '' : 'Please enter your password.'
    setFieldErrors({ username: uErr, password: pErr })

    if (uErr) {
      usernameRef.current?.focus()
      return
    }
    if (pErr) {
      passwordRef.current?.focus()
      return
    }

    setIsSubmitting(true)
    try {
      const result = await loginUser({ username: trimmed, password })
      onLoggedIn({ token: result.token, user: result.user })
    } catch (err) {
      setServerError(err.message)
    } finally {
      setIsSubmitting(false)
    }
  }

  return (
    <section className="auth-shell" aria-labelledby="login-heading">
      <div className="auth-card">
        <header className="auth-header">
          <h1 id="login-heading">Sign in</h1>
          <p className="auth-subtitle">Welcome back to Real-Time Chat</p>
        </header>

        {statusBanner && !serverError && (
          <div className="banner banner-success" role="status" aria-live="polite">
            {statusBanner}
          </div>
        )}
        {serverError && (
          <div className="banner banner-error" role="alert">
            {serverError}
          </div>
        )}

        <form method="post" action="/login" onSubmit={handleSubmit} noValidate>
          <div className="form-group">
            <label htmlFor="login-username">
              Username <span aria-hidden="true">*</span>
            </label>
            <input
              ref={usernameRef}
              id="login-username"
              name="username"
              type="text"
              value={username}
              onChange={(e) => {
                setUsername(e.target.value)
                setServerError('')
                if (fieldErrors.username) setFieldErrors((p) => ({ ...p, username: '' }))
              }}
              autoComplete="username"
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              enterKeyHint="next"
              required
              aria-invalid={Boolean(fieldErrors.username)}
              aria-describedby={fieldErrors.username ? 'login-username-error' : undefined}
            />
            {fieldErrors.username && (
              <span id="login-username-error" className="field-error">
                {fieldErrors.username}
              </span>
            )}
          </div>

          <div className="form-group">
            <div className="label-row">
              <label htmlFor="login-password">
                Password <span aria-hidden="true">*</span>
              </label>
              <button
                type="button"
                className="btn-link"
                aria-pressed={showPassword}
                aria-describedby="login-toggle-warning"
                onClick={() => setShowPassword((prev) => !prev)}
              >
                {showPassword ? 'Hide password' : 'Show password'}
              </button>
              <span id="login-toggle-warning" className="visually-hidden">
                Warning: this displays your password on the screen.
              </span>
            </div>
            <input
              ref={passwordRef}
              id="login-password"
              name="password"
              type={showPassword ? 'text' : 'password'}
              value={password}
              onChange={(e) => {
                setPassword(e.target.value)
                setServerError('')
                if (fieldErrors.password) setFieldErrors((p) => ({ ...p, password: '' }))
              }}
              autoComplete="current-password"
              enterKeyHint="done"
              required
              aria-invalid={Boolean(fieldErrors.password)}
              aria-describedby={fieldErrors.password ? 'login-password-error' : undefined}
            />
            {fieldErrors.password && (
              <span id="login-password-error" className="field-error">
                {fieldErrors.password}
              </span>
            )}
          </div>

          <button type="submit" className="btn-primary" disabled={isSubmitting}>
            {isSubmitting ? 'Signing in…' : 'Sign in'}
          </button>
        </form>

        <p className="auth-footer">
          Don&apos;t have an account?{' '}
          <button type="button" className="btn-link" onClick={onSwitchToRegister}>
            Create account
          </button>
        </p>
      </div>
    </section>
  )
}
