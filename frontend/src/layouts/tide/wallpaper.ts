import { useEffect, useMemo, useSyncExternalStore } from 'react'
import { TERMINAL_SCENES, type TerminalScene } from '@/components/chat/terminalScenes'
import { choicePref } from '@/lib/choicePref'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import { ls } from '@/lib/storage'

// Each preset is a terminal scene's wallpaper; the reader's own images take the first scene's colours.
export const CUSTOM_WALLPAPER = 'custom'

export const wallpaperPref = choicePref('glassWallpaper', TERMINAL_SCENES[0].id, [
  ...TERMINAL_SCENES.map((s) => s.id),
  CUSTOM_WALLPAPER,
])

// The reader's own images live in IndexedDB, per device: a photo outgrows localStorage's quota.
// Keys sort in upload order; 'custom' is the single image kept before there could be several.
const DB = 'poseidon-glass'
const STORE = 'wallpaper'
const PICKED = 'glassWallpaperImage'
const MAX_EDGE = 2560
export const MAX_CUSTOM_WALLPAPERS = 8

function request<T>(mode: IDBTransactionMode, run: (store: IDBObjectStore) => IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    const open = indexedDB.open(DB, 1)
    open.onupgradeneeded = () => open.result.createObjectStore(STORE)
    open.onerror = () => reject(open.error)
    open.onsuccess = () => {
      const req = run(open.result.transaction(STORE, mode).objectStore(STORE))
      req.onsuccess = () => resolve(req.result)
      req.onerror = () => reject(req.error)
    }
  })
}

export type CustomWallpaper = { key: string; url: string }

// undefined until read.
let images: CustomWallpaper[] | undefined
let picked = ls.get(PICKED)
let reading: Promise<void> | undefined
const listeners = new Set<() => void>()

function emit() {
  for (const l of listeners) l()
}

function subscribe(listener: () => void) {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

async function load() {
  const [keys, blobs] = await Promise.all([
    request<IDBValidKey[]>('readonly', (s) => s.getAllKeys()),
    request<Blob[]>('readonly', (s) => s.getAll()),
  ])
  for (const img of images ?? []) URL.revokeObjectURL(img.url)
  images = keys.map((key, i) => ({ key: String(key), url: URL.createObjectURL(blobs[i]) }))
  emit()
}

function readImages() {
  reading ??= load().catch(() => {
    images = []
    emit()
  })
  return reading
}

function pickImage(key: string) {
  picked = key
  ls.set(PICKED, key)
  emit()
  wallpaperPref.set(CUSTOM_WALLPAPER)
}

// A photo comes back at most MAX_EDGE on its long side; an image the browser can't redraw is kept as is.
async function shrink(file: File): Promise<Blob> {
  try {
    const bitmap = await createImageBitmap(file)
    const scale = Math.min(1, MAX_EDGE / Math.max(bitmap.width, bitmap.height))
    const canvas = document.createElement('canvas')
    canvas.width = Math.round(bitmap.width * scale)
    canvas.height = Math.round(bitmap.height * scale)
    canvas.getContext('2d')?.drawImage(bitmap, 0, 0, canvas.width, canvas.height)
    bitmap.close()
    const blob = await new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, 'image/webp', 0.86))
    return blob ?? file
  } catch {
    return file
  }
}

export async function addCustomWallpaper(file: File) {
  await readImages()
  const blob = await shrink(file)
  const key = `img-${Date.now().toString(36)}`
  await request('readwrite', (s) => s.put(blob, key))
  images = [...(images ?? []), { key, url: URL.createObjectURL(blob) }]
  pickImage(key)
}

export function chooseCustomWallpaper(key: string) {
  pickImage(key)
}

export const REMOVE_WALLPAPER = 'wallpaper.remove'

// The image leaves the picker and the backdrop at once and IndexedDB after the undo window.
export function removeCustomWallpaperLater(key: string, label: string) {
  actLater(REMOVE_WALLPAPER, [key], `Removed ${label}`, () => removeCustomWallpaper(key))
}

async function removeCustomWallpaper(key: string) {
  await request('readwrite', (s) => s.delete(key))
  const gone = images?.find((img) => img.key === key)
  if (gone) URL.revokeObjectURL(gone.url)
  images = images?.filter((img) => img.key !== key)
  emit()
  if (wallpaperPref.get() === CUSTOM_WALLPAPER && !images?.length) wallpaperPref.set(TERMINAL_SCENES[0].id)
}

export function useCustomWallpapers(): CustomWallpaper[] | undefined {
  useEffect(() => {
    void readImages()
  }, [])
  const all = useSyncExternalStore(subscribe, () => images)
  const removing = usePendingIds(REMOVE_WALLPAPER)
  return useMemo(() => all?.filter((img) => !removing.has(img.key)), [all, removing])
}

// The own image on show while the pick is CUSTOM_WALLPAPER: the one picked last, else the first kept.
export function useCustomWallpaper(): CustomWallpaper | null | undefined {
  const all = useCustomWallpapers()
  const key = useSyncExternalStore(subscribe, () => picked)
  if (!all) return undefined
  return all.find((img) => img.key === key) ?? all[0] ?? null
}

export function useWallpaperScene(): TerminalScene {
  const pick = wallpaperPref.use()
  return TERMINAL_SCENES.find((s) => s.id === pick) ?? TERMINAL_SCENES[0]
}

// useWallpaper is the image behind the Glass theme: the picked preset, or the reader's own once it
// is read ('' meanwhile, so the backdrop colour shows rather than a preset that then swaps out).
export function useWallpaper(): string {
  const pick = wallpaperPref.use()
  const custom = useCustomWallpaper()
  const scene = useWallpaperScene()
  if (pick !== CUSTOM_WALLPAPER) return scene.wallpaper
  return custom === undefined ? '' : (custom?.url ?? scene.wallpaper)
}
