import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { MessageSquare, SquareTerminal } from 'lucide-react'
import type { Chat, Session } from '@/api/types'
import { LayoutPartsProvider } from '@/lib/layoutParts'
import { useTheme, type ThemePref } from '@/lib/theme'
import { renderWithProviders } from '@/test/utils'
import { stubFetch } from '@/test/fetch'
import { StageTabs } from './StageTabs'
import { TerminalPane } from './TerminalPane'
import { CLASSIC_TERMINAL, TERMINAL_SCENES, terminalScenePref } from './terminalScenes'

afterEach(() => {
  cleanup()
  localStorage.removeItem('poseidon.theme')
  terminalScenePref.set(CLASSIC_TERMINAL)
})

function ThemeButton({ id }: { id: ThemePref }) {
  const { setTheme } = useTheme()
  return (
    <button type="button" onClick={() => setTheme(id)}>
      {id}
    </button>
  )
}

function fromTerminal(frame: HTMLIFrameElement, msg: Record<string, unknown>, origin?: string) {
  const expected = origin ?? new URL(frame.getAttribute('src')!, location.href).origin
  act(() => window.dispatchEvent(new MessageEvent('message', { data: { kind: 'poseidon-term', ...msg }, origin: expected, source: frame.contentWindow })))
}

const now = new Date().toISOString()
const chat: Chat = { id: 'c', source: 'dashboard', createdAt: now, vessel: 'v', sessionKey: 'chat-ab12' }
const session = (over: Partial<Session>): Session => ({
  name: 'v',
  phase: 'Running',
  ready: true,
  mode: 'cli',
  createdAt: now,
  url: 'https://v.poseidon.example/',
  ...over,
})

