import { API_BASE, notifyUnauthorized } from './api.js'

export function buildWebSocketURL(apiBase = API_BASE) {
  const fallbackOrigin =
    typeof globalThis.location?.origin === 'string' && globalThis.location.origin !== 'null'
      ? globalThis.location.origin
      : 'http://localhost:8080'
  const url = apiBase ? new URL(apiBase, fallbackOrigin) : new URL(fallbackOrigin)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  url.pathname = '/ws'
  url.search = ''
  url.hash = ''
  return url.toString()
}

export function generateClientMsgId() {
  if (globalThis.crypto?.randomUUID) {
    return globalThis.crypto.randomUUID()
  }
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (c) => {
    const r = Math.floor(Math.random() * 16)
    const v = c === 'x' ? r : (r & 0x3) | 0x8
    return v.toString(16)
  })
}

export function computeReconnectDelayMs(attempt, baseMs = 500, maxMs = 15000) {
  const exp = Math.max(0, attempt)
  return Math.min(baseMs * 2 ** exp, maxMs)
}

export function maxSeenSeq(messages) {
  let max = 0
  for (const m of messages || []) {
    if (!m.pending && typeof m.seq === 'number' && m.seq > max) {
      max = m.seq
    }
  }
  return max
}

// reconcileIncomingMessage deduplicates by id or client_msg_id, replaces pending
// optimistic messages when their post-commit ACK arrives, and keeps seq ordering.
export function reconcileIncomingMessage(messages, incoming) {
  if (!incoming) return messages

  const matchIdx = messages.findIndex(
    (m) =>
      (incoming.id && !m.pending && m.id === incoming.id) ||
      (incoming.client_msg_id && m.client_msg_id === incoming.client_msg_id)
  )

  let next
  if (matchIdx !== -1) {
    const existing = messages[matchIdx]
    if (!existing.pending && incoming.pending) {
      return messages
    }
    next = [...messages]
    next[matchIdx] = { ...incoming, pending: Boolean(incoming.pending) }
  } else {
    next = [...messages, { ...incoming, pending: Boolean(incoming.pending) }]
  }

  return next.sort((a, b) => {
    if (Boolean(a.pending) !== Boolean(b.pending)) {
      return a.pending ? 1 : -1
    }
    if (!a.pending && !b.pending && a.seq && b.seq && a.seq !== b.seq) {
      return a.seq - b.seq
    }
    return 0
  })
}

export const appendUniqueMessage = reconcileIncomingMessage

export function normalizeConversationForViewer(conv, currentUserId) {
  if (!conv) return conv
  if (conv.is_group) {
    return { ...conv, other_user: null }
  }
  const partnerMember = (conv.members || []).find((m) => m.user_id !== currentUserId)
  if (conv.other_user && conv.other_user.id !== currentUserId) {
    if (partnerMember && typeof partnerMember.online === 'boolean') {
      return {
        ...conv,
        other_user: {
          ...conv.other_user,
          online: partnerMember.online,
        },
      }
    }
    return conv
  }
  if (!partnerMember) return conv
  return {
    ...conv,
    other_user: {
      id: partnerMember.user_id,
      username: partnerMember.username,
      avatar_url: partnerMember.avatar_url,
      online: Boolean(partnerMember.online),
    },
  }
}

// applyPresenceToConversation updates online status for a user across other_user and members.
export function applyPresenceToConversation(conv, presence) {
  if (!conv || !presence?.user_id) return conv
  const targetId = presence.user_id
  const nextOnline = Boolean(presence.online)
  let changed = false

  let nextOther = conv.other_user
  if (nextOther && nextOther.id === targetId && Boolean(nextOther.online) !== nextOnline) {
    nextOther = { ...nextOther, online: nextOnline }
    changed = true
  }

  let nextMembers = conv.members
  if (Array.isArray(conv.members)) {
    let memberChanged = false
    const mapped = conv.members.map((m) => {
      if (m.user_id !== targetId || Boolean(m.online) === nextOnline) return m
      memberChanged = true
      return { ...m, online: nextOnline }
    })
    if (memberChanged) {
      nextMembers = mapped
      changed = true
    }
  }

  if (!changed) return conv
  return {
    ...conv,
    other_user: nextOther,
    members: nextMembers,
  }
}

