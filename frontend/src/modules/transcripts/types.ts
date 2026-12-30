// Wire types for /api/transcripts (gateway/modules/transcripts).

export interface TranscriptSnapshot {
  updatedAt: string
  size: number
  harness: string
}

// The agent one chat ran on; model and effort are absent for a snapshot older than the record of them.
export interface TranscriptAgent {
  harness: string
  model?: string
  effort?: string
}

export interface TranscriptStatus {
  // The chat's vessel's latest archived conversation; null when it never uploaded one.
  snapshot: TranscriptSnapshot | null
  agent?: TranscriptAgent
  // A snapshot the viewer may start a vessel from: anyone else's chat, or their own once its vessel is gone.
  restorable: boolean
  // Their own chat, restorable once its still-existing vessel is gone.
  pending: boolean
  // No snapshot restores it: the new agent starts from the chat's recorded messages instead.
  fromMessages?: boolean
}

export interface RestoredChat {
  vessel: string
  chatId: string
}
