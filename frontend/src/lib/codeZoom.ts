import { rangePref } from '@/lib/rangePref'

// Percent applied to code only: blocks marked data-zoom-code and the diff tables, never the prose around them.
export const codeZoom = rangePref('codeZoom', 100, 50, 250)

export function applyCodeZoom(percent: number = codeZoom.get()) {
  document.documentElement.style.setProperty('--code-zoom', String(percent / 100))
}

export function setCodeZoom(percent: number) {
  codeZoom.set(percent)
  applyCodeZoom()
}

// A wheel notch (~100px) moves 10%; a trackpad pinch sends many small deltas, each a percent or two.
const PER_PIXEL = 0.001
const MAX_STEP_PX = 100
const LINE_PX = 16

export function zoomForWheel(current: number, deltaY: number, deltaMode: number): number {
  const px = deltaMode === 1 ? deltaY * LINE_PX : deltaY
  const clamped = Math.max(-MAX_STEP_PX, Math.min(MAX_STEP_PX, px))
  return Math.min(codeZoom.max, Math.max(codeZoom.min, current * Math.exp(-clamped * PER_PIXEL)))
}
