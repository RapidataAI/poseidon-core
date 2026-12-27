import { useEffect, useState } from 'react'
import { readRuntimeConfig } from '@/lib/runtimeConfig'
import { LS_PREFIX, ls } from '@/lib/storage'

const POLL_MS = 5 * 60 * 1000

async function fetchBuildId(): Promise<string | null> {
  try {
    const res = await fetch('/build-id', { cache: 'no-store' })
    return res.ok ? (await res.text()).trim() : null
  } catch {
    return null
  }
}

// useLatestBuild returns the build the gateway now serves once it differs from this tab's, else null.
export function useLatestBuild(): string | null {
  const [latest, setLatest] = useState<string | null>(null)

  useEffect(() => {
    const current = readRuntimeConfig().buildId
    if (!current) return
    const check = async () => {
      if (document.visibilityState === 'hidden') return
      const served = await fetchBuildId()
      if (served && served !== current) setLatest(served)
    }
    const timer = window.setInterval(check, POLL_MS)
    document.addEventListener('visibilitychange', check)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', check)
    }
  }, [])

  return latest
}

const SNOOZE_KEY = 'buildSnooze'
const SNOOZE_MS = 60 * 60 * 1000

interface Snooze {
  build: string
  until: number
}

function readSnooze(): Snooze | null {
  try {
    return JSON.parse(ls.get(SNOOZE_KEY) ?? 'null') as Snooze | null
  } catch {
    return null
  }
}

// useBuildSnooze hides a build's banner for an hour in every tab: the snooze lives in localStorage and
// other tabs hear it through the storage event. A newer build is never snoozed.
export function useBuildSnooze(build: string | null): [boolean, () => void] {
  const [snooze, setSnooze] = useState(readSnooze)
  const [now, setNow] = useState(Date.now)

  useEffect(() => {
    const onStorage = (e: StorageEvent) => {
      if (e.key === LS_PREFIX + SNOOZE_KEY) setSnooze(readSnooze())
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [])

  const until = build && snooze?.build === build ? snooze.until : 0
  const active = until > now
  useEffect(() => {
    if (!active) return
    const timer = window.setTimeout(() => setNow(Date.now()), until - Date.now())
    return () => window.clearTimeout(timer)
  }, [active, until])

  const snoozeHour = () => {
    if (!build) return
    const next = { build, until: Date.now() + SNOOZE_MS }
    ls.set(SNOOZE_KEY, JSON.stringify(next))
    setSnooze(next)
    setNow(Date.now())
  }
  return [active, snoozeHour]
}