// formatTypingLabel builds a human-readable typing indicator string excluding currentUserId.
export function formatTypingLabel(typingUsersMap, currentUserId) {
  if (!typingUsersMap || typeof typingUsersMap !== 'object') return ''
  const names = []
  for (const [rawId, username] of Object.entries(typingUsersMap)) {
    if (Number(rawId) === Number(currentUserId)) continue
    if (username) names.push(username)
  }
  if (names.length === 0) return ''
  if (names.length === 1) return `${names[0]} is typing…`
  if (names.length === 2) return `${names[0]} and ${names[1]} are typing…`
  return `${names[0]}, ${names[1]} and ${names.length - 2} more are typing…`
}

// applyReceiptToConversation advances a member's delivered/read watermarks monotonically.
export function applyReceiptToConversation(conv, receipt) {
  if (!conv || conv.id !== receipt?.conversation_id || !Array.isArray(conv.members)) {
    return conv
  }
  let changed = false
  const nextMembers = conv.members.map((m) => {
    if (m.user_id !== receipt.user_id) return m
    const nextDeliv = Math.max(m.last_delivered_seq ?? 0, receipt.last_delivered_seq ?? 0)
    const nextRead = Math.max(m.last_read_seq ?? 0, receipt.last_read_seq ?? 0)
    if (nextDeliv === (m.last_delivered_seq ?? 0) && nextRead === (m.last_read_seq ?? 0)) {
      return m
    }
    changed = true
    return {
      ...m,
      last_delivered_seq: nextDeliv,
      last_read_seq: nextRead,
    }
  })
  return changed ? { ...conv, members: nextMembers } : conv
}

// formatMessageReceipt computes human-readable read/delivered status for a message.
// In group chats, it explicitly lists who has read (and/or received) the message.
export function formatMessageReceipt(msg, conversation, currentUserId) {
  if (!msg || msg.pending || typeof msg.seq !== 'number' || msg.seq <= 0) {
    return ''
  }
  const members = conversation?.members
  if (!Array.isArray(members) || members.length === 0) {
    return msg.sender_id === currentUserId ? 'Sent' : ''
  }

  const others = members.filter((m) => m.user_id !== msg.sender_id)
  const readers = others
    .filter((m) => (m.last_read_seq ?? 0) >= msg.seq)
    .map((m) => m.username)
  const deliveredOnly = others
    .filter(
      (m) =>
        (m.last_delivered_seq ?? 0) >= msg.seq && (m.last_read_seq ?? 0) < msg.seq
    )
    .map((m) => m.username)

  if (conversation.is_group) {
    if (readers.length > 0 && deliveredOnly.length > 0) {
      return `Read by ${readers.join(', ')} · Delivered to ${deliveredOnly.join(', ')}`
    }
    if (readers.length > 0) {
      return `Read by ${readers.join(', ')}`
    }
    if (deliveredOnly.length > 0) {
      return `Delivered to ${deliveredOnly.join(', ')}`
    }
    return msg.sender_id === currentUserId ? 'Sent' : ''
  }

  if (msg.sender_id !== currentUserId) {
    return ''
  }
  if (readers.length > 0) return 'Read'
  if (deliveredOnly.length > 0) return 'Delivered'
  return 'Sent'
}

// mergeMembersMonotonic preserves the current member roster from incomingMembers
// while ensuring last_delivered_seq and last_read_seq never regress behind prevMembers.
export function mergeMembersMonotonic(prevMembers, incomingMembers) {
  if (!Array.isArray(incomingMembers) || incomingMembers.length === 0) {
    return prevMembers || []
  }
  if (!Array.isArray(prevMembers) || prevMembers.length === 0) {
    return incomingMembers
  }
  const prevByUser = new Map(prevMembers.map((m) => [m.user_id, m]))
  return incomingMembers.map((m) => {
    const prev = prevByUser.get(m.user_id)
    if (!prev) return m
    return {
      ...m,
      online: typeof m.online === 'boolean' ? m.online : Boolean(prev.online),
      last_delivered_seq: Math.max(prev.last_delivered_seq ?? 0, m.last_delivered_seq ?? 0),
      last_read_seq: Math.max(prev.last_read_seq ?? 0, m.last_read_seq ?? 0),
    }
  })
}

