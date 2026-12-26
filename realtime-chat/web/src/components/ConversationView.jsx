import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { formatMessageReceipt } from '../ws'
import Avatar from './Avatar'

function formatMessageTime(isoString) {
  if (!isoString) return ''
  try {
    return new Intl.DateTimeFormat(undefined, {
      hour: '2-digit',
      minute: '2-digit',
    }).format(new Date(isoString))
  } catch {
    return ''
  }
}

export default function ConversationView({
  currentUser,
  conversation,
  messages,
  typingLabel = '',
  hasMoreOlder = false,
  isLoadingOlder = false,
  onLoadOlder,
  onAddMember,
  onRemoveMember,
  onTypingChange,
  sendError,
  onClearError,
  onSendMessage,
}) {
  const [draft, setDraft] = useState('')
  const [showMembers, setShowMembers] = useState(false)
  const [newMemberUsername, setNewMemberUsername] = useState('')
  const [isMutatingMembers, setIsMutatingMembers] = useState(false)

  const historyRef = useRef(null)
  const endRef = useRef(null)
  const prevTailKeyRef = useRef(null)
  const prependAnchorRef = useRef(null)
  const isTypingSentRef = useRef(false)
  const lastTypingSentAtRef = useRef(0)
  const stopTypingTimerRef = useRef(null)
  const onTypingChangeRef = useRef(onTypingChange)

  useEffect(() => {
    onTypingChangeRef.current = onTypingChange
  }, [onTypingChange])

  useEffect(() => {
    return () => {
      if (stopTypingTimerRef.current) {
        clearTimeout(stopTypingTimerRef.current)
        stopTypingTimerRef.current = null
      }
      if (isTypingSentRef.current) {
        isTypingSentRef.current = false
        onTypingChangeRef.current?.(false)
      }
    }
  }, [])

  function stopLocalTyping() {
    if (stopTypingTimerRef.current) {
      clearTimeout(stopTypingTimerRef.current)
      stopTypingTimerRef.current = null
    }
    if (isTypingSentRef.current) {
      isTypingSentRef.current = false
      lastTypingSentAtRef.current = 0
      onTypingChange?.(false)
    }
  }

  function handleDraftChange(e) {
    const nextVal = e.target.value
    setDraft(nextVal)
    if (sendError) onClearError?.()

    if (!nextVal.trim()) {
      stopLocalTyping()
      return
    }

    const now = Date.now()
    if (!isTypingSentRef.current || now - lastTypingSentAtRef.current >= 2000) {
      isTypingSentRef.current = true
      lastTypingSentAtRef.current = now
      onTypingChange?.(true)
    }

    if (stopTypingTimerRef.current) {
      clearTimeout(stopTypingTimerRef.current)
    }
    stopTypingTimerRef.current = setTimeout(() => {
      stopTypingTimerRef.current = null
      if (isTypingSentRef.current) {
        isTypingSentRef.current = false
        lastTypingSentAtRef.current = 0
        onTypingChangeRef.current?.(false)
      }
    }, 2500)
  }

  const lastMsg = messages.at(-1)
  const tailKey = lastMsg ? lastMsg.client_msg_id || `id-${lastMsg.id}` : 'empty'

  useLayoutEffect(() => {
    const el = historyRef.current
    const anchor = prependAnchorRef.current
    if (el && anchor !== null) {
      const delta = el.scrollHeight - anchor.scrollHeight
      el.scrollTop = anchor.scrollTop + delta
      prependAnchorRef.current = null
    }
  }, [messages])

  useEffect(() => {
    if (prevTailKeyRef.current !== tailKey) {
      prevTailKeyRef.current = tailKey
      endRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' })
    }
  }, [tailKey])

  function triggerLoadOlder() {
    if (isLoadingOlder || !hasMoreOlder || !onLoadOlder) return
    const el = historyRef.current
    if (el) {
      prependAnchorRef.current = {
        scrollHeight: el.scrollHeight,
        scrollTop: el.scrollTop,
      }
    }
    onLoadOlder()
  }

  function handleSend(e) {
    e.preventDefault()
    const content = draft.trim()
    if (!content) return

    stopLocalTyping()
    onSendMessage(content)
    setDraft('')
  }

  async function handleAddMemberSubmit(e) {
    e.preventDefault()
    const username = newMemberUsername.trim()
    if (!username || !onAddMember) return
    setIsMutatingMembers(true)
    try {
      await onAddMember(username)
      setNewMemberUsername('')
    } finally {
      setIsMutatingMembers(false)
    }
  }

  async function handleRemoveClick(memberUserId) {
    if (!onRemoveMember) return
    setIsMutatingMembers(true)
    try {
      await onRemoveMember(memberUserId)
    } finally {
      setIsMutatingMembers(false)
    }
  }

  const isGroup = Boolean(conversation.is_group)
  const partner = conversation.other_user
  const members = conversation.members || []
  const onlineMemberCount = members.filter(
    (m) => m.user_id === currentUser.id || m.online
  ).length
  const displayTitle = isGroup
    ? conversation.name || `Group #${conversation.id}`
    : partner?.username || 'Conversation'

  return (
    <div className="conversation-screen">
      <header className="conversation-header">
        <div className="conversation-partner">
          <Avatar
            username={displayTitle}
            avatarUrl={isGroup ? '' : partner?.avatar_url}
            size="md"
            online={isGroup ? undefined : Boolean(partner?.online)}
          />
          <div>
            <h2 className="conversation-title">{displayTitle}</h2>
            <span className="field-hint">
              {isGroup
                ? `Group #${conversation.id} · ${members.length} members · ${onlineMemberCount} online`
                : `${partner?.online ? 'Online' : 'Offline'} · Conversation #${conversation.id} · User #${partner?.id}`}
            </span>
          </div>
        </div>

        {isGroup && (
          <button
            type="button"
            className="btn-secondary"
            aria-expanded={showMembers}
            onClick={() => setShowMembers((prev) => !prev)}
          >
            Members ({members.length})
          </button>
        )}
      </header>

      {isGroup && showMembers && (
        <section className="group-members-panel" aria-label="Group members">
          <ul className="group-members-list">
            {members.map((m) => (
              <li key={m.user_id} className="group-member-row">
                <div className="group-member-info">
                  <Avatar
                    username={m.username}
                    avatarUrl={m.avatar_url}
                    size="sm"
                    online={m.user_id === currentUser.id ? true : Boolean(m.online)}
                  />
                  <span className="user-list-name">
                    {m.username}
                    {m.user_id === currentUser.id ? ' (you)' : ''}
                  </span>
                  <span className="field-hint">
                    {m.user_id === currentUser.id || m.online ? 'Online' : 'Offline'} &middot; Read #{m.last_read_seq ?? 0} &middot; Delivered #{m.last_delivered_seq ?? 0}
                  </span>
                </div>
                {members.length > 1 && (
                  <button
                    type="button"
                    className="btn-link danger-link"
                    disabled={isMutatingMembers}
                    onClick={() => handleRemoveClick(m.user_id)}
                  >
                    {m.user_id === currentUser.id ? 'Leave' : 'Remove'}
                  </button>
                )}
              </li>
            ))}
          </ul>

          <form className="group-add-member-form" onSubmit={handleAddMemberSubmit}>
            <label htmlFor="add-group-member-input" className="visually-hidden">
              Add member by username
            </label>
            <input
              id="add-group-member-input"
              type="text"
              value={newMemberUsername}
              onChange={(e) => setNewMemberUsername(e.target.value)}
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              placeholder="Add member by username…"
              required
            />
            <button
              type="submit"
              className="btn-secondary search-btn"
              disabled={isMutatingMembers}
            >
              Add member
            </button>
          </form>
        </section>
      )}

      {sendError && (
        <div className="banner banner-error conversation-banner" role="alert">
          {sendError}
        </div>
      )}

      <div
        ref={historyRef}
        className="message-history"
        role="log"
        aria-live="polite"
        aria-label={`Message history for ${displayTitle}`}
      >
        {hasMoreOlder && (
          <div className="history-pagination-bar">
            <button
              type="button"
              className="btn-secondary load-older-btn"
              onClick={triggerLoadOlder}
              disabled={isLoadingOlder}
            >
              {isLoadingOlder ? 'Loading older messages…' : 'Load older messages'}
            </button>
          </div>
        )}

        {messages.length === 0 ? (
          <div className="empty-conversation">
            <p>No messages in this conversation yet.</p>
            <p className="field-hint">Send the first message below!</p>
          </div>
        ) : (
          messages.map((msg) => {
            const isOwn = msg.sender_id === currentUser.id
            const key = msg.client_msg_id || `id-${msg.id}`
            const receiptText = formatMessageReceipt(msg, conversation, currentUser.id)
            return (
              <article
                key={key}
                className={`message-row ${isOwn ? 'message-own' : 'message-other'} ${
                  msg.pending ? 'message-pending' : ''
                }`}
              >
                <div className="message-stack">
                  <div className="message-bubble">
                    <div className="message-meta">
                      <span className="message-sender">
                        {isOwn ? 'You' : msg.sender_username}
                      </span>
                      <span className="message-time">
                        {msg.pending ? (
                          'Sending…'
                        ) : (
                          <time dateTime={msg.created_at}>
                            {formatMessageTime(msg.created_at)}
                          </time>
                        )}
                      </span>
                    </div>
                    <p className="message-content">{msg.content}</p>
                  </div>
                  {receiptText && (
                    <span className="message-receipt" aria-label={`Receipt: ${receiptText}`}>
                      {receiptText}
                    </span>
                  )}
                </div>
              </article>
            )
          })
        )}
        <div ref={endRef} />
      </div>

      {typingLabel && (
        <div className="typing-indicator-bar" aria-live="off">
          <span className="typing-dots" aria-hidden="true">
            <span />
            <span />
            <span />
          </span>
          <span>{typingLabel}</span>
        </div>
      )}

      <form
        method="post"
        action={`/conversations/${conversation.id}/messages`}
        onSubmit={handleSend}
        className="message-composer"
      >
        <label htmlFor="message-content-input" className="visually-hidden">
          Message {displayTitle}
        </label>
        <input
          id="message-content-input"
          name="content"
          type="text"
          value={draft}
          onChange={handleDraftChange}
          enterKeyHint="send"
          maxLength={4000}
          placeholder={`Message ${displayTitle}…`}
          required
        />
        <button type="submit" className="btn-primary send-btn">
          Send
        </button>
      </form>
    </div>
  )
}
