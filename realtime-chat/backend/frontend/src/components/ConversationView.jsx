import { useEffect, useRef, useState } from 'react'
import { fetchConversationMessages, sendConversationMessage } from '../api'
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
  token,
  currentUser,
  conversation,
  initialMessages,
  onMessageSent,
}) {
  const [messages, setMessages] = useState(initialMessages || [])
  const [draft, setDraft] = useState('')
  const [isSending, setIsSending] = useState(false)
  const [error, setError] = useState('')
  const endRef = useRef(null)

  // Poll every 3 seconds so active chats stay synchronized with new messages
  useEffect(() => {
    let active = true
    const interval = setInterval(async () => {
      try {
        const data = await fetchConversationMessages(token, conversation.id)
        if (active && Array.isArray(data.messages)) {
          setMessages(data.messages)
        }
      } catch {
        // Ignore transient background poll errors
      }
    }, 3000)
    return () => {
      active = false
      clearInterval(interval)
    }
  }, [token, conversation.id])

  useEffect(() => {
    endRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' })
  }, [messages.length])

  async function handleSend(e) {
    e.preventDefault()
    const content = draft.trim()
    if (!content) return

    setIsSending(true)
    setError('')
    try {
      const data = await sendConversationMessage(token, conversation.id, content)
      setMessages((prev) => [...prev, data.message])
      setDraft('')
      onMessageSent?.(data.message)
    } catch (err) {
      setError(err.message)
    } finally {
      setIsSending(false)
    }
  }

  const partner = conversation.other_user

  return (
    <div className="conversation-screen">
      <header className="conversation-header">
        <div className="conversation-partner">
          <Avatar
            username={partner?.username}
            avatarUrl={partner?.avatar_url}
            size="md"
          />
          <div>
            <h2 className="conversation-title">{partner?.username || 'Conversation'}</h2>
            <span className="field-hint">
              Conversation #{conversation.id} &middot; User #{partner?.id}
            </span>
          </div>
        </div>
      </header>

      {error && (
        <div className="banner banner-error conversation-banner" role="alert">
          {error}
        </div>
      )}

      <div
        className="message-history"
        role="log"
        aria-live="polite"
        aria-label={`Message history with ${partner?.username || 'user'}`}
      >
        {messages.length === 0 ? (
          <div className="empty-conversation">
            <p>No messages in this conversation yet.</p>
            <p className="field-hint">Send the first message below!</p>
          </div>
        ) : (
          messages.map((msg) => {
            const isOwn = msg.sender_id === currentUser.id
            return (
              <article
                key={msg.id}
                className={`message-row ${isOwn ? 'message-own' : 'message-other'}`}
              >
                <div className="message-bubble">
                  <div className="message-meta">
                    <span className="message-sender">
                      {isOwn ? 'You' : msg.sender_username}
                    </span>
                    <time dateTime={msg.created_at} className="message-time">
                      {formatMessageTime(msg.created_at)}
                    </time>
                  </div>
                  <p className="message-content">{msg.content}</p>
                </div>
              </article>
            )
          })
        )}
        <div ref={endRef} />
      </div>

      <form
        method="post"
        action={`/conversations/${conversation.id}/messages`}
        onSubmit={handleSend}
        className="message-composer"
      >
        <label htmlFor="message-content-input" className="visually-hidden">
          Message to {partner?.username}
        </label>
        <input
          id="message-content-input"
          name="content"
          type="text"
          value={draft}
          onChange={(e) => {
            setDraft(e.target.value)
            if (error) setError('')
          }}
          enterKeyHint="send"
          maxLength={4000}
          placeholder={`Message ${partner?.username || ''}…`}
          required
        />
        <button type="submit" className="btn-primary send-btn" disabled={isSending}>
          {isSending ? 'Sending…' : 'Send'}
        </button>
      </form>
    </div>
  )
}
