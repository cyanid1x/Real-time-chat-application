import assert from 'node:assert/strict'
import test from 'node:test'
import {
  addGroupMember,
  createGroupConversation,
  fetchConversationMessages,
  fetchProfile,
  listConversations,
  loginUser,
  markConversationReceipts,
  openConversationById,
  openOrCreateConversation,
  registerUser,
  removeGroupMember,
  searchUsers,
  sendConversationMessage,
  updateProfileAvatar,
} from './api.js'
import {
  applyMessageNewToConversations,
  applyPresenceToConversation,
  applyReceiptToConversation,
  buildWebSocketURL,
  computeReconnectDelayMs,
  connectChatSocket,
  formatMessageReceipt,
  formatTypingLabel,
  generateClientMsgId,
  maxSeenSeq,
  mergeConversationsSnapshot,
  mergeMembersMonotonic,
  reconcileIncomingMessage,
} from './ws.js'

test('React API client sends expected HTTP method, path, headers, and JSON payloads to Go backend', async () => {
  const calls = []
  globalThis.fetch = async (url, options = {}) => {
    calls.push({ url, options })
    return {
      ok: true,
      status: 200,
      async json() {
        return { status: 'ok' }
      },
    }
  }

  await registerUser({ username: 'alice', password: 'secretPassword' })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/register')
  assert.equal(calls.at(-1).options.method, 'POST')

  await loginUser({ username: 'alice', password: 'secretPassword' })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/login')

  await fetchProfile('tok_123')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/profile')
  assert.equal(calls.at(-1).options.headers.Authorization, 'Bearer tok_123')

  await updateProfileAvatar('tok_123', 'https://example.com/a.png')
  assert.equal(calls.at(-1).options.method, 'PUT')

  await searchUsers('tok_123', 'alice & bob')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/users?search=alice%20%26%20bob')

  await openOrCreateConversation('tok_123', 42)
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations')
  assert.deepEqual(JSON.parse(calls.at(-1).options.body), { target_user_id: 42 })

  await listConversations('tok_123')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations')

  await sendConversationMessage('tok_123', 9, 'Hello there', '550e8400-e29b-41d4-a716-446655440000')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/9/messages')
  assert.deepEqual(JSON.parse(calls.at(-1).options.body), {
    content: 'Hello there',
    client_msg_id: '550e8400-e29b-41d4-a716-446655440000',
  })

  await fetchConversationMessages('tok_123', 9)
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/9/messages')

  await fetchConversationMessages('tok_123', 9, { before: 71, limit: 50 })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/9/messages?before=71&limit=50')

  await fetchConversationMessages('tok_123', 9, { after: 7, limit: 50 })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/9/messages?after=7&limit=50')

  await fetchConversationMessages('tok_123', 9, { afterSeq: 7 })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/9/messages?after=7')

  await createGroupConversation('tok_123', { name: 'Core Team', memberIds: [2, 3] })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations')
  assert.deepEqual(JSON.parse(calls.at(-1).options.body), {
    is_group: true,
    name: 'Core Team',
    member_ids: [2, 3],
  })

  await openConversationById('tok_123', 15)
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/15')

  await addGroupMember('tok_123', 15, { username: 'dave' })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/15/members')
  assert.equal(calls.at(-1).options.method, 'POST')

  await removeGroupMember('tok_123', 15, 4)
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/15/members/4')
  assert.equal(calls.at(-1).options.method, 'DELETE')

  await markConversationReceipts('tok_123', 15, { deliveredSeq: 3, readSeq: 2 })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/15/receipts')
})

test('Three-person group receipts show exact readers and delivered status monotonically', () => {
  let groupConv = {
    id: 50,
    name: 'Platform Guild',
    is_group: true,
    last_seq: 1,
    members: [
      { user_id: 1, username: 'alice', last_delivered_seq: 1, last_read_seq: 1 },
      { user_id: 2, username: 'bob', last_delivered_seq: 0, last_read_seq: 0 },
      { user_id: 3, username: 'charlie', last_delivered_seq: 0, last_read_seq: 0 },
    ],
  }
  const msg = { id: 500, conversation_id: 50, seq: 1, sender_id: 1, content: 'Deploy ready?' }

  // Initially neither Bob nor Charlie has received seq=1
  assert.equal(formatMessageReceipt(msg, groupConv, 1), 'Sent')

  // Bob receives message in background (delivered=1, read=0)
  groupConv = applyReceiptToConversation(groupConv, {
    conversation_id: 50,
    user_id: 2,
    last_delivered_seq: 1,
    last_read_seq: 0,
  })
  assert.equal(formatMessageReceipt(msg, groupConv, 1), 'Delivered to bob')

  // Charlie opens and reads message (delivered=1, read=1)
  groupConv = applyReceiptToConversation(groupConv, {
    conversation_id: 50,
    user_id: 3,
    last_delivered_seq: 1,
    last_read_seq: 1,
  })
  assert.equal(formatMessageReceipt(msg, groupConv, 1), 'Read by charlie · Delivered to bob')

  // Bob now opens and reads message (delivered=1, read=1) -> shows both readers!
  groupConv = applyReceiptToConversation(groupConv, {
    conversation_id: 50,
    user_id: 2,
    last_delivered_seq: 1,
    last_read_seq: 1,
  })
  assert.equal(formatMessageReceipt(msg, groupConv, 1), 'Read by bob, charlie')

  // Stale out-of-order receipt with lower seq never regresses read status
  groupConv = applyReceiptToConversation(groupConv, {
    conversation_id: 50,
    user_id: 2,
    last_delivered_seq: 0,
    last_read_seq: 0,
  })
  assert.equal(formatMessageReceipt(msg, groupConv, 1), 'Read by bob, charlie')

  // Stale snapshot member list never clobbers fresher live receipt watermarks
  const mergedMembers = mergeMembersMonotonic(groupConv.members, [
    { user_id: 1, username: 'alice', last_delivered_seq: 1, last_read_seq: 1 },
    { user_id: 2, username: 'bob', last_delivered_seq: 0, last_read_seq: 0 },
    { user_id: 3, username: 'charlie', last_delivered_seq: 1, last_read_seq: 0 },
  ])
  assert.equal(mergedMembers.find((m) => m.user_id === 2).last_read_seq, 1)
  assert.equal(mergedMembers.find((m) => m.user_id === 3).last_read_seq, 1)
})

