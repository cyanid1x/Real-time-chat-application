import { useEffect, useRef, useState } from 'react'
import {
  addGroupMember,
  fetchConversationMessages,
  listConversations,
  openConversationById,
  openOrCreateConversation,
  removeGroupMember,
} from '../api'
import {
  applyConversationUpdatedToList,
  applyMessageNewToConversations,
  applyPresenceToConversation,
  applyReceiptToConversation,
  connectChatSocket,
  formatTypingLabel,
  generateClientMsgId,
  maxSeenSeq,
  mergeConversationsSnapshot,
  mergeMembersMonotonic,
  normalizeConversationForViewer,
  reconcileIncomingMessage,
} from '../ws'
import UserSearch from './UserSearch'
import CreateGroupForm from './CreateGroupForm'
import ConversationView from './ConversationView'
import Avatar from './Avatar'

const PAGE_LIMIT = 50

export default function ChatDashboard({ user, token }) {
  const [conversations, setConversations] = useState([])
  const [activeConversation, setActiveConversation] = useState(null)
  const [activeMessages, setActiveMessages] = useState([])
  const [hasMoreOlder, setHasMoreOlder] = useState(false)
  const [isLoadingOlder, setIsLoadingOlder] = useState(false)
  const [showCreateGroup, setShowCreateGroup] = useState(false)
  const [wsStatus, setWsStatus] = useState('connecting')
  const [typingByConv, setTypingByConv] = useState({})
  const [presenceByUser, setPresenceByUser] = useState({})
  const [isOpening, setIsOpening] = useState(false)
  const [error, setError] = useState('')
  const [sendError, setSendError] = useState('')

  const socketRef = useRef(null)
  const activeConvRef = useRef(null)
  const userRef = useRef(user)
  const conversationsRef = useRef([])
  const lastSeenSeqByConvRef = useRef(new Map())
  const typingTimersRef = useRef(new Map())
  const latestOpenReqRef = useRef(0)

  function clearTypingEntry(conversationId, typingUserId) {
    if (!conversationId || !typingUserId) return
    const timerKey = `${conversationId}:${typingUserId}`
    const existingTimer = typingTimersRef.current.get(timerKey)
    if (existingTimer) {
      clearTimeout(existingTimer)
      typingTimersRef.current.delete(timerKey)
    }
    setTypingByConv((prev) => {
      const convTyping = prev[conversationId]
      if (!convTyping || !convTyping[typingUserId]) return prev
      const nextConvTyping = { ...convTyping }
      delete nextConvTyping[typingUserId]
      const next = { ...prev }
      if (Object.keys(nextConvTyping).length === 0) {
        delete next[conversationId]
      } else {
        next[conversationId] = nextConvTyping
      }
      return next
    })
  }

  function recordSeenSeq(conversationId, seq) {
    if (!conversationId || typeof seq !== 'number' || seq <= 0) return
    const prev = lastSeenSeqByConvRef.current.get(conversationId) ?? 0
    if (seq > prev) {
      lastSeenSeqByConvRef.current.set(conversationId, seq)
    }
  }

  function acknowledgeDeliveredForList(convList) {
    const sock = socketRef.current
    if (!sock || !Array.isArray(convList)) return
    for (const conv of convList) {
      const targetSeq = conv.last_seq ?? conv.last_message?.seq ?? 0
      if (targetSeq <= 0) continue
      const myMember = (conv.members || []).find((m) => m.user_id === user.id)
      const myDeliv = myMember?.last_delivered_seq ?? 0
      if (targetSeq > myDeliv) {
        sock.sendDelivered({ conversationId: conv.id, seq: targetSeq })
      }
    }
  }

  useEffect(() => {
    activeConvRef.current = activeConversation
  }, [activeConversation])

  useEffect(() => {
    userRef.current = user
  }, [user])

  useEffect(() => {
    conversationsRef.current = conversations
    if (wsStatus === 'connected') {
      acknowledgeDeliveredForList(conversations)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conversations, wsStatus])

  useEffect(() => {
    let active = true
    async function loadInitial() {
      try {
        const data = await listConversations(token)
        if (active) {
          const list = data.conversations || []
          setConversations((prev) => mergeConversationsSnapshot(prev, list, user.id))
          acknowledgeDeliveredForList(list)
        }
      } catch {
        // Keep existing sidebar state if initial fetch fails transiently
      }
    }
    loadInitial()
    return () => {
      active = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [token, user.id])

  useEffect(() => {
    const client = connectChatSocket({
      token,
      onStatusChange: (status) => {
        setWsStatus(status)
      },
      onEvent: (event) => {
        if (event.type === 'message.ack' && event.message) {
          const committed = event.message
          recordSeenSeq(committed.conversation_id, committed.seq)

          const openConv = activeConvRef.current
          if (openConv?.id === committed.conversation_id) {
            setActiveMessages((prev) => reconcileIncomingMessage(prev, committed))
          }
          const currentUser = userRef.current
          setConversations((prev) =>
            applyMessageNewToConversations(
              prev,
              {
                conversation:
                  openConv?.id === committed.conversation_id ? openConv : undefined,
                participants:
                  openConv?.id === committed.conversation_id && openConv.other_user
                    ? [currentUser, openConv.other_user]
                    : [currentUser],
                message: committed,
              },
              currentUser.id
            )
          )
          return
        }

        if (event.type === 'message.new' && event.message) {
          const msg = event.message
          const currentUserId = userRef.current.id
          clearTypingEntry(msg.conversation_id, msg.sender_id)
          setConversations((prev) =>
            applyMessageNewToConversations(prev, event, currentUserId)
          )

          const isViewingThisChat = activeConvRef.current?.id === msg.conversation_id
          if (isViewingThisChat) {
            recordSeenSeq(msg.conversation_id, msg.seq)
            setActiveMessages((prev) => reconcileIncomingMessage(prev, msg))
            setActiveConversation((prev) =>
              prev && prev.id === msg.conversation_id
                ? normalizeConversationForViewer(
                    {
                      ...prev,
                      last_seq: Math.max(prev.last_seq ?? 0, msg.seq),
                      members: mergeMembersMonotonic(
                        prev.members,
                        event.conversation?.members
                      ),
                    },
                    currentUserId
                  )
                : prev
            )
            if (msg.sender_id !== currentUserId) {
              client.sendRead({ conversationId: msg.conversation_id, seq: msg.seq })
            }
          } else if (msg.sender_id !== currentUserId) {
            client.sendDelivered({ conversationId: msg.conversation_id, seq: msg.seq })
          }
          return
        }

        if (event.type === 'receipt.updated') {
          setConversations((prev) =>
            prev.map((c) => applyReceiptToConversation(c, event))
          )
          setActiveConversation((prev) => applyReceiptToConversation(prev, event))
          return
        }

        if (event.type === 'presence.updated' && event.user_id) {
          setPresenceByUser((prev) => ({
            ...prev,
            [event.user_id]: Boolean(event.online),
          }))
          setConversations((prev) =>
            prev.map((c) => applyPresenceToConversation(c, event))
          )
          setActiveConversation((prev) =>
            prev ? applyPresenceToConversation(prev, event) : prev
          )
          return
        }

        if (event.type === 'typing.updated' && event.conversation_id && event.user_id) {
          if (event.user_id === userRef.current.id) return
          const convId = event.conversation_id
          const typerId = event.user_id
          if (!event.is_typing) {
            clearTypingEntry(convId, typerId)
            return
          }
          const timerKey = `${convId}:${typerId}`
          const prevTimer = typingTimersRef.current.get(timerKey)
          if (prevTimer) clearTimeout(prevTimer)
          const expireTimer = setTimeout(() => {
            clearTypingEntry(convId, typerId)
          }, 4500)
          typingTimersRef.current.set(timerKey, expireTimer)
          setTypingByConv((prev) => ({
            ...prev,
            [convId]: {
              ...(prev[convId] || {}),
              [typerId]: event.username || `User #${typerId}`,
            },
          }))
          return
        }

        if (event.type === 'conversation.updated' && event.conversation) {
          const currentUserId = userRef.current.id
          const normalized = normalizeConversationForViewer(
            event.conversation,
            currentUserId
          )
          setConversations((prev) =>
            applyConversationUpdatedToList(prev, normalized, currentUserId)
          )
          setActiveConversation((prev) =>
            prev && prev.id === normalized.id
              ? {
                  ...prev,
                  ...normalized,
                  members: mergeMembersMonotonic(prev.members, normalized.members),
                }
              : prev
          )
          return
        }

        if (event.type === 'conversation.removed' && event.conversation_id) {
          if (event.removed_user_id === userRef.current.id) {
            setConversations((prev) =>
              prev.filter((c) => c.id !== event.conversation_id)
            )
            if (activeConvRef.current?.id === event.conversation_id) {
              activeConvRef.current = null
              setActiveConversation(null)
              setActiveMessages([])
            }
          }
          return
        }

        if (event.type === 'message.error') {
          if (event.client_msg_id) {
            setActiveMessages((prev) =>
              prev.filter((m) => !(m.pending && m.client_msg_id === event.client_msg_id))
            )
          }
          setSendError(event.error || 'Failed to send message')
        }
      },
      onReconnectAuthenticated: async () => {
        try {
          const listData = await listConversations(token)
          const list = listData.conversations || []
          setConversations((prev) => mergeConversationsSnapshot(prev, list, user.id))
          acknowledgeDeliveredForList(list)

          const openId = activeConvRef.current?.id
          if (openId) {
            let cursor = lastSeenSeqByConvRef.current.get(openId) ?? 0
            while (activeConvRef.current?.id === openId) {
              const msgData = await fetchConversationMessages(token, openId, {
                after: cursor,
                limit: PAGE_LIMIT,
              })
              const batch = msgData.messages || []
              if (activeConvRef.current?.id !== openId || batch.length === 0) {
                break
              }
              for (const m of batch) {
                recordSeenSeq(openId, m.seq)
                if (m.seq > cursor) cursor = m.seq
              }
              setActiveMessages((prev) => {
                let next = prev
                for (const m of batch) {
                  next = reconcileIncomingMessage(next, m)
                }
                return next
              })
              if (!msgData.has_more) {
                break
              }
            }
            if (cursor > 0) {
              client.sendRead({ conversationId: openId, seq: cursor })
            }
          }
        } catch {
          // Ignore transient resync failure
        }
      },
    })

    const timersMap = typingTimersRef.current
    socketRef.current = client
    return () => {
      socketRef.current = null
      for (const t of timersMap.values()) {
        clearTimeout(t)
      }
      timersMap.clear()
      client.disconnect()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [token, user.id])

  function activateOpenedConversation(data) {
    const conv = normalizeConversationForViewer(data.conversation, user.id)
    const msgs = data.messages || []
    const highestSeq = Math.max(maxSeenSeq(msgs), conv.last_seq ?? 0)
    lastSeenSeqByConvRef.current.set(conv.id, maxSeenSeq(msgs))
    activeConvRef.current = conv
    setActiveConversation(conv)
    setActiveMessages(msgs)
    setHasMoreOlder(Boolean(data.has_more))
    setIsLoadingOlder(false)

    setConversations((prev) =>
      applyConversationUpdatedToList(
        prev,
        {
          ...conv,
          last_message: msgs.at(-1) || conv.last_message || null,
        },
        user.id
      )
    )

    if (highestSeq > 0) {
      const myMember = (conv.members || []).find((m) => m.user_id === user.id)
      if (!myMember || (myMember.last_read_seq ?? 0) < highestSeq) {
        socketRef.current?.sendRead({ conversationId: conv.id, seq: highestSeq })
      }
    }
  }

  async function handleOpenDirectUser(targetUser) {
    if (!targetUser?.id) return
    const reqId = ++latestOpenReqRef.current
    setIsOpening(true)
    setError('')
    setSendError('')
    try {
      const data = await openOrCreateConversation(token, targetUser.id)
      if (reqId !== latestOpenReqRef.current) return
      activateOpenedConversation(data)
    } catch (err) {
      if (reqId !== latestOpenReqRef.current) return
      setError(err.message)
    } finally {
      if (reqId === latestOpenReqRef.current) {
        setIsOpening(false)
      }
    }
  }

  async function handleOpenExistingConversation(conv) {
    if (!conv?.id) return
    const reqId = ++latestOpenReqRef.current
    setIsOpening(true)
    setError('')
    setSendError('')
    try {
      const data = await openConversationById(token, conv.id)
      if (reqId !== latestOpenReqRef.current) return
      activateOpenedConversation(data)
    } catch (err) {
      if (reqId !== latestOpenReqRef.current) return
      setError(err.message)
    } finally {
      if (reqId === latestOpenReqRef.current) {
        setIsOpening(false)
      }
    }
  }

  async function handleLoadOlderMessages() {
    const conv = activeConvRef.current
    if (!conv || isLoadingOlder || !hasMoreOlder) return

    const oldestCommitted = activeMessages.find(
      (m) => !m.pending && typeof m.seq === 'number' && m.seq > 0
    )
    if (!oldestCommitted) {
      setHasMoreOlder(false)
      return
    }

    const convId = conv.id
    setIsLoadingOlder(true)
    try {
      const page = await fetchConversationMessages(token, convId, {
        before: oldestCommitted.seq,
        limit: PAGE_LIMIT,
      })
      if (activeConvRef.current?.id !== convId) return

      const olderBatch = page.messages || []
      setActiveMessages((prev) => {
        let next = prev
        for (const m of olderBatch) {
          next = reconcileIncomingMessage(next, m)
        }
        return next
      })
      setHasMoreOlder(Boolean(page.has_more))
    } catch (err) {
      if (activeConvRef.current?.id === convId) {
        setSendError(err.message)
      }
    } finally {
      if (activeConvRef.current?.id === convId) {
        setIsLoadingOlder(false)
      }
    }
  }

  async function handleAddGroupMember(username) {
    const conv = activeConvRef.current
    if (!conv) return
    setSendError('')
    try {
      const data = await addGroupMember(token, conv.id, { username })
      const updated = normalizeConversationForViewer(data.conversation, user.id)
      setActiveConversation(updated)
      setConversations((prev) => applyConversationUpdatedToList(prev, updated, user.id))
    } catch (err) {
      setSendError(err.message)
    }
  }

  async function handleRemoveGroupMember(memberUserId) {
    const conv = activeConvRef.current
    if (!conv) return
    setSendError('')
    try {
      const data = await removeGroupMember(token, conv.id, memberUserId)
      if (memberUserId === user.id) {
        activeConvRef.current = null
        setActiveConversation(null)
        setActiveMessages([])
        setConversations((prev) => prev.filter((c) => c.id !== conv.id))
        return
      }
      const updated = normalizeConversationForViewer(data.conversation, user.id)
      setActiveConversation(updated)
      setConversations((prev) => applyConversationUpdatedToList(prev, updated, user.id))
    } catch (err) {
      setSendError(err.message)
    }
  }

  function handleSendOverWebSocket(content) {
    const conv = activeConvRef.current
    if (!conv || !socketRef.current) return

    setSendError('')
    const clientMsgId = generateClientMsgId()
    const optimisticMsg = {
      id: `pending-${clientMsgId}`,
      conversation_id: conv.id,
      client_msg_id: clientMsgId,
      sender_id: user.id,
      sender_username: user.username,
      content,
      created_at: new Date().toISOString(),
      pending: true,
    }

    setActiveMessages((prev) => reconcileIncomingMessage(prev, optimisticMsg))
    socketRef.current.sendMessage({
      conversationId: conv.id,
      clientMsgId,
      content,
    })
  }

  return (
    <section className="dashboard-shell" aria-label="Chat dashboard">
      <div className="chat-layout">
        <aside className="chat-sidebar" aria-label="Search and conversations">
          <div className="sidebar-top-row">
            <div className="ws-status-bar" role="status" aria-live="polite">
              <span className={`ws-dot ws-dot-${wsStatus}`} aria-hidden="true" />
              <span>
                {wsStatus === 'connected'
                  ? 'Live connection'
                  : wsStatus === 'reconnecting'
                    ? 'Reconnecting…'
                    : 'Connecting…'}
              </span>
            </div>

            <button
              type="button"
              className="btn-secondary new-group-btn"
              onClick={() => setShowCreateGroup((prev) => !prev)}
            >
              {showCreateGroup ? 'Close' : '+ New group'}
            </button>
          </div>

          {showCreateGroup ? (
            <CreateGroupForm
              token={token}
              onCancel={() => setShowCreateGroup(false)}
              onCreated={(data) => {
                setShowCreateGroup(false)
                activateOpenedConversation(data)
              }}
            />
          ) : (
            <UserSearch
              token={token}
              presenceByUser={presenceByUser}
              activeTargetUserId={
                activeConversation && !activeConversation.is_group
                  ? activeConversation.other_user?.id
                  : undefined
              }
              onSelectUser={handleOpenDirectUser}
            />
          )}

          <div className="recent-conversations">
            <h3 className="sidebar-section-title">
              Your conversations ({conversations.length})
            </h3>
            {conversations.length === 0 ? (
              <p className="empty-hint">
                No conversations yet. Search for a user or create a group above.
              </p>
            ) : (
              <ul className="user-list">
                {conversations.map((conv) => {
                  const isGroup = Boolean(conv.is_group)
                  const partner = conv.other_user
                  const title = isGroup
                    ? conv.name || `Group #${conv.id}`
                    : partner?.username || `Chat #${conv.id}`
                  const isSelected = activeConversation?.id === conv.id
                  const convTypingText = formatTypingLabel(typingByConv[conv.id], user.id)
                  const preview = convTypingText
                    ? convTypingText
                    : conv.last_message
                      ? isGroup
                        ? `${conv.last_message.sender_username}: ${conv.last_message.content}`
                        : conv.last_message.content
                      : isGroup
                        ? `${conv.members?.length || 0} members`
                        : 'No messages yet'

                  return (
                    <li key={conv.id}>
                      <button
                        type="button"
                        className={`user-list-btn ${isSelected ? 'selected' : ''}`}
                        onClick={() => handleOpenExistingConversation(conv)}
                      >
                        <Avatar
                          username={title}
                          avatarUrl={isGroup ? '' : partner?.avatar_url}
                          size="md"
                          online={isGroup ? undefined : Boolean(partner?.online)}
                        />
                        <span className="user-list-meta">
                          <span className="user-list-name">
                            {title}
                            {isGroup ? (
                              <span className="group-pill">Group</span>
                            ) : (
                              <span
                                className={`presence-pill ${
                                  partner?.online ? 'presence-pill-online' : ''
                                }`}
                              >
                                {partner?.online ? 'Online' : 'Offline'}
                              </span>
                            )}
                          </span>
                          <span
                            className={`user-list-id ${
                              convTypingText ? 'typing-preview-text' : ''
                            }`}
                          >
                            {preview}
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
              key={activeConversation.id}
              currentUser={user}
              conversation={activeConversation}
              messages={activeMessages}
              typingLabel={formatTypingLabel(
                typingByConv[activeConversation.id],
                user.id
              )}
              hasMoreOlder={hasMoreOlder}
              isLoadingOlder={isLoadingOlder}
              onLoadOlder={handleLoadOlderMessages}
              onAddMember={handleAddGroupMember}
              onRemoveMember={handleRemoveGroupMember}
              onTypingChange={(isTyping) =>
                socketRef.current?.sendTyping({
                  conversationId: activeConversation.id,
                  isTyping,
                })
              }
              sendError={sendError}
              onClearError={() => setSendError('')}
              onSendMessage={handleSendOverWebSocket}
            />
          ) : (
            <div className="chat-placeholder">
              <h1 id="dashboard-heading">Welcome, {user.username}!</h1>
              <p className="auth-subtitle">
                Search for a user or create a group on the left to start chatting.
              </p>
            </div>
          )}
        </div>
      </div>
    </section>
  )
}
