import { useCallback, useEffect, useState } from 'react'
import { searchUsers } from '../api'
import Avatar from './Avatar'

export default function UserSearch({ token, onSelectUser, activeTargetUserId }) {
  const [query, setQuery] = useState('')
  const [results, setResults] = useState([])
  const [hasSearched, setHasSearched] = useState(false)
  const [isSearching, setIsSearching] = useState(false)
  const [error, setError] = useState('')

  const runSearch = useCallback(
    async (term) => {
      const trimmed = term.trim()
      if (!trimmed) return

      setIsSearching(true)
      setError('')
      try {
        const data = await searchUsers(token, trimmed)
        setResults(data.users || [])
        setHasSearched(true)
      } catch (err) {
        setError(err.message)
      } finally {
        setIsSearching(false)
      }
    },
    [token]
  )

  useEffect(() => {
    const trimmed = query.trim()
    if (!trimmed) return undefined
    const timer = setTimeout(() => {
      runSearch(trimmed)
    }, 250)
    return () => clearTimeout(timer)
  }, [query, runSearch])

  function handleQueryChange(e) {
    const next = e.target.value
    setQuery(next)
    if (!next.trim()) {
      setResults([])
      setHasSearched(false)
      setError('')
    }
  }

  function handleSubmit(e) {
    e.preventDefault()
    if (!query.trim()) {
      setResults([])
      setHasSearched(false)
      setError('')
      return
    }
    runSearch(query)
  }

  return (
    <div className="user-search-box">
      <search>
        <form method="get" action="/users" onSubmit={handleSubmit} className="search-form">
          <label htmlFor="user-search-input">Find users</label>
          <div className="search-input-row">
            <input
              id="user-search-input"
              name="search"
              type="search"
              value={query}
              onChange={handleQueryChange}
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              enterKeyHint="search"
              maxLength={50}
              aria-describedby="user-search-hint"
            />
            <button type="submit" className="btn-secondary search-btn" disabled={isSearching}>
              {isSearching ? '…' : 'Search'}
            </button>
          </div>
          <span id="user-search-hint" className="field-hint">
            Type a username (e.g., alice) to start a conversation.
          </span>
        </form>
      </search>

      {error && (
        <div className="banner banner-error" role="alert">
          {error}
        </div>
      )}

      <div role="status" aria-live="polite" className="visually-hidden">
        {hasSearched ? `${results.length} matching users found` : ''}
      </div>

      {hasSearched && (
        <div className="search-results">
          <h3 className="sidebar-section-title">
            Search results ({results.length})
          </h3>
          {results.length === 0 ? (
            <p className="empty-hint">No users found matching &ldquo;{query.trim()}&rdquo;.</p>
          ) : (
            <ul className="user-list">
              {results.map((u) => (
                <li key={u.id}>
                  <button
                    type="button"
                    className={`user-list-btn ${activeTargetUserId === u.id ? 'selected' : ''}`}
                    onClick={() => onSelectUser?.(u)}
                  >
                    <Avatar username={u.username} avatarUrl={u.avatar_url} size="md" />
                    <span className="user-list-meta">
                      <span className="user-list-name">{u.username}</span>
                      <span className="user-list-id">User #{u.id}</span>
                    </span>
                  </button>
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </div>
  )
}
