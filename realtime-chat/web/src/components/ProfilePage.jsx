import { useEffect, useState } from 'react'
import { fetchProfile, updateProfileAvatar } from '../api'
import Avatar from './Avatar'

export default function ProfilePage({ token, initialUser, onProfileUpdated }) {
  const [profile, setProfile] = useState(initialUser)
  const [avatarInput, setAvatarInput] = useState(initialUser?.avatar_url || '')
  const [isLoading, setIsLoading] = useState(true)
  const [isSaving, setIsSaving] = useState(false)
  const [error, setError] = useState('')
  const [statusMsg, setStatusMsg] = useState('')

  useEffect(() => {
    let active = true
    async function load() {
      setIsLoading(true)
      setError('')
      try {
        const data = await fetchProfile(token)
        if (!active) return
        setProfile(data.user)
        setAvatarInput(data.user.avatar_url || '')
      } catch (err) {
        if (active) setError(err.message)
      } finally {
        if (active) setIsLoading(false)
      }
    }
    load()
    return () => {
      active = false
    }
  }, [token])

  async function handleSaveAvatar(e) {
    e.preventDefault()
    setError('')
    setStatusMsg('')
    setIsSaving(true)
    try {
      const data = await updateProfileAvatar(token, avatarInput.trim())
      setProfile(data.user)
      setAvatarInput(data.user.avatar_url || '')
      setStatusMsg('Profile picture updated.')
      onProfileUpdated?.(data.user)
    } catch (err) {
      setError(err.message)
    } finally {
      setIsSaving(false)
    }
  }

  return (
    <section className="profile-shell" aria-labelledby="profile-heading">
      <div className="profile-card">
        <header className="profile-header">
          <Avatar
            username={profile?.username}
            avatarUrl={profile?.avatar_url}
            size="lg"
          />
          <div>
            <h1 id="profile-heading">{profile?.username || 'User Profile'}</h1>
            <p className="auth-subtitle">
              {isLoading ? 'Refreshing profile from server…' : 'Your account details'}
            </p>
          </div>
        </header>

        {error && (
          <div className="banner banner-error" role="alert">
            {error}
          </div>
        )}
        {statusMsg && (
          <div className="banner banner-success" role="status" aria-live="polite">
            {statusMsg}
          </div>
        )}

        <dl className="profile-details">
          <div className="profile-row">
            <dt>User ID</dt>
            <dd className="mono-value">#{profile?.id}</dd>
          </div>
          <div className="profile-row">
            <dt>Username</dt>
            <dd>{profile?.username}</dd>
          </div>
          <div className="profile-row">
            <dt>Profile picture</dt>
            <dd>{profile?.avatar_url ? 'Custom image URL configured' : 'Using default initials avatar'}</dd>
          </div>
        </dl>

        <form className="profile-avatar-form" method="post" action="/profile" onSubmit={handleSaveAvatar}>
          <div className="form-group">
            <label htmlFor="profile-avatar-url">Profile picture URL (optional)</label>
            <input
              id="profile-avatar-url"
              name="avatar_url"
              type="url"
              value={avatarInput}
              onChange={(e) => {
                setAvatarInput(e.target.value)
                setError('')
                setStatusMsg('')
              }}
              autoComplete="photo"
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              enterKeyHint="done"
              aria-describedby="profile-avatar-hint"
            />
            <span id="profile-avatar-hint" className="field-hint">
              Enter an https:// image URL, or leave blank to use your initials badge.
            </span>
          </div>
          <button type="submit" className="btn-primary" disabled={isSaving}>
            {isSaving ? 'Saving…' : 'Save profile picture'}
          </button>
        </form>
      </div>
    </section>
  )
}
