import { createContext, useContext } from 'react'
import { boolPref } from '@/lib/boolPref'
import { persistedStore } from '@/lib/storage'

// A conversation's stage shows one view: 'chat', 'terminal', or a module's StageTab id. It lives in
// the URL (?view=) so a link can open a chat on its diff; a view the chat doesn't offer reads as home.
export const CHAT_VIEW = 'chat'
export const TERMINAL_VIEW = 'terminal'

export const opensOnTerminal = boolPref('chatOpensOnTerminal', false)

export const MAX_CHAT_VIEWS = 200

export const chatViews = persistedStore<Record<string, string>>('chatViews', {
  parse: (raw) => {
    if (!raw) return {}
    try {
      const parsed = JSON.parse(raw) as unknown
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
      const out: Record<string, string> = {}
      for (const [k, v] of Object.entries(parsed)) {
        if (k && typeof v === 'string' && v) out[k] = v
      }
      return out
    } catch {
      return {}
    }
  },
  serialize: JSON.stringify,
  crossTab: true,
  removeWhen: (v) => Object.keys(v).length === 0,
})

// Stores only overrides from home so changing opensOnTerminal still applies to untouched chats.
export function rememberChatView(chatId: string, view: string, home: string): void {
  const prev = chatViews.get()
  if (view === home) {
    if (!(chatId in prev)) return
    const next = { ...prev }
    delete next[chatId]
    chatViews.set(next)
    return
  }
  const prevKeys = Object.keys(prev)
  if (prev[chatId] === view && prevKeys.at(-1) === chatId) return
  const next: Record<string, string> = {}
  for (const [k, v] of Object.entries(prev)) {
    if (k !== chatId) next[k] = v
  }
  next[chatId] = view
  const keys = Object.keys(next)
  if (keys.length > MAX_CHAT_VIEWS) {
    for (const k of keys.slice(0, keys.length - MAX_CHAT_VIEWS)) delete next[k]
  }
  chatViews.set(next)
}

export function useRememberedChatView(chatId: string): string | undefined {
  return chatViews.use()[chatId]
}

// homeView is the view a chat shows when its URL names none, and the one that leaves ?view= out:
// the terminal for a reader who opens chats there, where the chat has one.
export function homeView(hasTerminal: boolean, terminalFirst: boolean): string {
  return hasTerminal && terminalFirst ? TERMINAL_VIEW : CHAT_VIEW
}

export interface StageControls {
  // open shows a view and merges params (which PR, which file) into the URL; '' drops one.
  open: (view: string, params?: Record<string, string>) => void
  // send queues text as the reader's next message in this chat; absent where it can take none.
  send?: (text: string) => void
}

const StageControlsContext = createContext<StageControls | null>(null)
export const StageControlsProvider = StageControlsContext.Provider

// useStageControls is null where a conversation has no stage of its own: a pane docked beside the
// routed chat, or a transcript rendered outside one.
export function useStageControls(): StageControls | null {
  return useContext(StageControlsContext)
}
