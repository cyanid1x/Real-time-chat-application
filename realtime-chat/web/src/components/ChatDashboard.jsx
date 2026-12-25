import { useCallback, useEffect, useState } from 'react'
import { listConversations, openOrCreateConversation } from '../api'
import UserSearch from './UserSearch'
import ConversationView from './ConversationView'
import Avatar from './Avatar'

export default function ChatDashboard({ user, token }) {
  const [conversations, setConversations] = useState([])
  const [activeConversation, setActiveConversation] = useState(null)
  const [initialMessages, setInitialMessages] = useState([])
  const [openRevision, setOpenRevision] = useState(0)
  const [isOpening, setIsOpening] = useState(false)
  const [error, setError] = useState('')

  const refreshConversations = useCallback(async () => {
    try {
      const data = await listConversations(token)
      setConversations(data.conversations || [])
    } catch {
      // Keep existing sidebar state if refresh fails transiently
    }
  }, [token])

  useEffect(() => {
    let active = true
    async function loadInitial() {
      try {
        const data = await listConversations(token)
        if (active) {
          setConversations(data.conversations || [])
        }
      } catch {
        // Keep existing sidebar state if initial fetch fails transiently
      }
    }
    loadInitial()
    return () => {
      active = false
    }
  }, [token])

  async function handleOpenUserConversation(targetUser) {
    if (!targetUser?.id) return
    setIsOpening(true)
    setError('')
    try {
      const data = await openOrCreateConversation(token, targetUser.id)
      setActiveConversation(data.conversation)
      setInitialMessages(data.messages || [])
      setOpenRevision((rev) => rev + 1)
      refreshConversations()
    } catch (err) {
      setError(err.message)
    } finally {
      setIsOpening(false)
    }
  }

  return (
    <section className="dashboard-shell" aria-label="Chat dashboard">
      <div className="chat-layout">
        <aside className="chat-sidebar" aria-label="Search and conversations">
          <UserSearch
            token={token}
            activeTargetUserId={activeConversation?.other_user?.id}
            onSelectUser={handleOpenUserConversation}
          />

          <div className="recent-conversations">
            <h3 className="sidebar-section-title">
              Your conversations ({conversations.length})
            </h3>
            {conversations.length === 0 ? (
              <p className="empty-hint">
                No conversations yet. Search for a username above and click to start chatting.
              </p>
            ) : (
              <ul className="user-list">
                {conversations.map((conv) => {
                  const partner = conv.other_user
                  const isSelected = activeConversation?.id === conv.id
                  return (
                    <li key={conv.id}>
                      <button
                        type="button"
                        className={`user-list-btn ${isSelected ? 'selected' : ''}`}
                        onClick={() => handleOpenUserConversation(partner)}
                      >
                        <Avatar
                          username={partner?.username}
                          avatarUrl={partner?.avatar_url}
                          size="md"
                        />
                        <span className="user-list-meta">
                          <span className="user-list-name">{partner?.username}</span>
                          <span className="user-list-id">
                            {conv.last_message
                              ? conv.last_message.content
                              : 'No messages yet'}
                          </span>
                        </span>
                      </button>
                    </li>
                  )
                })}
              </ul>
            )}
          </div>
        </aside>

        <div className="chat-panel">
          {error && (
            <div className="banner banner-error conversation-banner" role="alert">
              {error}
            </div>
          )}

          {isOpening && !activeConversation ? (
            <div className="chat-placeholder" role="status">
              <p>Opening conversation…</p>
            </div>
          ) : activeConversation ? (
            <ConversationView
              key={`${activeConversation.id}-${openRevision}`}
              token={token}
              currentUser={user}
              conversation={activeConversation}
              initialMessages={initialMessages}
              onMessageSent={() => refreshConversations()}
            />
          ) : (
            <div className="chat-placeholder">
              <h1 id="dashboard-heading">Welcome, {user.username}!</h1>
              <p className="auth-subtitle">
                Search for a user by username on the left and click their name to open or start a one-to-one conversation.
              </p>
            </div>
          )}
        </div>
      </div>
    </section>
  )
}