test('React API client surfaces Go backend JSON error messages cleanly', async () => {
  globalThis.fetch = async () => ({
    ok: false,
    status: 409,
    async json() {
      return { error: 'username is already taken' }
    },
  })

  await assert.rejects(
    () => registerUser({ username: 'alice', password: 'secretPassword' }),
    /username is already taken/
  )
})

test('Exponential backoff, client_msg_id reconciliation, seq tracking, and chat-list updates work accurately', () => {
  assert.equal(buildWebSocketURL('http://localhost:8080'), 'ws://localhost:8080/ws')
  assert.equal(buildWebSocketURL('https://chat.example.com'), 'wss://chat.example.com/ws')

  // Increasing reconnect backoff delays capped at maxMs
  const delays = [0, 1, 2, 3, 4, 5].map((attempt) => computeReconnectDelayMs(attempt, 500, 15000))
  assert.deepEqual(delays, [500, 1000, 2000, 4000, 8000, 15000])

  const cid = generateClientMsgId()
  assert.match(cid, /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)

  // Optimistic pending message is replaced in-place upon post-commit ACK and deduplicated on broadcast
  const optimistic = {
    id: `pending-${cid}`,
    conversation_id: 10,
    client_msg_id: cid,
    sender_id: 1,
    content: 'Hello over WS!',
    pending: true,
  }
  let list = reconcileIncomingMessage([], optimistic)
  assert.equal(list.length, 1)
  assert.equal(list[0].pending, true)
  assert.equal(maxSeenSeq(list), 0) // Uncommitted messages do not advance lastSeenSeq

  const committed = {
    id: 101,
    conversation_id: 10,
    seq: 1,
    client_msg_id: cid,
    sender_id: 1,
    content: 'Hello over WS!',
  }
  list = reconcileIncomingMessage(list, committed)
  assert.equal(list.length, 1)
  assert.equal(list[0].pending, false)
  assert.equal(list[0].id, 101)
  assert.equal(list[0].seq, 1)
  assert.equal(maxSeenSeq(list), 1)

  // Duplicate broadcast of the same committed message is a no-op
  list = reconcileIncomingMessage(list, committed)
  assert.equal(list.length, 1)

  // Sidebar chat-list insertion, reordering, and snapshot merging by seq
  const initialConvs = [
    {
      id: 5,
      is_group: false,
      last_seq: 1,
      other_user: { id: 3, username: 'charlie' },
      last_message: { id: 10, seq: 1, content: 'Older thread' },
    },
  ]

  const newConvEvent = {
    type: 'message.new',
    conversation: { id: 10, is_group: false, last_seq: 1, created_at: '2026-12-26T09:00:00Z' },
    participants: [
      { id: 1, username: 'alice' },
      { id: 2, username: 'bob' },
    ],
    message: { id: 25, conversation_id: 10, seq: 1, sender_id: 2, content: 'First message from Bob!' },
  }

  const afterInsert = applyMessageNewToConversations(initialConvs, newConvEvent, 1)
  assert.equal(afterInsert.length, 2)
  assert.equal(afterInsert[0].id, 10)

  const replyOnFive = {
    type: 'message.new',
    conversation: { id: 5, is_group: false, last_seq: 2 },
    participants: [
      { id: 1, username: 'alice' },
      { id: 3, username: 'charlie' },
    ],
    message: { id: 26, conversation_id: 5, seq: 2, sender_id: 3, content: 'New reply from Charlie!' },
  }

  const afterReorder = applyMessageNewToConversations(afterInsert, replyOnFive, 1)
  assert.equal(afterReorder[0].id, 5)
  assert.equal(afterReorder[0].last_seq, 2)

  const merged = mergeConversationsSnapshot(afterReorder, initialConvs)
  assert.equal(merged.find((c) => c.id === 5).last_message.seq, 2)
})

