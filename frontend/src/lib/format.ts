export function initials(name: string): string {
  const parts = name.trim().split(/[\s@.]+/).filter(Boolean)
  if (parts.length === 0) return '?'
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase()
  return (parts[0][0] + parts[parts.length - 1][0]).toUpperCase()
}

// Compact token count for the context-size readout (e.g. 980 → "980",
// 142318 → "142k", 1_240_000 → "1.24M"). Under 1k stays exact so a small
// context reads honestly; k/M keep one significant fractional digit.
export function formatTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0'
  if (n < 1000) return String(Math.round(n))
  if (n < 1_000_000) {
    const k = n / 1000
    return `${k < 10 ? k.toFixed(1) : Math.round(k)}k`
  }
  return `${(n / 1_000_000).toFixed(2)}M`
}

// Deterministic HSL avatar colour from a key (name/email).
export function avatarColor(key: string): string {
  let hash = 0
  for (let i = 0; i < key.length; i++) hash = (hash * 31 + key.charCodeAt(i)) | 0
  const hue = Math.abs(hash) % 360
  return `hsl(${hue} 55% 38%)`
}

// Relative "time ago" (e.g. "3m", "2h", "5d", "just now").
export function timeAgo(iso?: string): string {
  if (!iso) return ''
  const then = new Date(iso).getTime()
  if (Number.isNaN(then)) return ''
  const secs = Math.max(0, (Date.now() - then) / 1000)
  if (secs < 45) return 'just now'
  if (secs < 90) return '1m'
  const mins = secs / 60
  if (mins < 60) return `${Math.round(mins)}m`
  const hrs = mins / 60
  if (hrs < 24) return `${Math.round(hrs)}h`
  const days = hrs / 24
  if (days < 7) return `${Math.round(days)}d`
  const weeks = days / 7
  if (weeks < 5) return `${Math.round(weeks)}w`
  return `${Math.round(days / 30)}mo`
}

// isFuture reports whether an ISO instant has yet to pass — for a deadline the
// server reported that may have lapsed since.
export function isFuture(iso?: string): boolean {
  if (!iso) return false
  const t = new Date(iso).getTime()
  return !Number.isNaN(t) && t > Date.now()
}

// timeAgo's forward twin: how long until an instant ("in 3h", "in 12m"), for a
// deadline the user is waiting on rather than an event already past.
export function timeUntil(iso?: string): string {
  if (!iso) return ''
  const then = new Date(iso).getTime()
  if (Number.isNaN(then)) return ''
  const mins = (then - Date.now()) / 60000
  if (mins <= 0) return 'now'
  if (mins < 60) return `${Math.max(1, Math.round(mins))}m`
  const hrs = mins / 60
  if (hrs < 24) return `${Math.round(hrs * 10) / 10}h`
  return `${Math.round(hrs / 24)}d`
}

// Tight elapsed duration since an instant (e.g. "2m30s", "1h05m") for the
// working/idle indicators.
export function compactDuration(iso?: string): string {
  if (!iso) return ''
  const start = new Date(iso).getTime()
  if (Number.isNaN(start)) return ''
  let s = Math.max(0, Math.floor((Date.now() - start) / 1000))
  const h = Math.floor(s / 3600)
  s -= h * 3600
  const m = Math.floor(s / 60)
  s -= m * 60
  if (h > 0) return `${h}h${String(m).padStart(2, '0')}m`
  if (m > 0) return `${m}m${String(s).padStart(2, '0')}s`
  return `${s}s`
}

// Elapsed wall-clock from a millisecond duration, spelled out for the chat turn
// timer (e.g. "2m 03s", "45s", "1h 05m"). Distinct from compactDuration, which
// takes an ISO instant and omits the space.
export function formatElapsed(ms: number): string {
  let s = Math.max(0, Math.floor(ms / 1000))
  const h = Math.floor(s / 3600)
  s -= h * 3600
  const m = Math.floor(s / 60)
  s -= m * 60
  if (h > 0) return `${h}h ${String(m).padStart(2, '0')}m`
  if (m > 0) return `${m}m ${String(s).padStart(2, '0')}s`
  return `${s}s`
}

// How long one tool call ran, short enough for a table column: "84ms", "3.2s", "42s", "2m 05s".
export function formatToolDuration(ms: number): string {
  if (ms < 1000) return `${Math.max(0, Math.round(ms))}ms`
  if (ms < 10_000) return `${(Math.floor(ms / 100) / 10).toFixed(1)}s`
  return formatElapsed(ms)
}

// Built once: toLocale*String with options builds a new Intl.DateTimeFormat on every call, once per bubble or row.
const CLOCK_TIME = new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' })
const DAY_LABEL = new Intl.DateTimeFormat(undefined, { weekday: 'short', month: 'short', day: 'numeric' })
const DAY_LABEL_YEAR = new Intl.DateTimeFormat(undefined, { weekday: 'short', month: 'short', day: 'numeric', year: 'numeric' })

// Wall-clock time of day (e.g. "2:45 PM"), locale-aware — for transcript bubbles.
export function clockTime(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return CLOCK_TIME.format(d)
}

// Stable calendar-day key (local time) used to detect day changes between
// consecutive transcript messages.
export function dayKey(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`
}

// Human day label for transcript date separators: Today / Yesterday / a full
// date for anything older.
export function dayLabel(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const bucket = dayBucket(iso)
  if (bucket === 'Today') return 'Today'
  if (bucket === 'Yesterday') return 'Yesterday'
  const sameYear = d.getFullYear() === new Date().getFullYear()
  return (sameYear ? DAY_LABEL : DAY_LABEL_YEAR).format(d)
}

export type DayBucket = 'Today' | 'Yesterday' | 'This week' | 'Last week' | 'Earlier'

const startOfDay = (x: Date) => new Date(x.getFullYear(), x.getMonth(), x.getDate())

// Monday of the calendar week containing x, at 00:00 local. Monday-start rather
// than locale-derived so every viewer sees the same grouping as the team.
export function startOfWeek(x: Date): Date {
  const d = startOfDay(x)
  const mondayOffset = (d.getDay() + 6) % 7
  d.setDate(d.getDate() - mondayOffset)
  return d
}

// Bucket an ISO timestamp into the sidebar's day groups. "This week" / "Last
// week" are real calendar weeks, not rolling 7-day windows, so a chat crosses
// into "Last week" when the week flips rather than N days after it happened.
export function dayBucket(iso?: string): DayBucket {
  if (!iso) return 'Earlier'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return 'Earlier'
  const now = new Date()
  const dayMs = 86400000
  const diffDays = Math.round((startOfDay(now).getTime() - startOfDay(d).getTime()) / dayMs)
  if (diffDays <= 0) return 'Today'
  if (diffDays === 1) return 'Yesterday'
  const thisWeek = startOfWeek(now)
  if (d >= thisWeek) return 'This week'
  const lastWeek = new Date(thisWeek)
  lastWeek.setDate(lastWeek.getDate() - 7)
  if (d >= lastWeek) return 'Last week'
  return 'Earlier'
}


