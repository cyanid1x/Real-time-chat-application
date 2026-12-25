import { useState } from 'react'

export default function Avatar({ username = '?', avatarUrl = '', size = 'md' }) {
  const [failedUrl, setFailedUrl] = useState('')
  const initial = (username.trim()[0] || '?').toUpperCase()
  const showImage = Boolean(avatarUrl && avatarUrl !== failedUrl)

  return (
    <span className={`avatar avatar-${size}`} aria-hidden="true">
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
  )
}
