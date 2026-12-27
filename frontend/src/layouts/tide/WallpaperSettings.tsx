import { useRef, useState } from 'react'
import { Check, ImagePlus, Upload, X } from 'lucide-react'
import { TERMINAL_SCENES } from '@/components/chat/terminalScenes'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import {
  CUSTOM_WALLPAPER,
  MAX_CUSTOM_WALLPAPERS,
  addCustomWallpaper,
  chooseCustomWallpaper,
  removeCustomWallpaperLater,
  useCustomWallpaper,
  useCustomWallpapers,
  wallpaperPref,
} from './wallpaper'

const MAX_UPLOAD_BYTES = 25 << 20

type Option = {
  id: string
  label: string
  meta: string
  url?: string
  selected: boolean
  choose?: () => void
  remove?: () => void
}

export function WallpaperSettings() {
  const pick = wallpaperPref.use()
  const images = useCustomWallpapers() ?? []
  const shown = useCustomWallpaper()
  const fileRef = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const ownSelected = pick === CUSTOM_WALLPAPER ? shown : null
  const full = images.length >= MAX_CUSTOM_WALLPAPERS
  const options: Option[] = [
    ...TERMINAL_SCENES.map((s) => ({
      id: s.id,
      label: s.label,
      meta: s.paletteName,
      url: s.wallpaper,
      selected: pick === s.id,
      choose: () => wallpaperPref.set(s.id),
    })),
    ...images.map((img, i) => ({
      id: img.key,
      label: images.length > 1 ? `Your image ${i + 1}` : 'Your image',
      meta: TERMINAL_SCENES[0].paletteName,
      url: img.url,
      selected: ownSelected?.key === img.key,
      choose: () => chooseCustomWallpaper(img.key),
      remove: () => removeCustomWallpaperLater(img.key, images.length > 1 ? `your image ${i + 1}` : 'your image'),
    })),
  ]
  if (!full) {
    options.push({ id: 'add', label: images.length ? 'Add another' : 'Your image', meta: TERMINAL_SCENES[0].paletteName, selected: false })
  }

  async function upload(file: File | undefined) {
    setError(null)
    if (!file) return
    if (!file.type.startsWith('image/')) return setError('Please choose an image file.')
    if (file.size > MAX_UPLOAD_BYTES) return setError('Image is larger than 25 MB.')
    setBusy(true)
    try {
      await addCustomWallpaper(file)
    } catch {
      setError('This browser could not keep the image. Please try another one.')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div>
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        {options.map((o) => (
          <div key={o.id} className="relative">
            <button
              type="button"
              aria-pressed={o.id === 'add' ? undefined : o.selected}
              disabled={o.id === 'add' && busy}
              onClick={() => (o.choose ? o.choose() : fileRef.current?.click())}
              className={cn(
                'relative w-full overflow-hidden rounded-xl border p-3 text-left transition-colors',
                o.selected ? 'border-primary ring-1 ring-primary' : 'border-border-hairline hover:border-border-strong',
              )}
            >
              <span
                aria-hidden="true"
                className="mb-3 flex h-20 items-center justify-center rounded-lg border border-border-strong bg-surface-inset bg-cover bg-center text-text-faint"
                style={o.url ? { backgroundImage: `url(${o.url})` } : undefined}
              >
                {!o.url && <ImagePlus size={20} />}
              </span>
              <span className="block truncate type-ui font-medium text-text-strong">{o.label}</span>
              <span className="block truncate type-meta text-text-faint">{o.meta}</span>
              {o.selected && (
                <span className="absolute right-2 top-2 flex size-5 items-center justify-center rounded-full bg-primary text-primary-foreground">
                  <Check size={13} strokeWidth={3} />
                </span>
              )}
            </button>
            {o.remove && (
              <button
                type="button"
                aria-label={`Remove ${o.label}`}
                title="Remove"
                onClick={o.remove}
                className="absolute left-2 top-2 flex size-6 items-center justify-center rounded-full border border-border-strong bg-surface-inset text-text-strong shadow-sm hover:text-status-failed focus-visible:ring-2 focus-visible:ring-ring"
              >
                <X size={14} strokeWidth={2.5} />
              </button>
            )}
          </div>
        ))}
      </div>

      <input
        ref={fileRef}
        type="file"
        accept="image/*"
        className="hidden"
        onChange={(e) => {
          void upload(e.target.files?.[0])
          e.target.value = ''
        }}
      />
      <div className="mt-4 flex items-center gap-2">
        <Button variant="outline" size="sm" disabled={busy || full} onClick={() => fileRef.current?.click()}>
          <Upload className="size-4" /> {images.length ? 'Add an image' : 'Upload your own'}
        </Button>
      </div>
      <p className="mt-2 type-meta text-text-faint">
        Up to {MAX_CUSTOM_WALLPAPERS} images of 25 MB each, kept on this device and scaled to 2560 px.
      </p>
      {error && <p className="mt-2 type-meta text-status-failed">{error}</p>}
    </div>
  )
}
