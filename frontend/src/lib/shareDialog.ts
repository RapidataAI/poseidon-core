import { useSyncExternalStore } from 'react'

export type SharePage = 'access' | 'session'

// Which chat the one Share dialog is open on, and on which page; every entry point opens it here, ShareDialogHost draws it.
let open: { chatId: string | null; page: SharePage } = { chatId: null, page: 'access' }
const listeners = new Set<() => void>()

function setOpen(chatId: string | null, page: SharePage) {
  if (chatId === open.chatId && page === open.page) return
  open = { chatId, page }
  for (const l of listeners) l()
}

export function openShareDialog(chatId: string, page: SharePage = 'access'): void {
  setOpen(chatId, page)
}

export function closeShareDialog(): void {
  setOpen(null, 'access')
}

export function setSharePage(page: SharePage): void {
  setOpen(open.chatId, page)
}

function subscribe(l: () => void) {
  listeners.add(l)
  return () => {
    listeners.delete(l)
  }
}

export function isShareDialogOpen(): boolean {
  return open.chatId !== null
}

export function useShareDialogChatId(): string | null {
  return useSyncExternalStore(subscribe, () => open.chatId)
}

export function useSharePage(): SharePage {
  return useSyncExternalStore(subscribe, () => open.page)
}
