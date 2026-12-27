import { useState } from 'react'
import { FileText, Loader2, Maximize2, X } from 'lucide-react'
import type { PendingImage } from '@/lib/composerImages'
import { Lightbox, type GalleryImage } from '@/components/chat/Lightbox'
import { cn } from '@/lib/utils'

// ComposerImages renders the strip of staged attachment chips above a composer's
// text input: images show a local thumbnail that opens fullscreen on click,
// other files a generic file chip; each shows an upload spinner / error tint and
// a remove button. Hidden when nothing is staged.
export function ComposerImages({
  images,
  onRemove,
}: {
  images: PendingImage[]
  onRemove: (localId: string) => void
}) {
  const [lightbox, setLightbox] = useState<number | null>(null)

  // Only previewable images enter the gallery, so ←/→ pages across exactly the
  // chips that can open — galleryIndex maps a chip back to its position.
  const gallery: GalleryImage[] = []
  const galleryIndex = new Map<string, number>()
  for (const im of images) {
    if (!im.isImage || !im.previewUrl) continue
    galleryIndex.set(im.localId, gallery.length)
    gallery.push({ src: im.previewUrl, alt: im.filename })
  }

  if (images.length === 0) return null
  const reason = images.find((im) => im.error)?.error
  return (
    <div className="flex flex-wrap gap-2 px-2 pb-2">
      {images.map((im) => {
        const index = galleryIndex.get(im.localId)
        return (
          <div
            key={im.localId}
            className={cn(
              'group relative size-16 overflow-hidden rounded-lg border border-border-hairline bg-surface-hover',
              im.status === 'error' && 'border-status-failed',
            )}
            title={im.status === 'error' ? im.error || `Upload failed: ${im.filename}` : im.filename}
          >
            {index != null ? (
              <button
                type="button"
                onClick={() => setLightbox(index)}
                aria-label={`Preview ${im.filename}`}
                className="block size-full cursor-zoom-in focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                <img src={im.previewUrl} alt={im.filename} className="size-full object-cover" />
                <span className="absolute inset-0 flex items-center justify-center bg-black/45 text-white opacity-0 transition group-hover:opacity-100">
                  <Maximize2 size={16} />
                </span>
              </button>
            ) : (
              <div className="flex size-full flex-col items-center justify-center gap-1 p-1 text-text-muted">
                <FileText size={20} />
                <span className="w-full truncate text-center text-[9px] leading-tight text-text-faint">
                  {im.filename}
                </span>
              </div>
            )}
            {im.status === 'uploading' && (
              <div className="pointer-events-none absolute inset-0 flex items-center justify-center bg-black/40">
                <Loader2 size={16} className="animate-spin text-white" />
              </div>
            )}
            <button
              type="button"
              onClick={() => onRemove(im.localId)}
              aria-label={`Remove ${im.filename}`}
              className="absolute right-0.5 top-0.5 rounded-full bg-black/55 p-0.5 text-white opacity-0 transition group-hover:opacity-100"
            >
              <X size={12} />
            </button>
          </div>
        )
      })}
      {reason && <p className="type-meta w-full text-status-failed">{reason}</p>}
      <Lightbox
        images={gallery}
        index={lightbox}
        onIndexChange={setLightbox}
        onClose={() => setLightbox(null)}
      />
    </div>
  )
}
