// MemoryState mirrors GET /api/memory: the caller's agent memory; history lives under pack.
export interface MemoryState {
  pack: string
  rev: number
  files: { path: string; body: string }[]
}

// LessonSharing mirrors GET /api/memory/lessons: whether the caller's dreams nominate lessons for the org.
export interface LessonSharing {
  share: boolean
}

export type LessonStatus = 'open' | 'live' | 'retired' | 'promoted' | 'dismissed'

// Lesson is a rule agents learned and how it is doing; the counts are people, never names.
export interface Lesson {
  id: number
  target: string // "org" or "repo:<owner>/<name>"
  body: string
  status: LessonStatus
  trigger?: string // the regular expression a shell command must match for it to be shown
  reason?: string // why it left, or lost its trigger
  since: string
  holders: number
  helped: number
  off: number
  wrong: number
}

// Lessons mirrors GET /api/memory/lessons/all: the live ones, and all of them for who manages the org pack.
export interface Lessons {
  canDismiss: boolean
  canPromote: boolean
  lessons: Lesson[]
}
