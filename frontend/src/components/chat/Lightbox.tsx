import { useCallback, useEffect } from 'react'
import { createPortal } from 'react-dom'
import { ChevronLeft, ChevronRight, X } from 'lucide-react'

export interface GalleryImage {
  src: string
  alt: string
  video?: boolean
}

// Fullscreen image viewer for the transcript. The whole chat's images are
// passed as a flat list so ←/→ pages across every image regardless of which
// message bubble it came from. index === null means closed.
export function Lightbox({
  images,
  index,
  onIndexChange,
  onClose,
}: {
  images: GalleryImage[]
  index: number | null
  onIndexChange: (i: number) => void
  onClose: () => void
}) {
  const open = index != null && index >= 0 && index < images.length
  const count = images.length

  const go = useCallback(
    (delta: number) => {
      if (index == null || count === 0) return
      onIndexChange((index + delta + count) % count)
    },
    [index, count, onIndexChange],
  )

  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
      else if (e.key === 'ArrowRight') go(1)
      else if (e.key === 'ArrowLeft') go(-1)
    }
    window.addEventListener('keydown', onKey)
    // The viewer owns the screen — freeze the transcript behind it.
    const prevOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      window.removeEventListener('keydown', onKey)
      document.body.style.overflow = prevOverflow
    }
  }, [open, go, onClose])

  if (!open) return null
  const cur = images[index]
  const many = count > 1

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-label="Image viewer"
      onClick={onClose}
      className="fixed inset-0 z-[100] flex items-center justify-center bg-black/85 backdrop-blur-sm animate-in fade-in-0"
    >
      <button
        type="button"
        onClick={onClose}
        aria-label="Close"
        className="absolute right-3 top-3 flex size-10 items-center justify-center rounded-full text-white/80 transition-colors hover:bg-white/10 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/40"
      >
        <X size={22} />
      </button>

      {many && (
        <span className="absolute left-1/2 top-4 -translate-x-1/2 select-none rounded-full bg-black/40 px-3 py-1 type-meta font-medium text-white/80">
          {index + 1} / {count}
        </span>
      )}

      {many && (
        <button
          type="button"
          aria-label="Previous image"
          onClick={(e) => {
            e.stopPropagation()
            go(-1)
          }}
          className="absolute left-2 flex size-11 items-center justify-center rounded-full text-white/80 transition-colors hover:bg-white/10 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/40 md:left-4"
        >
          <ChevronLeft size={30} />
        </button>
      )}

      {cur.video ? (
        <video
          key={cur.src}
          src={cur.src}
          aria-label={cur.alt}
          controls
          autoPlay
          playsInline
          onClick={(e) => e.stopPropagation()}
          className="max-h-[90vh] max-w-[92vw] rounded-lg shadow-2xl"
        />
      ) : (
        <img
          src={cur.src}
          alt={cur.alt}
          referrerPolicy="no-referrer"
          onClick={(e) => e.stopPropagation()}
          className="max-h-[90vh] max-w-[92vw] rounded-lg object-contain shadow-2xl"
        />
      )}

      {many && (
        <button
          type="button"
          aria-label="Next image"
          onClick={(e) => {
            e.stopPropagation()
            go(1)
          }}
          className="absolute right-2 flex size-11 items-center justify-center rounded-full text-white/80 transition-colors hover:bg-white/10 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/40 md:right-4"
        >
          <ChevronRight size={30} />
        </button>
      )}
    </div>,
    document.body,
  )
}
