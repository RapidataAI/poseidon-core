import { useRef, useState } from 'react'
import { Trash2, Upload } from 'lucide-react'
import { ApiError } from '@/api/client'
import { useAvatars, useDeleteAvatar, useUploadAvatar, useUser } from '@/api/hooks'
import { Avatar } from '@/components/Avatar'
import { Button } from '@/components/ui/button'

const MAX_AVATAR_BYTES = 2 << 20 // mirrors maxAvatarBytes in the gateway

// ProfilePanel lets the signed-in user upload a profile image, shown across the
// dashboard in place of their coloured initials, or remove it to fall back to
// the initials. Disabled (with a notice) on a gateway that has no chat store —
// there's nowhere durable to put the bytes.
export function ProfilePanel() {
  const { data: user } = useUser()
  const { data: avatars } = useAvatars()
  const uploadAvatar = useUploadAvatar()
  const deleteAvatar = useDeleteAvatar()
  const fileRef = useRef<HTMLInputElement>(null)
  const [error, setError] = useState<string | null>(null)

  const hasAvatar = !!(user?.email && avatars?.[user.email.toLowerCase()] !== undefined)
  const busy = uploadAvatar.isPending || deleteAvatar.isPending

  function pick(file: File | undefined) {
    setError(null)
    if (!file) return
    if (!file.type.startsWith('image/')) {
      setError('Please choose an image file.')
      return
    }
    if (file.size > MAX_AVATAR_BYTES) {
      setError('Image is larger than 2 MB.')
      return
    }
    uploadAvatar.mutate(file, {
      onError: (e) =>
        setError(e instanceof ApiError && e.unavailable ? 'Profile images are not available on this gateway.' : 'Upload failed. Please try again.'),
    })
  }

  return (
    <div className="rounded-lg border border-border-hairline p-4">
      <div className="flex items-center gap-4">
        <Avatar name={user?.name} email={user?.email} sizePx={64} />
        <div className="min-w-0 flex-1">
          <p className="truncate type-ui font-medium text-text-strong">{user?.name || user?.email || 'You'}</p>
          <p className="mt-0.5 type-meta text-text-muted">
            {hasAvatar ? 'Your profile image is shown across the dashboard.' : 'Upload an image to replace your initials.'}
          </p>
        </div>
      </div>

      <input
        ref={fileRef}
        type="file"
        accept="image/*"
        className="hidden"
        onChange={(e) => {
          pick(e.target.files?.[0])
          e.target.value = '' // allow re-picking the same file
        }}
      />

      <div className="mt-4 flex items-center gap-2">
        <Button variant="outline" size="sm" disabled={busy} onClick={() => fileRef.current?.click()}>
          <Upload className="size-4" /> {hasAvatar ? 'Replace image' : 'Upload image'}
        </Button>
        {hasAvatar && (
          <Button
            variant="ghost"
            size="sm"
            disabled={busy}
            onClick={() => {
              setError(null)
              deleteAvatar.mutate(undefined, { onError: () => setError('Could not remove the image. Please try again.') })
            }}
          >
            <Trash2 className="size-4" /> Remove
          </Button>
        )}
      </div>

      <p className="mt-2 type-meta text-text-faint">PNG, JPG, GIF or WebP, up to 2 MB.</p>
      {error && <p className="mt-2 type-meta text-status-failed">{error}</p>}
    </div>
  )
}