describe('TerminalPane', () => {
  it("frames ttyd on the chat's own tmux session once the pod is up, in the dashboard's colours", () => {
    renderWithProviders(<TerminalPane chat={chat} session={session({})} />)
    const frame = screen.getByTitle('Terminal — v')
    expect(frame).toHaveAttribute('sandbox', 'allow-scripts allow-same-origin allow-forms')
    expect(frame).toHaveAttribute('allow', 'clipboard-write')
    const src = new URL(frame.getAttribute('src')!)
    expect(src.origin + src.pathname).toBe('https://v.poseidon.example/')
    expect(src.searchParams.get('arg')).toBe('chat-ab12')
    expect(src.searchParams.get('disableResizeOverlay')).toBe('true')
    const theme = JSON.parse(src.searchParams.get('theme')!)
    expect(theme.background).toMatch(/^#[0-9a-f]{6}$/)
    expect(theme.extendedAnsi).toHaveLength(240)
  })

  it('never frames a sleeping vessel, and wakes it only on request', async () => {
    const calls = stubFetch({})
    renderWithProviders(<TerminalPane chat={chat} session={session({ phase: 'Sleeping', ready: false })} />)
    expect(screen.queryByTitle('Terminal — v')).toBeNull()
    expect(calls).toHaveLength(0)
    fireEvent.click(screen.getByRole('button', { name: 'Wake it and open the terminal' }))
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]).toMatchObject({ url: '/api/sessions/v/wake', method: 'POST' })
  })

  it('hands the terminal the keyboard once it answers, and offers it back after focus leaves', async () => {
    renderWithProviders(<TerminalPane chat={chat} session={session({})} />)
    const frame = screen.getByTitle('Terminal — v') as HTMLIFrameElement
    expect(document.activeElement).not.toBe(frame)
    fromTerminal(frame, { op: 'ready' })
    await waitFor(() => expect(document.activeElement).toBe(frame))
    fromTerminal(frame, { op: 'focus', focused: true })
    expect(screen.queryByRole('button', { name: /click to type/ })).toBeNull()
    fromTerminal(frame, { op: 'focus', focused: false })
    frame.blur()
    fireEvent.click(await screen.findByRole('button', { name: /click to type/ }))
    expect(document.activeElement).toBe(frame)
  })

  it("restyles the terminal when the dashboard's theme changes, without reloading it", async () => {
    renderWithProviders(
      <>
        <TerminalPane chat={chat} session={session({})} />
        <ThemeButton id="github" />
      </>,
    )
    const frame = screen.getByTitle('Terminal — v') as HTMLIFrameElement
    const src = frame.getAttribute('src')
    const post = vi.spyOn(frame.contentWindow!, 'postMessage')
    fromTerminal(frame, { op: 'ready' })
    post.mockClear()
    fireEvent.click(screen.getByRole('button', { name: 'github' }))
    await waitFor(() => expect(post).toHaveBeenCalledWith(expect.objectContaining({ kind: 'poseidon-term', op: 'style' }), 'https://v.poseidon.example'))
    expect(frame.getAttribute('src')).toBe(src)
  })

  it.each([
    { name: 'allowed ⌘K', msg: { op: 'key', key: 'k', code: 'KeyK' }, want: { key: 'k', code: 'KeyK', metaKey: true } },
    { name: 'allowed ⌘.', msg: { op: 'key', key: '.', code: 'Period' }, want: { key: '.', code: 'Period', metaKey: true } },
    { name: 'allowed ⌘\\', msg: { op: 'key', key: '\\', code: 'Backslash' }, want: { key: '\\', code: 'Backslash', metaKey: true } },
    { name: 'disallowed key', msg: { op: 'key', key: 'Enter', code: 'Enter' }, want: null },
    { name: 'disallowed modifier', msg: { op: 'key', key: 'k', code: 'KeyK', shift: true }, want: null },
  ])('forwards only allowlisted dashboard shortcuts ($name)', ({ msg, want }) => {
    renderWithProviders(<TerminalPane chat={chat} session={session({})} />)
    const keys: KeyboardEvent[] = []
    const onKey = (e: KeyboardEvent) => keys.push(e)
    window.addEventListener('keydown', onKey)
    fromTerminal(screen.getByTitle('Terminal — v') as HTMLIFrameElement, msg)
    window.removeEventListener('keydown', onKey)
    expect(keys).toEqual(want ? [expect.objectContaining(want)] : [])
  })

  it.each([
    { name: 'wrong source', origin: 'https://v.poseidon.example', sameSource: false },
    { name: 'wrong origin', origin: 'https://evil.example', sameSource: true },
  ])('ignores a message with $name', ({ origin, sameSource }) => {
    renderWithProviders(<TerminalPane chat={chat} session={session({})} />)
    const frame = screen.getByTitle('Terminal — v') as HTMLIFrameElement
    act(() =>
      window.dispatchEvent(
        new MessageEvent('message', {
          data: { kind: 'poseidon-term', op: 'ready' },
          origin,
          source: sameSource ? frame.contentWindow : window,
        }),
      ),
    )
    expect(document.activeElement).not.toBe(frame)
  })

  it('sets a picked scene into ttyd as client options', () => {
    terminalScenePref.set('night')
    renderWithProviders(<TerminalPane chat={chat} session={session({})} />)
    const src = new URL(screen.getByTitle('Terminal — v').getAttribute('src')!)
    expect(src.searchParams.get('arg')).toBe('chat-ab12')
    expect(src.searchParams.get('allowTransparency')).toBe('true')
    const theme = JSON.parse(src.searchParams.get('theme')!)
    expect(theme.background).toBe('#00000000')
    expect(theme.extendedAnsi).toHaveLength(240)
  })

  it("draws a layout's scene over the picked one, on the layout's glass with no wallpaper of its own", () => {
    terminalScenePref.set('night')
    const dusk = TERMINAL_SCENES.find((s) => s.id === 'dusk')!
    renderWithProviders(
      <LayoutPartsProvider value={{ terminal: dusk }}>
        <TerminalPane chat={chat} session={session({})} />
      </LayoutPartsProvider>,
    )
    const theme = JSON.parse(new URL(screen.getByTitle('Terminal — v').getAttribute('src')!).searchParams.get('theme')!)
    expect(theme.foreground).toBe(dusk.palette.text)
    expect(screen.getByRole('region', { name: 'Terminal — v' }).style.backgroundImage).toBe('')
  })

  it('opens a terminal that never loaded in a new tab without the scene', () => {
    terminalScenePref.set('night')
    vi.useFakeTimers()
    renderWithProviders(<TerminalPane chat={chat} session={session({})} />)
    act(() => vi.advanceTimersByTime(20_000))
    vi.useRealTimers()
    expect(screen.getByRole('link', { name: /Open in a new tab/ })).toHaveAttribute('href', 'https://v.poseidon.example/?arg=chat-ab12')
  })

  it('waits for a booting pod instead of framing it', () => {
    renderWithProviders(<TerminalPane chat={chat} session={session({ ready: false })} />)
    expect(screen.queryByTitle('Terminal — v')).toBeNull()
    expect(screen.getByText('Starting the terminal…')).toBeInTheDocument()
  })
})

describe('StageTabs', () => {
  it('marks the open view and reports a switch', () => {
    const onChange = vi.fn()
    renderWithProviders(
      <StageTabs
        view="chat"
        onChange={onChange}
        tabs={[
          { id: 'chat', label: 'Chat', Icon: MessageSquare },
          { id: 'terminal', label: 'Terminal', Icon: SquareTerminal },
        ]}
      />,
    )
    expect(screen.getByRole('tab', { name: 'Chat' })).toHaveAttribute('aria-selected', 'true')
    fireEvent.click(screen.getByRole('tab', { name: 'Terminal' }))
    expect(onChange).toHaveBeenCalledWith('terminal')
  })
})
