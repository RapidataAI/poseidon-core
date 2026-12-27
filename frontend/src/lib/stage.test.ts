import { afterEach, describe, expect, it } from 'vitest'
import { CHAT_VIEW, chatViews, homeView, MAX_CHAT_VIEWS, rememberChatView, TERMINAL_VIEW } from './stage'

afterEach(() => {
  chatViews.remove()
  localStorage.clear()
})

describe('homeView', () => {
  it('opens on the terminal only for a reader who chose it, and only on a chat that has one', () => {
    expect(homeView(true, true)).toBe(TERMINAL_VIEW)
    expect(homeView(true, false)).toBe(CHAT_VIEW)
    expect(homeView(false, true)).toBe(CHAT_VIEW)
  })
})

describe('rememberChatView', () => {
  it('persists non-home views per chat, clears on return to home, and bounds storage by recency', () => {
    rememberChatView('chat-a', TERMINAL_VIEW, CHAT_VIEW)
    expect(chatViews.get()).toEqual({ 'chat-a': TERMINAL_VIEW })
    expect(localStorage.getItem('poseidon.chatViews')).toBe('{"chat-a":"terminal"}')

    rememberChatView('chat-a', CHAT_VIEW, CHAT_VIEW)
    expect(chatViews.get()).toEqual({})
    expect(localStorage.getItem('poseidon.chatViews')).toBeNull()

    for (let i = 0; i < MAX_CHAT_VIEWS; i++) rememberChatView(`c-${i}`, TERMINAL_VIEW, CHAT_VIEW)
    // Touch c-0 so c-1 becomes the oldest entry when the cap is exceeded.
    rememberChatView('c-0', 'changes', CHAT_VIEW)
    rememberChatView('c-new', TERMINAL_VIEW, CHAT_VIEW)
    const saved = chatViews.get()
    expect(Object.keys(saved)).toHaveLength(MAX_CHAT_VIEWS)
    expect(saved['c-0']).toBe('changes')
    expect(saved['c-1']).toBeUndefined()
    expect(saved['c-new']).toBe(TERMINAL_VIEW)
  })

  it('ignores malformed storage entries when hydrating', () => {
    localStorage.setItem('poseidon.chatViews', 'not-json')
    chatViews.refresh()
    expect(chatViews.get()).toEqual({})

    localStorage.setItem('poseidon.chatViews', JSON.stringify({ ok: 'terminal', bad: 42, empty: '' }))
    chatViews.refresh()
    expect(chatViews.get()).toEqual({ ok: 'terminal' })
  })
})
