const API_BASE = import.meta.env?.VITE_API_URL ?? 'http://localhost:8080'

let unauthorizedListener = null

export function setOnUnauthorized(listener) {
  unauthorizedListener = listener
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

export function fetchConversationMessages(token, conversationId) {
  return apiRequest(`/conversations/${conversationId}/messages`, { token })
}

export function sendConversationMessage(token, conversationId, content) {
  return apiRequest(`/conversations/${conversationId}/messages`, {
    method: 'POST',
    token,
    body: { content },
  })
}
