import { useCallback, useEffect, useRef, useState } from 'react'

// The pointer has to rest on a group before its menu opens, so sweeping across
// the bar to the right cluster opens nothing; leaving gets a grace period so a
// diagonal move from the group into its menu does not close it on the way.
export const OPEN_DELAY_MS = 150
export const CLOSE_DELAY_MS = 200

export type NavMenuVia = 'hover' | 'keyboard'

export interface NavMenuState {
  // The group whose menu is open, if any.
  id: string | null
  // How the last menu was opened. It outlives the close, because a menu decides
  // whether to hand focus back to its group as it closes.
  via: NavMenuVia
}

// useNavMenus runs the rail's hover menus: at most one open, opened by resting
// the pointer on a group or by ArrowDown on it. Once one is open, moving to
// another group switches straight away instead of waiting out the delay again.
export function useNavMenus() {
  const [state, setState] = useState<NavMenuState>({ id: null, via: 'hover' })
  // Mirrors whether a menu is open for the handlers, which run outside render.
  const isOpen = useRef(false)
  const openTimer = useRef<number | undefined>(undefined)
  const closeTimer = useRef<number | undefined>(undefined)

  const clearTimers = useCallback(() => {
    window.clearTimeout(openTimer.current)
    window.clearTimeout(closeTimer.current)
  }, [])

  const openMenu = useCallback(
    (id: string, via: NavMenuVia) => {
      clearTimers()
      isOpen.current = true
      setState({ id, via })
    },
    [clearTimers],
  )

  const close = useCallback(() => {
    clearTimers()
    isOpen.current = false
    setState((s) => (s.id === null ? s : { ...s, id: null }))
  }, [clearTimers])

  const leave = useCallback(() => {
    clearTimers()
    if (isOpen.current) closeTimer.current = window.setTimeout(close, CLOSE_DELAY_MS)
  }, [clearTimers, close])

  // A group without a menu (Chat, the open group) still counts as leaving the one that is open.
  const enter = useCallback(
    (id: string, hasMenu: boolean) => {
      if (!hasMenu) return leave()
      if (isOpen.current) return openMenu(id, 'hover')
      clearTimers()
      openTimer.current = window.setTimeout(() => openMenu(id, 'hover'), OPEN_DELAY_MS)
    },
    [clearTimers, leave, openMenu],
  )

  const keep = useCallback(() => window.clearTimeout(closeTimer.current), [])

  useEffect(() => clearTimers, [clearTimers])

  return { openId: state.id, via: state.via, openMenu, close, enter, leave, keep }
}
