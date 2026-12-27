import { useCallback, useState } from 'react'
import { uploadChatImage } from '@/api/hooks'
import { ApiError } from '@/api/client'
import type { PromptImage } from '@/api/types'

// PendingImage is one attachment staged in a composer: uploaded immediately on
// paste/drop, shown as a chip, and only sent (by id) once the message is sent.
// previewUrl is a local objectURL for an image thumbnail (empty for non-image
// files, which render as a generic file chip); the caller revokes it via
// clear()/remove(). Named "Image" for historical reasons — it carries any file.
export interface PendingImage {
  localId: string
  previewUrl: string
  status: 'uploading' | 'ready' | 'error'
  id?: string // server attachment id, set once the upload completes
  filename: string
  mime: string
  isImage: boolean
  /** Why the upload failed, when the gateway said. */
  error?: string
}

function uploadFailure(err: unknown): string | undefined {
  return err instanceof ApiError && err.status === 503 ? err.message : undefined
}

// localKey generates a client-side key for a pending image. crypto.randomUUID is
// available in every browser the dashboard targets; the fallback keeps a dev
// build in an old jsdom from throwing.
function localKey(): string {
  if (typeof crypto !== 'undefined' && crypto.randomUUID) return crypto.randomUUID()
  return Math.random().toString(36).slice(2)
}

// useComposerImages manages a single composer's staged images: it uploads each
// pasted/dropped file up front (so send is instant), tracks per-file status for
// the chip strip, and exposes readyImages() — the uploaded references to attach
// to the outgoing prompt. State is per-composer; the follow-up and new-chat
// composers each own one instance.
export function useComposerImages() {
  const [images, setImages] = useState<PendingImage[]>([])

  const addFiles = useCallback((files: Iterable<File>) => {
    for (const file of Array.from(files)) {
      const localId = localKey()
      const isImage = file.type.startsWith('image/')
      const previewUrl = isImage ? URL.createObjectURL(file) : ''
      setImages((prev) => [
        ...prev,
        { localId, previewUrl, status: 'uploading', filename: file.name, mime: file.type, isImage },
      ])
      uploadChatImage(file)
        .then((res) =>
          setImages((prev) =>
            prev.map((im) =>
              im.localId === localId
                ? { ...im, status: 'ready', id: res.id, filename: res.filename || im.filename, mime: res.mime || im.mime }
                : im,
            ),
          ),
        )
        .catch((err: unknown) =>
          setImages((prev) =>
            prev.map((im) => (im.localId === localId ? { ...im, status: 'error', error: uploadFailure(err) } : im)),
          ),
        )
    }
  }, [])

  const remove = useCallback((localId: string) => {
    setImages((prev) => {
      const target = prev.find((im) => im.localId === localId)
      if (target?.previewUrl) URL.revokeObjectURL(target.previewUrl)
      return prev.filter((im) => im.localId !== localId)
    })
  }, [])

  const clear = useCallback(() => {
    setImages((prev) => {
      prev.forEach((im) => im.previewUrl && URL.revokeObjectURL(im.previewUrl))
      return []
    })
  }, [])

  // readyImages returns the references for uploaded images only; an image still
  // uploading (or failed) is excluded, so a send never references missing bytes.
  const readyImages = useCallback(
    (): PromptImage[] =>
      images
        .filter((im) => im.status === 'ready' && im.id)
        .map((im) => ({ id: im.id as string, filename: im.filename, mime: im.mime })),
    [images],
  )

  // flush is called on send: it returns the uploaded references plus their
  // preview objectURLs, then clears the composer. Ownership of the ready preview
  // URLs is TRANSFERRED to the caller (used for the optimistic echo and revoked
  // there); only the non-ready previews are revoked here.
  const flush = useCallback((): { images: PromptImage[]; previews: string[] } => {
    const ready = images.filter((im) => im.status === 'ready' && im.id)
    const result = {
      images: ready.map((im) => ({ id: im.id as string, filename: im.filename, mime: im.mime })),
      // Only image previews echo optimistically; non-image files reappear as
      // chips once the persisted message replaces the echo.
      previews: ready.filter((im) => im.previewUrl).map((im) => im.previewUrl),
    }
    setImages((prev) => {
      prev
        .filter((im) => !(im.status === 'ready' && im.id))
        .forEach((im) => im.previewUrl && URL.revokeObjectURL(im.previewUrl))
      return []
    })
    return result
  }, [images])

  // take empties the composer like flush, but hands over the uploaded entries
  // themselves, previews alive, so a caller can give them back with restore.
  const take = useCallback((): PendingImage[] => {
    const ready = images.filter((im) => im.status === 'ready' && im.id)
    setImages((prev) => {
      prev.filter((im) => !ready.includes(im)).forEach((im) => im.previewUrl && URL.revokeObjectURL(im.previewUrl))
      return []
    })
    return ready
  }, [images])

  const restore = useCallback((back: PendingImage[]) => setImages((prev) => [...back, ...prev]), [])

  return {
    images,
    addFiles,
    remove,
    clear,
    flush,
    take,
    restore,
    readyImages,
    uploading: images.some((im) => im.status === 'uploading'),
    hasReady: images.some((im) => im.status === 'ready'),
  }
}

// imageFilesFromPaste extracts any files from a clipboard paste event (images or
// other attachments). Named for history — it no longer filters to images.
export function imageFilesFromPaste(e: React.ClipboardEvent): File[] {
  const out: File[] = []
  for (const item of Array.from(e.clipboardData?.items ?? [])) {
    if (item.kind === 'file') {
      const f = item.getAsFile()
      if (f) out.push(f)
    }
  }
  return out
}

// imageFilesFromDrop extracts any files from a drag-and-drop event.
export function imageFilesFromDrop(e: React.DragEvent): File[] {
  return Array.from(e.dataTransfer?.files ?? [])
}