test('connectChatSocket retries unacknowledged client_msg_id on reconnect after running after_seq catch-up', async () => {
  const sockets = []
  const OriginalWS = globalThis.WebSocket

  class MockWebSocket {
    static CONNECTING = 0
    static OPEN = 1
    static CLOSING = 2
    static CLOSED = 3

    constructor(url) {
      this.url = url
      this.readyState = MockWebSocket.CONNECTING
      this.sent = []
      this.listeners = new Map()
      sockets.push(this)
    }

    addEventListener(type, fn) {
      const arr = this.listeners.get(type) || []
      arr.push(fn)
      this.listeners.set(type, arr)
    }

    send(data) {
      this.sent.push(JSON.parse(data))
    }

    close(code = 1000, reason = '') {
      this.readyState = MockWebSocket.CLOSED
      this.emit('close', { code, reason })
    }

    emit(type, ev) {
      for (const fn of this.listeners.get(type) || []) {
        fn(ev)
      }
    }
  }

  globalThis.WebSocket = MockWebSocket
  try {
    let catchUpRuns = 0
    const events = []

    const client = connectChatSocket({
      token: 'jwt_abc',
      onEvent: (e) => events.push(e),
      onReconnectAuthenticated: async () => {
        catchUpRuns += 1
      },
    })

    // 1. First connection opens & authenticates
    const ws1 = sockets[0]
    ws1.readyState = MockWebSocket.OPEN
    ws1.emit('open')
    assert.deepEqual(ws1.sent[0], { type: 'auth', token: 'jwt_abc' })

    ws1.emit('message', { data: JSON.stringify({ type: 'auth_ok', user_id: 1 }) })
    await new Promise((r) => setTimeout(r, 10))

    // 2. Send a message with client_msg_id, then drop socket BEFORE message.ack arrives!
    const cid = '550e8400-e29b-41d4-a716-446655440000'
    client.sendMessage({ conversationId: 7, clientMsgId: cid, content: 'Survive drop!' })
    assert.equal(ws1.sent.length, 2)
    assert.equal(ws1.sent[1].client_msg_id, cid)

    // Simulate abrupt connection drop (1006)
    ws1.readyState = MockWebSocket.CLOSED
    ws1.emit('close', { code: 1006 })

    // Wait for first backoff timer (~500ms) to create ws2
    await new Promise((r) => setTimeout(r, 560))
    assert.equal(sockets.length, 2)

    const ws2 = sockets[1]
    ws2.readyState = MockWebSocket.OPEN
    ws2.emit('open')
    ws2.emit('message', { data: JSON.stringify({ type: 'auth_ok', user_id: 1 }) })
    await new Promise((r) => setTimeout(r, 20))

    // Catch-up ran AND unacknowledged message.send was automatically retried with identical client_msg_id!
    assert.equal(catchUpRuns, 1)
    assert.equal(ws2.sent.length, 2)
    assert.deepEqual(ws2.sent[1], {
      type: 'message.send',
      conversation_id: 7,
      client_msg_id: cid,
      content: 'Survive drop!',
    })

    // Server ACKs the retried client_msg_id (duplicate=true) -> cleared from pending queue
    ws2.emit('message', {
      data: JSON.stringify({
        type: 'message.ack',
        client_msg_id: cid,
        duplicate: true,
        message: { id: 99, conversation_id: 7, seq: 3, client_msg_id: cid, content: 'Survive drop!' },
      }),
    })
    await new Promise((r) => setTimeout(r, 10))
    assert.equal(events.length, 1)
    assert.equal(events[0].type, 'message.ack')
    assert.equal(events[0].duplicate, true)

    client.disconnect()
  } finally {
    globalThis.WebSocket = OriginalWS
  }
})

test('Online presence updates and typing indicator formatting work across direct and group chats', () => {
  let directConv = {
    id: 21,
    is_group: false,
    other_user: { id: 2, username: 'bob', online: false },
    members: [
      { user_id: 1, username: 'alice', online: true },
      { user_id: 2, username: 'bob', online: false },
    ],
  }

  directConv = applyPresenceToConversation(directConv, {
    type: 'presence.updated',
    user_id: 2,
    online: true,
  })
  assert.equal(directConv.other_user.online, true)
  assert.equal(directConv.members.find((m) => m.user_id === 2).online, true)

  directConv = applyPresenceToConversation(directConv, {
    type: 'presence.updated',
    user_id: 2,
    online: false,
  })
  assert.equal(directConv.other_user.online, false)
  assert.equal(directConv.members.find((m) => m.user_id === 2).online, false)

  // Typing label excludes currentUserId and formats 1, 2, and 3+ typers cleanly
  assert.equal(formatTypingLabel({ 1: 'alice' }, 1), '')
  assert.equal(formatTypingLabel({ 2: 'bob' }, 1), 'bob is typing…')
  assert.equal(formatTypingLabel({ 2: 'bob', 3: 'charlie' }, 1), 'bob and charlie are typing…')
  assert.equal(
    formatTypingLabel({ 2: 'bob', 3: 'charlie', 4: 'dave' }, 1),
    'bob, charlie and 1 more are typing…'
  )
})
