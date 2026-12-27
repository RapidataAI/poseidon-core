import { useEffect, useState, type RefObject } from 'react'

// A live backdrop-filter blurs the wallpaper again for every frame that changes a pixel over it, each keystroke
// included. The wallpaper stands still, so its blur is drawn once into a bitmap the islands show instead.

const SATURATE = 1.5
// Below this blur a quarter-size bitmap would show its pixels.
const MIN_BLUR = 8
const SCALE = 1 / 4
const RESIZE_MS = 150

interface Look {
  width: number
  height: number
  blur: number
  dim: number
  backdrop: string
}

// drawFrost paints the layout's background (backdrop colour, wallpaper as cover, dimming), blurred and saturated.
async function drawFrost(wallpaper: string, { width, height, blur, dim, backdrop }: Look): Promise<Blob | null> {
  const img = new Image()
  img.src = wallpaper
  await img.decode()
  const w = Math.ceil(width * SCALE)
  const h = Math.ceil(height * SCALE)
  const radius = blur * SCALE
  // The blur reads past the edge, where an empty canvas would darken the rim.
  const pad = Math.ceil(radius * 3)
  const sharp = document.createElement('canvas')
  sharp.width = w + pad * 2
  sharp.height = h + pad * 2
  const from = sharp.getContext('2d')
  const out = document.createElement('canvas')
  out.width = w
  out.height = h
  const to = out.getContext('2d')
  if (!from || !to) return null
  from.fillStyle = backdrop
  from.fillRect(0, 0, sharp.width, sharp.height)
  const cover = (x: number, y: number, cw: number, ch: number) => {
    const k = Math.max(cw / img.naturalWidth, ch / img.naturalHeight)
    const iw = img.naturalWidth * k
    const ih = img.naturalHeight * k
    from.save()
    from.beginPath()
    from.rect(x, y, cw, ch)
    from.clip()
    from.drawImage(img, x + (cw - iw) / 2, y + (ch - ih) / 2, iw, ih)
    from.restore()
  }
  cover(0, 0, sharp.width, sharp.height)
  cover(pad, pad, w, h)
  from.globalAlpha = dim / 100
  from.fillRect(0, 0, sharp.width, sharp.height)
  to.filter = `blur(${radius}px) saturate(${SATURATE})`
  to.drawImage(sharp, -pad, -pad)
  return new Promise((resolve) => out.toBlob(resolve))
}

// Safari has no canvas filter; it keeps the live one.
function canFilterCanvas(): boolean {
  return typeof CanvasRenderingContext2D !== 'undefined' && 'filter' in CanvasRenderingContext2D.prototype
}

// useFrost is the URL of the blurred background of root, or undefined while the live backdrop-filter has to stand in.
export function useFrost(root: RefObject<HTMLElement | null>, wallpaper: string, blur: number, dim: number): string | undefined {
  const key = `${wallpaper}|${blur}|${dim}`
  const [frost, setFrost] = useState<{ key: string; url: string }>()
  useEffect(() => {
    const el = root.current
    if (!el || !wallpaper || blur < MIN_BLUR || !canFilterCanvas()) return
    let live = true
    let run = 0
    const draw = async () => {
      const mine = ++run
      const { width, height } = el.getBoundingClientRect()
      if (!width || !height) return
      const backdrop = getComputedStyle(el).backgroundColor
      // A wallpaper that cannot be drawn keeps the live blur.
      const blob = await drawFrost(wallpaper, { width, height, blur, dim, backdrop }).catch(() => null)
      if (live && mine === run) setFrost(blob ? { key, url: URL.createObjectURL(blob) } : undefined)
    }
    let timer: ReturnType<typeof setTimeout> | undefined
    // Observing reports the first size at once, which draws the first frost.
    const observer = new ResizeObserver(() => {
      clearTimeout(timer)
      timer = setTimeout(() => void draw(), RESIZE_MS)
    })
    observer.observe(el)
    return () => {
      live = false
      clearTimeout(timer)
      observer.disconnect()
    }
  }, [root, wallpaper, blur, dim, key])
  const url = frost?.url
  useEffect(() => () => void (url && URL.revokeObjectURL(url)), [url])
  return frost?.key === key ? url : undefined
}