export function applyConversationUpdatedToList(conversations, incomingConv, currentUserId) {
  if (!incomingConv?.id) return conversations
  const normalized = normalizeConversationForViewer(incomingConv, currentUserId)
  const idx = conversations.findIndex((c) => c.id === normalized.id)
  if (idx === -1) {
    return [normalized, ...conversations]
  }
  const existing = conversations[idx]
  const merged = {
    ...existing,
    ...normalized,
    members: mergeMembersMonotonic(existing.members, normalized.members),
    last_message: normalized.last_message || existing.last_message || null,
  }
  const next = [...conversations]
  next[idx] = merged
  return next
}

// applyMessageNewToConversations updates or inserts a conversation entry in the
// sidebar chat list directly from a real-time "message.new" or "message.ack" event.
export function applyMessageNewToConversations(conversations, event, currentUserId) {
  const msg = event?.message
  if (!msg?.conversation_id) return conversations

  const convId = msg.conversation_id
  const existingIdx = conversations.findIndex((c) => c.id === convId)
  const incomingMembers = event.conversation?.members

  if (existingIdx !== -1) {
    const existing = conversations[existingIdx]
    const prevLastSeq = existing.last_message?.seq ?? 0
    const incomingSeq = msg.seq ?? 0
    const isNewerOrEqual = incomingSeq >= prevLastSeq
    const updatedConv = normalizeConversationForViewer(
      {
        ...existing,
        name: event.conversation?.name ?? existing.name,
        is_group: Boolean(event.conversation?.is_group ?? existing.is_group),
        members: mergeMembersMonotonic(existing.members, incomingMembers),
        last_seq: Math.max(existing.last_seq ?? 0, incomingSeq),
        last_message: isNewerOrEqual ? msg : existing.last_message,
      },
      currentUserId
    )
    const remaining = conversations.filter((_, idx) => idx !== existingIdx)
    return [updatedConv, ...remaining]
  }

  const isGroup = Boolean(event.conversation?.is_group)
  const otherUser = isGroup
    ? null
    : event.participants?.find((p) => p.id !== currentUserId) ||
      event.conversation?.other_user ||
      null

  const newConv = normalizeConversationForViewer(
    {
      id: convId,
      name: event.conversation?.name || '',
      is_group: isGroup,
      members: incomingMembers || [],
      last_seq: Math.max(event.conversation?.last_seq ?? 0, msg.seq ?? 0),
      created_at: event.conversation?.created_at || msg.created_at,
      other_user: otherUser,
      last_message: msg,
    },
    currentUserId
  )
  return [newConv, ...conversations]
}

// mergeConversationsSnapshot merges an HTTP GET /conversations snapshot without
// clobbering fresher conversations or messages that already arrived over WebSocket.
export function mergeConversationsSnapshot(current, fetched, currentUserId) {
  if (!Array.isArray(fetched)) return current
  const normalizedFetched = fetched.map((c) =>
    currentUserId ? normalizeConversationForViewer(c, currentUserId) : c
  )
  if (current.length === 0) return normalizedFetched

  const byId = new Map()
  for (const conv of normalizedFetched) {
    byId.set(conv.id, conv)
  }
  for (const liveConv of current) {
    const snap = byId.get(liveConv.id)
    if (!snap) {
      byId.set(liveConv.id, liveConv)
      continue
    }
    const liveSeq = liveConv.last_message?.seq ?? 0
    const snapSeq = snap.last_message?.seq ?? 0
    byId.set(liveConv.id, {
      ...snap,
      members: mergeMembersMonotonic(liveConv.members, snap.members),
      last_seq: Math.max(snap.last_seq ?? 0, liveSeq),
      last_message: liveSeq > snapSeq ? liveConv.last_message : snap.last_message,
    })
  }

  return Array.from(byId.values()).sort((a, b) => {
    const timeA = Date.parse(a.last_message?.created_at || a.created_at || '') || 0
    const timeB = Date.parse(b.last_message?.created_at || b.created_at || '') || 0
    if (timeB !== timeA) return timeB - timeA
    return (b.id ?? 0) - (a.id ?? 0)
  })
}

