function resolveDefaultApiBase() {
  const envUrl = import.meta.env?.VITE_API_URL
  if (typeof envUrl === 'string' && envUrl.trim() !== '') {
    return envUrl.trim().replace(/\/+$/, '')
  }
  if (import.meta.env?.PROD && typeof globalThis.location?.origin === 'string') {
    return globalThis.location.origin
  }
  return 'http://localhost:8080'
}

export const API_BASE = resolveDefaultApiBase()

let unauthorizedListener = null

export function setOnUnauthorized(listener) {
  unauthorizedListener = listener
}

export function notifyUnauthorized() {
  unauthorizedListener?.()
}

export async function apiRequest(path, { method = 'GET', body, token } = {}) {
  const headers = {}
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
  }
  if (token) {
    headers['Authorization'] = `Bearer ${token}`
  }

  let response
  try {
    response = await fetch(`${API_BASE}${path}`, {
      method,
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    })
  } catch {
    throw new Error('Unable to reach the chat server. Make sure the Go backend is running on port 8080.')
  }

  const data = await response.json().catch(() => ({}))
  if (!response.ok) {
    if (response.status === 401 && token && unauthorizedListener) {
      unauthorizedListener()
    }
    throw new Error(data.error || `Request failed (${response.status})`)
  }
  return data
}

export function registerUser({ username, password, avatarUrl }) {
  return apiRequest('/register', {
    method: 'POST',
    body: {
      username,
      password,
      ...(avatarUrl ? { avatar_url: avatarUrl } : {}),
    },
  })
}

export function loginUser({ username, password }) {
  return apiRequest('/login', {
    method: 'POST',
    body: { username, password },
  })
}

export function fetchProfile(token) {
  return apiRequest('/profile', { token })
}

export function updateProfileAvatar(token, avatarUrl) {
  return apiRequest('/profile', {
    method: 'PUT',
    token,
    body: { avatar_url: avatarUrl },
  })
}

export function searchUsers(token, query) {
  const encoded = encodeURIComponent(query.trim())
  return apiRequest(`/users?search=${encoded}`, { token })
}

export function listConversations(token) {
  return apiRequest('/conversations', { token })
}

export function openOrCreateConversation(token, targetUserId) {
  return apiRequest('/conversations', {
    method: 'POST',
    token,
    body: { target_user_id: targetUserId },
  })
}

export function openConversationById(token, conversationId) {
  return apiRequest(`/conversations/${conversationId}`, { token })
}

export function createGroupConversation(token, { name, memberIds }) {
  return apiRequest('/conversations', {
    method: 'POST',
    token,
    body: {
      is_group: true,
      name,
      member_ids: memberIds,
    },
  })
}

export function addGroupMember(token, conversationId, { userId, username }) {
  return apiRequest(`/conversations/${conversationId}/members`, {
    method: 'POST',
    token,
    body: {
      ...(userId ? { user_id: userId } : {}),
      ...(username ? { username } : {}),
    },
  })
}

export function removeGroupMember(token, conversationId, memberUserId) {
  return apiRequest(`/conversations/${conversationId}/members/${memberUserId}`, {
    method: 'DELETE',
    token,
  })
}

export function markConversationReceipts(token, conversationId, { deliveredSeq = 0, readSeq = 0 }) {
  return apiRequest(`/conversations/${conversationId}/receipts`, {
    method: 'POST',
    token,
    body: {
      delivered_seq: deliveredSeq,
      read_seq: readSeq,
    },
  })
}

export function fetchConversationMessages(
  token,
  conversationId,
  { before, after, afterSeq, limit } = {}
) {
  const params = new URLSearchParams()
  if (before !== undefined && before !== null) {
    params.set('before', String(before))
  }
  const effectiveAfter = after ?? afterSeq
  if (effectiveAfter !== undefined && effectiveAfter !== null) {
    params.set('after', String(effectiveAfter))
  }
  if (limit !== undefined && limit !== null) {
    params.set('limit', String(limit))
  }
  const qs = params.toString()
  const suffix = qs ? `?${qs}` : ''
  return apiRequest(`/conversations/${conversationId}/messages${suffix}`, { token })
}

export function sendConversationMessage(token, conversationId, content, clientMsgId) {
  return apiRequest(`/conversations/${conversationId}/messages`, {
    method: 'POST',
    token,
    body: {
      content,
      ...(clientMsgId ? { client_msg_id: clientMsgId } : {}),
    },
  })
}
