import { useCallback, useEffect, useRef, useState } from 'react'
import { searchUsers } from '../api'
import Avatar from './Avatar'

export default function UserSearch({
  token,
  onSelectUser,
  activeTargetUserId,
  presenceByUser = {},
}) {
  const [query, setQuery] = useState('')
  const [results, setResults] = useState([])
  const [hasSearched, setHasSearched] = useState(false)
  const [isSearching, setIsSearching] = useState(false)
  const [error, setError] = useState('')
  const latestReqId = useRef(0)

  const runSearch = useCallback(
    async (term) => {
      const trimmed = term.trim()
      if (!trimmed) return

      const reqId = ++latestReqId.current
      setIsSearching(true)
      setError('')
      try {
        const data = await searchUsers(token, trimmed)
        if (reqId !== latestReqId.current) return
        setResults(data.users || [])
        setHasSearched(true)
      } catch (err) {
        if (reqId !== latestReqId.current) return
        setError(err.message)
      } finally {
        if (reqId === latestReqId.current) {
          setIsSearching(false)
        }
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
      latestReqId.current += 1
      setIsSearching(false)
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
              {results.map((u) => {
                const isOnline =
                  typeof presenceByUser[u.id] === 'boolean'
                    ? presenceByUser[u.id]
                    : Boolean(u.online)
                return (
                  <li key={u.id}>
                    <button
                      type="button"
                      className={`user-list-btn ${activeTargetUserId === u.id ? 'selected' : ''}`}
                      onClick={() => onSelectUser?.({ ...u, online: isOnline })}
                    >
                      <Avatar
                        username={u.username}
                        avatarUrl={u.avatar_url}
                        size="md"
                        online={isOnline}
                      />
                      <span className="user-list-meta">
                        <span className="user-list-name">{u.username}</span>
                        <span className="user-list-id">
                          User #{u.id} &middot; {isOnline ? 'Online' : 'Offline'}
                        </span>
                      </span>
                    </button>
                  </li>
                )
              })}
            </ul>
          )}
        </div>
      )}
    </div>
  )
}
