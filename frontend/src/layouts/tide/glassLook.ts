import { rangePref } from '@/lib/rangePref'

// How the islands read over the wallpaper, per device: the tint's opacity (%), the frost's blur (px)
// and how far the wallpaper is dimmed (%). GlassFrame hands them to glass.css as custom properties.
export const glassOpacity = rangePref('glassOpacity', 58, 0, 100)
export const glassBlur = rangePref('glassBlur', 24, 0, 48)
export const glassDim = rangePref('glassDim', 0, 0, 80)

export function resetGlassLook() {
  for (const pref of [glassOpacity, glassBlur, glassDim]) pref.set(pref.fallback)
}
