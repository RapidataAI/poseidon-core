import { useState } from 'react'
import { avatarSrc, useAvatars } from '@/api/hooks'
import { avatarColor, initials } from '@/lib/format'
import { cn } from '@/lib/utils'

interface AvatarProps {
  name?: string | null
  email?: string | null
  // Rendered diameter in pixels; the initials font scales from it.
  sizePx: number
  className?: string
  title?: string
}

// Avatar shows a user's uploaded profile image when they have one, otherwise
// their initials on a deterministic colour derived from their identity (so the
// same person is always the same colour). Email is the stable colour key when
// present — a person keeps their colour whether we know their display name or
// not. The image is only attempted for users present in useAvatars(), so the
// common no-avatar case never fires a failing request.
export function Avatar({ name, email, sizePx, className, title }: AvatarProps) {
  const { data: avatars } = useAvatars()
  const [imgFailed, setImgFailed] = useState(false)

  const label = initials(name || email || '?')
  const colorKey = email || name || '?'
  const tip = title ?? (name || email || undefined)
  const style: React.CSSProperties = { width: sizePx, height: sizePx }
  const base = cn('inline-flex flex-none items-center justify-center overflow-hidden rounded-full', className)

  const version = email ? avatars?.[email.toLowerCase()] : undefined
  if (email && version !== undefined && !imgFailed) {
    return (
      <img
        src={avatarSrc(email, version)}
        alt={label}
        title={tip}
        className={cn(base, 'object-cover')}
        style={style}
        onError={() => setImgFailed(true)}
      />
    )
  }

  return (
    <span
      className={cn(base, 'font-bold text-white')}
      style={{ ...style, background: avatarColor(colorKey), fontSize: Math.max(8, Math.round(sizePx * 0.42)) }}
      title={tip}
    >
      {label}
    </span>
  )
}
