import { useRef, useState } from 'react'
import { registerUser } from '../api'

function validateUsername(value) {
  const trimmed = value.trim()
  if (!trimmed) return 'Please enter a username.'
  if (trimmed.length < 3 || trimmed.length > 50) {
    return 'Username must be between 3 and 50 characters.'
  }
  if (/\s/.test(trimmed)) {
    return 'Username cannot contain spaces.'
  }
  return ''
}

function validatePassword(value) {
  if (!value) return 'Please enter a password.'
  if (value.length < 6) return 'Password must be at least 6 characters.'
  return ''
}

export default function RegisterPage({ onRegistered, onSwitchToLogin }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [fieldErrors, setFieldErrors] = useState({ username: '', password: '' })
  const [touched, setTouched] = useState({ username: false, password: false })
  const [serverError, setServerError] = useState('')
  const [successMsg, setSuccessMsg] = useState('')
  const [isSubmitting, setIsSubmitting] = useState(false)

  const usernameRef = useRef(null)
  const passwordRef = useRef(null)

  function handleUsernameChange(e) {
    const val = e.target.value
    setUsername(val)
    setServerError('')
    if (fieldErrors.username) {
      setFieldErrors((prev) => ({ ...prev, username: '' }))
    }
  }

  function handlePasswordChange(e) {
    const val = e.target.value
    setPassword(val)
    setServerError('')
    if (fieldErrors.password) {
      setFieldErrors((prev) => ({ ...prev, password: '' }))
    }
  }

  function handleBlur(field) {
    setTouched((prev) => ({ ...prev, [field]: true }))
    if (field === 'username' && username) {
      setFieldErrors((prev) => ({ ...prev, username: validateUsername(username) }))
    }
    if (field === 'password' && password) {
      setFieldErrors((prev) => ({ ...prev, password: validatePassword(password) }))
    }
  }

  async function handleSubmit(e) {
    e.preventDefault()
    setServerError('')
    setSuccessMsg('')

    const uErr = validateUsername(username)
    const pErr = validatePassword(password)
    setTouched({ username: true, password: true })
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
      const result = await registerUser({ username: username.trim(), password })
      setSuccessMsg(`Account "${result.user.username}" created!`)
      setUsername('')
      setPassword('')
      onRegistered?.(result.user)
    } catch (err) {
      setServerError(err.message)
    } finally {
      setIsSubmitting(false)
    }
  }

  return (
    <section className="auth-shell" aria-labelledby="register-heading">
      <div className="auth-card">
        <header className="auth-header">
          <h1 id="register-heading">Create your account</h1>
          <p className="auth-subtitle">Join Real-Time Chat to start messaging</p>
        </header>

        {serverError && (
          <div className="banner banner-error" role="alert">
            {serverError}
          </div>
        )}
        {successMsg && (
          <div className="banner banner-success" role="status" aria-live="polite">
            {successMsg}
          </div>
        )}

        <form method="post" action="/register" onSubmit={handleSubmit} noValidate>
          <div className="form-group">
            <label htmlFor="register-username">
              Username <span aria-hidden="true">*</span>
            </label>
            <input
              ref={usernameRef}
              id="register-username"
              name="username"
              type="text"
              value={username}
              onChange={handleUsernameChange}
              onBlur={() => handleBlur('username')}
              autoComplete="username"
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              enterKeyHint="next"
              minLength={3}
              maxLength={50}
              required
              aria-invalid={Boolean(touched.username && fieldErrors.username)}
              aria-describedby={
                touched.username && fieldErrors.username
                  ? 'register-username-hint register-username-error'
                  : 'register-username-hint'
              }
            />
            <span id="register-username-hint" className="field-hint">
              3–50 characters, no spaces.
            </span>
            {touched.username && fieldErrors.username && (
              <span id="register-username-error" className="field-error">
                {fieldErrors.username}
              </span>
            )}
          </div>

          <div className="form-group">
            <div className="label-row">
              <label htmlFor="register-password">
                Password <span aria-hidden="true">*</span>
              </label>
              <button
                type="button"
                className="btn-link"
                aria-pressed={showPassword}
                aria-describedby="register-toggle-warning"
                onClick={() => setShowPassword((prev) => !prev)}
              >
                {showPassword ? 'Hide password' : 'Show password'}
              </button>
              <span id="register-toggle-warning" className="visually-hidden">
                Warning: this displays your password on the screen.
              </span>
            </div>
            <input
              ref={passwordRef}
              id="register-password"
              name="password"
              type={showPassword ? 'text' : 'password'}
              value={password}
              onChange={handlePasswordChange}
              onBlur={() => handleBlur('password')}
              autoComplete="new-password"
              enterKeyHint="done"
              minLength={6}
              maxLength={128}
              required
              aria-invalid={Boolean(touched.password && fieldErrors.password)}
              aria-describedby={
                touched.password && fieldErrors.password
                  ? 'register-password-hint register-password-error'
                  : 'register-password-hint'
              }
            />
            <span id="register-password-hint" className="field-hint">
              At least 6 characters.
            </span>
            {touched.password && fieldErrors.password && (
              <span id="register-password-error" className="field-error">
                {fieldErrors.password}
              </span>
            )}
          </div>

          <button type="submit" className="btn-primary" disabled={isSubmitting}>
            {isSubmitting ? 'Creating account…' : 'Create account'}
          </button>
        </form>

        {onSwitchToLogin && (
          <p className="auth-footer">
            Already have an account?{' '}
            <button type="button" className="btn-link" onClick={onSwitchToLogin}>
              Sign in
            </button>
          </p>
        )}
      </div>
    </section>
  )
}
