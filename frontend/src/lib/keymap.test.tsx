import { afterEach, describe, expect, it, vi } from 'vitest'
import '@/modules/install'
import { act, fireEvent, render } from '@testing-library/react'
import { MODULES } from '@/modules/registry'
import { CORE_KEYMAP, keyLabel, keymapConflicts, keyTokens, useKeyCommand, VIM_KEYMAP, vimKeys, type KeyArg, type Keymap } from './keymap'

function Handles({ id, run, enabled }: { id: string; run: (arg?: KeyArg) => boolean | void; enabled?: boolean }) {
  useKeyCommand(id, run, enabled)
  return null
}

const press = (init: KeyboardEventInit) => keyTokens(new KeyboardEvent('keydown', init))

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
  vimKeys.set(true)
})

describe('keymap', () => {
  it('keeps core, the vim keys and every compiled-in module free of clashing keys', () => {
    expect(MODULES.length).toBeGreaterThan(0)
    expect(keymapConflicts([CORE_KEYMAP, VIM_KEYMAP, ...MODULES.flatMap((m) => m.keymaps ?? [])])).toEqual([])
  })

  it('names shared keys, a shared prefix, a chord in a sequence and an undeclared command', () => {
    const a: Keymap = {
      id: 'a',
      label: 'A',
      commands: [{ id: 'x', label: 'X', group: 'General' }],
      bindings: [
        { keys: 'g', command: 'x' },
        { keys: 'j', command: 'x' },
        { keys: 'j', command: 'x', scope: 'messages' },
      ],
    }
    const b: Keymap = {
      id: 'b',
      label: 'B',
      bindings: [
        { keys: 'g g', command: 'x', scope: 'list' },
        { keys: 'j', command: 'x', scope: 'messages' },
        { keys: 'mod+k j', command: 'y' },
      ],
    }
    expect(keymapConflicts([a, b])).toEqual([
      'g (a) and g g (b in list) share a prefix',
      'j (a in messages) and j (b in messages) share keys',
      'b: mod+k j runs undeclared command y',
      'b: mod+k j puts a chord in a sequence',
    ])
  })

  it('names a chord by its physical key and a bare key by what it typed', () => {
    expect(press({ key: 'G', code: 'KeyG', shiftKey: true })).toEqual(['G'])
    expect(press({ key: 'k', code: 'KeyK', metaKey: true })).toEqual(['mod+k'])
    expect(press({ key: 'K', code: 'KeyK', ctrlKey: true, shiftKey: true })).toEqual(['mod+shift+k'])
    expect(press({ key: '¡', code: 'Digit1', altKey: true })).toEqual(['alt+1', '¡'])
    expect(press({ key: '{', code: 'Quote', ctrlKey: true, altKey: true })).toEqual(['{'])
    expect(press({ key: 'Shift', code: 'ShiftLeft', shiftKey: true })).toEqual([])
  })

  it('runs the handler mounted last, and the one before it when that one passes', () => {
    const first = vi.fn()
    let pass = true
    const second = vi.fn(() => (pass ? false : undefined))
    render(
      <>
        <Handles id="chats.next" run={first} />
        <Handles id="chats.next" run={second} />
      </>,
    )
    fireEvent.keyDown(window, { key: 'j' })
    expect([first.mock.calls.length, second.mock.calls.length]).toEqual([1, 1])
    pass = false
    fireEvent.keyDown(window, { key: 'j' })
    expect([first.mock.calls.length, second.mock.calls.length]).toEqual([1, 2])
  })

  it('sends j to the messages inside their scope and to the chat list everywhere else', () => {
    const chat = vi.fn()
    const message = vi.fn()
    let quoting = true
    const quote = vi.fn(() => (quoting ? undefined : false))
    const waiting = vi.fn()
    const { getByRole } = render(
      <>
        <Handles id="chats.next" run={chat} />
        <Handles id="messages.next" run={message} />
        <Handles id="message.quote" run={quote} />
        <Handles id="chats.waiting" run={waiting} />
        <div data-keyscope="messages">
          <button type="button">a message</button>
        </div>
      </>,
    )
    fireEvent.keyDown(window, { key: 'j' })
    fireEvent.keyDown(getByRole('button'), { key: 'j' })
    expect([chat.mock.calls.length, message.mock.calls.length]).toEqual([1, 1])
    fireEvent.keyDown(getByRole('button'), { key: 'r' })
    quoting = false
    fireEvent.keyDown(getByRole('button'), { key: 'r' })
    expect([quote.mock.calls.length, waiting.mock.calls.length]).toEqual([2, 1])
  })

  it('opens a tab by its own key, and gives gg to the pane that has focus', () => {
    const tab = vi.fn()
    const firstMessage = vi.fn()
    const firstChat = vi.fn()
    const { getByRole } = render(
      <>
        <Handles id="stage.open" run={tab} />
        <Handles id="messages.first" run={firstMessage} />
        <Handles id="chats.first" run={firstChat} />
        <div data-keyscope="list">
          <a href="#c">a chat</a>
        </div>
      </>,
    )
    for (const key of ['g', 't', 'g', 'm']) fireEvent.keyDown(window, { key })
    expect(tab.mock.calls).toEqual([['terminal'], ['chat']])
    fireEvent.keyDown(window, { key: 'g' })
    fireEvent.keyDown(window, { key: 'g' })
    fireEvent.keyDown(getByRole('link'), { key: 'g' })
    fireEvent.keyDown(getByRole('link'), { key: 'g' })
    expect([firstMessage.mock.calls.length, firstChat.mock.calls.length]).toEqual([1, 1])
  })

  it('keeps single keys out of fields and dialogs, but lets chords and Esc through', () => {
    const next = vi.fn()
    const palette = vi.fn()
    const leave = vi.fn()
    const { getByRole } = render(
      <>
        <Handles id="chats.next" run={next} />
        <Handles id="palette.open" run={palette} />
        <Handles id="composer.leave" run={leave} />
        <textarea aria-label="message" />
        <div role="dialog">
          <button type="button">inside</button>
        </div>
        <div role="dialog" data-state="closed">
          <button type="button">closing</button>
        </div>
      </>,
    )
    fireEvent.keyDown(getByRole('textbox'), { key: 'j' })
    fireEvent.keyDown(getByRole('button', { name: 'inside' }), { key: 'j' })
    expect(next).not.toHaveBeenCalled()
    fireEvent.keyDown(getByRole('button', { name: 'closing', hidden: true }), { key: 'j' })
    expect(next).toHaveBeenCalledOnce()
    fireEvent.keyDown(getByRole('textbox'), { key: 'k', metaKey: true })
    fireEvent.keyDown(getByRole('textbox'), { key: 'Escape' })
    expect([palette.mock.calls.length, leave.mock.calls.length]).toEqual([1, 1])
  })

  it('drops the vim keys, and only those, when they are switched off', () => {
    const latest = vi.fn()
    const next = vi.fn()
    render(
      <>
        <Handles id="messages.last" run={latest} />
        <Handles id="chats.next" run={next} />
      </>,
    )
    vimKeys.set(false)
    fireEvent.keyDown(window, { key: 'G' })
    fireEvent.keyDown(window, { key: 'j' })
    expect([latest.mock.calls.length, next.mock.calls.length]).toEqual([0, 1])
    vimKeys.set(true)
    fireEvent.keyDown(window, { key: 'G' })
    expect(latest).toHaveBeenCalledOnce()
  })

  it('waits for the rest of gg or gn as long as it takes, until Esc or a click', () => {
    vi.useFakeTimers()
    const first = vi.fn()
    const nextTab = vi.fn()
    render(
      <>
        <Handles id="messages.first" run={first} />
        <Handles id="stage.next" run={nextTab} />
      </>,
    )
    for (const key of ['g', 'g', 'g', 'n']) fireEvent.keyDown(window, { key })
    expect([first.mock.calls.length, nextTab.mock.calls.length]).toEqual([1, 1])
    fireEvent.keyDown(window, { key: 'g' })
    act(() => vi.advanceTimersByTime(60_000))
    fireEvent.keyDown(window, { key: 'g' })
    expect(first).toHaveBeenCalledTimes(2)
    fireEvent.keyDown(window, { key: 'g' })
    fireEvent.keyDown(window, { key: 'Escape' })
    fireEvent.keyDown(window, { key: 'g' })
    fireEvent.pointerDown(document.body)
    fireEvent.keyDown(window, { key: 'g' })
    expect(first).toHaveBeenCalledTimes(2)
  })

  it('leaves a key alone when nothing on the page handles it', () => {
    render(<Handles id="chats.next" run={() => false} />)
    expect(fireEvent.keyDown(window, { key: 'c' })).toBe(true)
    expect(fireEvent.keyDown(window, { key: 'j' })).toBe(true)
  })

  it('hands a binding its argument', () => {
    const open = vi.fn()
    render(<Handles id="stage.open" run={open} />)
    fireEvent.keyDown(window, { key: 'g' })
    fireEvent.keyDown(window, { key: 't' })
    expect(open).toHaveBeenCalledWith('terminal')
  })

  it('spells keys the way the reader’s platform does', () => {
    expect(keyLabel('mod+k')).toEqual(['Ctrl+K'])
    expect(keyLabel('g g')).toEqual(['g', 'g'])
    expect(keyLabel('Escape')).toEqual(['Esc'])
    vi.stubGlobal('navigator', { platform: 'MacIntel', userAgent: '' })
    expect(keyLabel('mod+\\')).toEqual(['⌘\\'])
    expect(keyLabel('alt+1')).toEqual(['⌥1'])
  })
})
