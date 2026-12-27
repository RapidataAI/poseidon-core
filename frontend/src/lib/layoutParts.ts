import { createContext, useContext, type ComponentType } from 'react'
import type { Chat, Session } from '@/api/types'
import type { ChatHostGone } from '@/lib/chat'
import type { ChatHeaderProps } from '@/components/chat/ChatHeader'
import type { TerminalScene } from '@/components/chat/terminalScenes'

export interface ChatDetailsProps {
  chat: Chat
  session?: Session
  // Set when the chat's host can no longer take turns; session is then unset.
  gone?: ChatHostGone
}

// Parts of core's pages a layout may swap for its own, set around <Outlet /> (docs/design/themes-and-layouts.md).
export interface LayoutParts {
  ChatHeader?: ComponentType<ChatHeaderProps>
  // 'document' reads each reply as prose under a byline; human turns stay bubbles.
  transcript?: 'bubbles' | 'document'
  // Defaults for every chat list on the page, the phone's full-screen one included.
  chatList?: { compact?: boolean }
  // The chat's details panel: Body replaces its content (the phone's sheet too); fullHeight docks
  // it beside the header instead of under it; defaultOpen opens it on screens wide enough for it.
  drawer?: { title?: string; Body?: ComponentType<ChatDetailsProps>; fullHeight?: boolean; defaultOpen?: boolean }
  // The terminal in this scene's colours, drawn straight on the layout's own glass with no wallpaper or
  // window of its own; the reader's Terminal setting waits meanwhile.
  terminal?: TerminalScene
  // The parts sit on frosted glass, whose root sets --glass-wallpaper, -opacity, -blur, -shade and -tint:
  // a part with a page of its own (a document) paints onto that glass instead of a white page.
  glass?: boolean
}

const Parts = createContext<LayoutParts>({})

export const LayoutPartsProvider = Parts.Provider

export function useLayoutParts(): LayoutParts {
  return useContext(Parts)
}
