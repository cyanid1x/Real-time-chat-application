import { useState } from 'react'

export default function Avatar({
  username = '?',
  avatarUrl = '',
  size = 'md',
  online,
}) {
  const [failedUrl, setFailedUrl] = useState('')
  const initial = (username.trim()[0] || '?').toUpperCase()
  const showImage = Boolean(avatarUrl && avatarUrl !== failedUrl)
  const showPresence = typeof online === 'boolean'

  return (
    <span className="avatar-wrap" aria-hidden="true">
      <span className={`avatar avatar-${size}`}>
        {showImage ? (
          <img
            src={avatarUrl}
            alt=""
            onError={() => setFailedUrl(avatarUrl)}
          />
        ) : (
          <span>{initial}</span>
        )}
      </span>
      {showPresence && (
        <span
          className={`presence-dot ${online ? 'presence-online' : 'presence-offline'}`}
        />
      )}
    </span>
  )
}
