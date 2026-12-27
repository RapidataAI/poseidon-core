const DURATION_MS = 180

type Glide = { target: number; frame: number }
const glides = new WeakMap<HTMLElement, Glide>()

const easeOut = (t: number) => 1 - (1 - t) ** 3

// A press during a glide extends its target, so `d d` travels a full page instead
// of restarting from mid-flight. Returns the clamped scrollTop the glide ends on.
export function glideBy(el: HTMLElement, by: number): number {
  const prev = glides.get(el)
  if (prev) cancelAnimationFrame(prev.frame)
  const max = el.scrollHeight - el.clientHeight
  const target = Math.max(0, Math.min(max, (prev?.target ?? el.scrollTop) + by))
  if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
    glides.delete(el)
    el.scrollTop = target
    return target
  }
  const from = el.scrollTop
  const start = performance.now()
  const glide: Glide = { target, frame: 0 }
  const step = (now: number) => {
    const t = Math.min(1, (now - start) / DURATION_MS)
    el.scrollTop = from + (target - from) * easeOut(t)
    if (t < 1) glide.frame = requestAnimationFrame(step)
    else glides.delete(el)
  }
  glide.frame = requestAnimationFrame(step)
  glides.set(el, glide)
  return target
}
