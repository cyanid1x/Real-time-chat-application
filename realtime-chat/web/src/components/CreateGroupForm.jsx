import { useCallback, useEffect, useRef, useState } from 'react'
import { createGroupConversation, searchUsers } from '../api'

export default function CreateGroupForm({ token, onCreated, onCancel }) {
  const [name, setName] = useState('')
  const [memberQuery, setMemberQuery] = useState('')
  const [searchResults, setSearchResults] = useState([])
  const [selectedMembers, setSelectedMembers] = useState([])
  const [isSearching, setIsSearching] = useState(false)
  const [isCreating, setIsCreating] = useState(false)
  const [error, setError] = useState('')
  const latestSearchId = useRef(0)

  const runMemberSearch = useCallback(
    async (rawTerm) => {
      const term = rawTerm.trim()
      if (!term) return
      const reqId = ++latestSearchId.current
      setIsSearching(true)
      setError('')
      try {
        const data = await searchUsers(token, term)
        if (reqId === latestSearchId.current) {
          setSearchResults(data.users || [])
        }
      } catch (err) {
        if (reqId === latestSearchId.current) {
          setError(err.message)
        }
      } finally {
        if (reqId === latestSearchId.current) {
          setIsSearching(false)
        }
      }
    },
    [token]
  )

  useEffect(() => {
    const trimmed = memberQuery.trim()
    if (!trimmed) return undefined
    const timer = setTimeout(() => {
      runMemberSearch(trimmed)
    }, 250)
    return () => clearTimeout(timer)
  }, [memberQuery, runMemberSearch])

  function handleMemberQueryChange(e) {
    const val = e.target.value
    setMemberQuery(val)
    if (!val.trim()) {
      latestSearchId.current += 1
      setIsSearching(false)
      setSearchResults([])
    }
  }

  function handleMemberQueryKeyDown(e) {
    // Pressing Enter inside the member search field triggers search instead of submitting Create Group.
    if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
      e.preventDefault()
      runMemberSearch(memberQuery)
    }
  }

  function toggleMember(user) {
    setSelectedMembers((prev) =>
      prev.some((m) => m.id === user.id)
        ? prev.filter((m) => m.id !== user.id)
        : [...prev, user]
    )
  }

  async function handleCreateGroup(e) {
    e.preventDefault()
    const trimmedName = name.trim()
    if (!trimmedName) {
      setError('Please enter a group name.')
      return
    }
    if (selectedMembers.length === 0) {
      setError('Select at least one other member for the group.')
      return
    }

    setIsCreating(true)
    setError('')
    try {
      const data = await createGroupConversation(token, {
        name: trimmedName,
        memberIds: selectedMembers.map((m) => m.id),
      })
      onCreated(data)
    } catch (err) {
      setError(err.message)
    } finally {
      setIsCreating(false)
    }
  }

  return (
    <div className="group-creator-card">
      <div className="label-row">
        <h3 className="sidebar-section-title" style={{ margin: 0 }}>
          New group chat
        </h3>
        <button type="button" className="btn-link" onClick={onCancel}>
          Cancel
        </button>
      </div>

      {error && (
        <div className="banner banner-error" role="alert">
          {error}
        </div>
      )}

      <form method="post" action="/conversations" onSubmit={handleCreateGroup}>
        <div className="form-group">
          <label htmlFor="group-name-input">Group name</label>
          <input
            id="group-name-input"
            name="name"
            type="text"
            value={name}
            onChange={(e) => {
              setName(e.target.value)
              if (error) setError('')
            }}
            maxLength={100}
            required
          />
        </div>

        <div className="form-group">
          <label htmlFor="group-member-search">Add members</label>
          <div className="search-input-row">
            <input
              id="group-member-search"
              type="search"
              value={memberQuery}
              onChange={handleMemberQueryChange}
              onKeyDown={handleMemberQueryKeyDown}
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              enterKeyHint="search"
              placeholder="Search username…"
            />
            <button
              type="button"
              className="btn-secondary search-btn"
              onClick={() => runMemberSearch(memberQuery)}
              disabled={isSearching}
            >
              {isSearching ? '…' : 'Find'}
            </button>
          </div>
        </div>

        {selectedMembers.length > 0 && (
          <div className="chip-list" aria-label="Selected group members">
            {selectedMembers.map((m) => (
              <button
                key={m.id}
                type="button"
                className="member-chip"
                onClick={() => toggleMember(m)}
              >
                <span>{m.username}</span>
                <span aria-hidden="true">&times;</span>
              </button>
            ))}
          </div>
        )}

        {searchResults.length > 0 && (
          <ul className="user-list compact-user-list">
            {searchResults.map((u) => {
              const picked = selectedMembers.some((m) => m.id === u.id)
              return (
                <li key={u.id}>
                  <button
                    type="button"
                    className={`user-list-btn ${picked ? 'selected' : ''}`}
                    onClick={() => toggleMember(u)}
                  >
                    <span className="user-list-name">{u.username}</span>
                    <span className="user-list-id">{picked ? 'Added' : '+ Add'}</span>
                  </button>
                </li>
              )
            })}
          </ul>
        )}

        <button type="submit" className="btn-primary" disabled={isCreating}>
          {isCreating ? 'Creating group…' : 'Create group'}
        </button>
      </form>
    </div>
  )
}