export function connectChatSocket({
  token,
  onEvent,
  onStatusChange,
  onReconnectAuthenticated,
}) {
  let ws = null
  let disposed = false
  let authenticated = false
  let reconnectTimer = null
  let attempt = 0
  let hadConnectedOnce = false
  const pendingSends = new Map()

  function flushPendingSends() {
    if (disposed || !authenticated || !ws || ws.readyState !== WebSocket.OPEN) {
      return
    }
    for (const frame of pendingSends.values()) {
      ws.send(JSON.stringify(frame))
    }
  }

  function sendRawIfOpen(frame) {
    if (!disposed && authenticated && ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify(frame))
    }
  }

  function connect() {
    if (disposed) return
    authenticated = false
    onStatusChange?.(attempt === 0 ? 'connecting' : 'reconnecting')

    const socket = new WebSocket(buildWebSocketURL())
    ws = socket

    socket.addEventListener('open', () => {
      if (disposed) {
        socket.close()
        return
      }
      socket.send(JSON.stringify({ type: 'auth', token }))
    })

    socket.addEventListener('message', async (ev) => {
      if (disposed) return
      let data
      try {
        data = JSON.parse(ev.data)
      } catch {
        return
      }

      if (data.type === 'auth_ok') {
        const isReconnect = hadConnectedOnce
        hadConnectedOnce = true
        authenticated = true
        attempt = 0
        onStatusChange?.('connected')
        if (isReconnect) {
          await onReconnectAuthenticated?.()
        }
        flushPendingSends()
        return
      }

      if (
        (data.type === 'message.ack' || data.type === 'message.error') &&
        data.client_msg_id
      ) {
        pendingSends.delete(data.client_msg_id)
      }

      onEvent?.(data)
    })

    socket.addEventListener('close', (ev) => {
      if (disposed) return
      authenticated = false
      if (ev.code === 1008) {
        onStatusChange?.('disconnected')
        notifyUnauthorized()
        return
      }
      onStatusChange?.('reconnecting')
      const delayMs = computeReconnectDelayMs(attempt)
      attempt += 1
      reconnectTimer = setTimeout(connect, delayMs)
    })

    socket.addEventListener('error', () => {})
  }

  connect()

  return {
    sendMessage({ conversationId, clientMsgId, content }) {
      const frame = {
        type: 'message.send',
        conversation_id: conversationId,
        client_msg_id: clientMsgId,
        content,
      }
      pendingSends.set(clientMsgId, frame)
      sendRawIfOpen(frame)
    },
    sendDelivered({ conversationId, seq }) {
      if (!conversationId || !seq || seq <= 0) return
      sendRawIfOpen({
        type: 'message.delivered',
        conversation_id: conversationId,
        seq,
      })
    },
    sendRead({ conversationId, seq }) {
      if (!conversationId || !seq || seq <= 0) return
      sendRawIfOpen({
        type: 'message.read',
        conversation_id: conversationId,
        seq,
      })
    },
    sendTyping({ conversationId, isTyping }) {
      if (!conversationId) return
      sendRawIfOpen({
        type: isTyping ? 'typing.start' : 'typing.stop',
        conversation_id: conversationId,
      })
    },
    disconnect() {
      disposed = true
      authenticated = false
      pendingSends.clear()
      if (reconnectTimer) {
        clearTimeout(reconnectTimer)
        reconnectTimer = null
      }
      if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING)) {
        ws.close(1000, 'client disconnect')
      }
    },
  }
}
