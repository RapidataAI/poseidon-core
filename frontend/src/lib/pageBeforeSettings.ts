import { useEffect } from 'react'
import { useLocation } from 'react-router-dom'

const KEY = 'poseidon.pageBeforeSettings'

// Per tab in sessionStorage: an OAuth connect leaves the SPA and must still know where to come back to.
export function useRememberPageBeforeSettings() {
  const { pathname, search } = useLocation()
  useEffect(() => {
    if (pathname.startsWith('/settings')) return
    try {
      sessionStorage.setItem(KEY, pathname + search)
    } catch {
      /* ignore */
    }
  }, [pathname, search])
}

export function pageBeforeSettings(): string | null {
  try {
    return sessionStorage.getItem(KEY)
  } catch {
    return null
  }
}
