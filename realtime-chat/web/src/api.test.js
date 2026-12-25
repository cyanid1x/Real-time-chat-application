import assert from 'node:assert/strict'
import test from 'node:test'
import {
  fetchConversationMessages,
  fetchProfile,
  listConversations,
  loginUser,
  openOrCreateConversation,
  registerUser,
  searchUsers,
  sendConversationMessage,
  updateProfileAvatar,
} from './api.js'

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
  assert.deepEqual(JSON.parse(calls.at(-1).options.body), {
    username: 'alice',
    password: 'secretPassword',
  })

  await loginUser({ username: 'alice', password: 'secretPassword' })
  assert.equal(calls.at(-1).url, 'http://localhost:8080/login')
  assert.equal(calls.at(-1).options.method, 'POST')

  await fetchProfile('tok_123')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/profile')
  assert.equal(calls.at(-1).options.headers.Authorization, 'Bearer tok_123')

  await updateProfileAvatar('tok_123', 'https://example.com/a.png')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/profile')
  assert.equal(calls.at(-1).options.method, 'PUT')

  await searchUsers('tok_123', 'alice & bob')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/users?search=alice%20%26%20bob')

  await openOrCreateConversation('tok_123', 42)
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations')
  assert.equal(calls.at(-1).options.method, 'POST')
  assert.deepEqual(JSON.parse(calls.at(-1).options.body), { target_user_id: 42 })

  await listConversations('tok_123')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations')
  assert.equal(calls.at(-1).options.method, 'GET')

  await sendConversationMessage('tok_123', 9, 'Hello there')
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/9/messages')
  assert.equal(calls.at(-1).options.method, 'POST')
  assert.deepEqual(JSON.parse(calls.at(-1).options.body), { content: 'Hello there' })

  await fetchConversationMessages('tok_123', 9)
  assert.equal(calls.at(-1).url, 'http://localhost:8080/conversations/9/messages')
  assert.equal(calls.at(-1).options.method, 'GET')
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
