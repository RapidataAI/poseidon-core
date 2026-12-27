import { boolPref } from '@/lib/boolPref'

// Whether the side view floats over the transcript instead of docking beside it; the reader switches it from either.
export const besideFloating = boolPref('besideChatFloating', false)
export const splitCollapsed = boolPref('besideChatCollapsed', false)
export const floatMinimized = boolPref('besideChatMinimized', false)

// The side view docks only while the transcript keeps 400px beside its 360px column; narrower, it floats.
export const besideDocks = (room: number) => room >= 400 + 360
