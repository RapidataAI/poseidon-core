import { describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import type { ToolEvent } from '@/api/types'
import { renderWithProviders } from '@/test/utils'
import { WhatIDid } from './WhatIDid'

vi.mock('@/lib/diffShiki', () => ({ highlightPatch: () => new Promise(() => {}) }))

function respond(status: number, body?: unknown) {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

const at = '2026-10-18T14:17:00Z'
const events: ToolEvent[] = [
  { id: 7, at, tool: 'Bash', verb: 'Run', target: 'cd quota &&', result: '42 passed', outcome: 'ok', hasDetail: true, durationMs: 48_300 },
  { id: 8, at, tool: 'Edit', verb: 'Edit', target: 'quota/config.go', result: '+1 −1', additions: 1, deletions: 1, hasDetail: true },
  { id: 9, at, tool: 'TodoWrite', verb: 'Plan', target: '2 steps', result: '1 done', plan: [
    { text: 'Find the cap', status: 'completed' },
    { text: 'Raise it', status: 'in_progress' },
  ] },
  { id: 10, at, tool: 'Read', verb: 'Read', target: 'quota/old.go', durationMs: 84 },
]

describe('WhatIDid', () => {
  it('folds a finished turn into one bar that opens to every call', () => {
    vi.stubGlobal('fetch', vi.fn())
    const failed: ToolEvent = { id: 11, at: '2026-10-18T14:19:30Z', tool: 'Bash', verb: 'Run', target: 'go vet', outcome: 'failed' }
    renderWithProviders(<WhatIDid chatId="c-1" events={[...events, failed]} />)
    expect(screen.queryByRole('button', { name: /quota\/config\.go/ })).toBeNull()

    const bar = screen.getByRole('button', { name: /5 tool calls/ })
    expect(bar).toHaveTextContent('2m 30s')
    expect(bar).toHaveTextContent('1 failed')
    fireEvent.click(bar)
    expect(screen.getByRole('button', { name: /quota\/config\.go/ })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Fold' }))
    expect(screen.getByRole('button', { name: /5 tool calls/ })).toBeInTheDocument()
  })

  it('opens a step to its whole command and output, read once when opened', async () => {
    const fetchSpy = vi.fn(async () => respond(200, { input: 'cd quota &&\n  go test ./...', output: 'ok  \tquota\t0.2s' }))
    vi.stubGlobal('fetch', fetchSpy)
    renderWithProviders(<WhatIDid chatId="c-1" events={events} live />)
    expect(fetchSpy).not.toHaveBeenCalled()

    const run = screen.getByRole('button', { name: /Run/ })
    fireEvent.click(run)
    expect(run).toHaveAttribute('aria-expanded', 'true')
    await waitFor(() => expect(screen.getByText('Command')).toBeInTheDocument())
    expect(fetchSpy).toHaveBeenCalledWith('/api/chats/c-1/tools/7', expect.anything())
    expect(screen.getByText(/go test \.\/\.\.\./)).toBeInTheDocument()
    expect(screen.getByText(/quota\s+0\.2s/)).toBeInTheDocument()

    fireEvent.click(run)
    fireEvent.click(run)
    await waitFor(() => expect(screen.getByText('Command')).toBeInTheDocument())
    expect(fetchSpy).toHaveBeenCalledTimes(1)
  })

  it('shows a command the agent described as its sentence, the command on hover and when opened', async () => {
    const command = 'psql -d identity -c "\\d identity.users" 2>&1 | head -40'
    vi.stubGlobal('fetch', vi.fn(async () => respond(200, { input: command })))
    const described: ToolEvent = { id: 12, at, tool: 'Bash', verb: 'Run', target: command, summary: 'Describe the identity users table', hasDetail: true }
    renderWithProviders(<WhatIDid chatId="c-1" events={[described]} live />)
    const step = screen.getByRole('button', { name: /Describe the identity users table/ })
    expect(step).not.toHaveTextContent(/psql|Run/)
    expect(screen.getByTitle(command)).toHaveTextContent('Describe the identity users table')

    fireEvent.click(step)
    await waitFor(() => expect(screen.getByText('Command')).toBeInTheDocument())
    expect(screen.getByText(command)).toBeInTheDocument()
  })

  it('shows an edit as its diff', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => respond(200, { input: 'file_path: quota/config.go', diff: ['@@ -4,1 +4,1 @@', '-const MaxBudget = 2', '+const MaxBudget = 5'] })))
    renderWithProviders(<WhatIDid chatId="c-1" events={events} live />)
    fireEvent.click(screen.getByRole('button', { name: /Edit/ }))
    // The changed word is marked, so a line's text spans several nodes.
    const line = (text: string) => screen.getByText((_, el) => el?.tagName === 'SPAN' && el.textContent === text)
    await waitFor(() => expect(line('const MaxBudget = 5')).toBeInTheDocument())
    expect(line('const MaxBudget = 2').closest('tr')).toHaveClass('diff-tint-del')
  })

  it('shows a new file with its function bodies folded under their signatures', async () => {
    const content = ['package quota', '', 'func Cap() int {', '\tx := 2', '\treturn x * 2', '}']
    vi.stubGlobal('fetch', vi.fn(async () => respond(200, { input: 'file_path: quota/cap.go', diff: content.map((l) => '+' + l) })))
    const write: ToolEvent = { id: 13, at, tool: 'Write', verb: 'Write', target: 'quota/cap.go', additions: 6, hasDetail: true }
    renderWithProviders(<WhatIDid chatId="c-1" events={[write]} live />)
    fireEvent.click(screen.getByRole('button', { name: /Write/ }))
    await waitFor(() => expect(screen.getByText('func Cap() int {')).toBeInTheDocument())
    expect(screen.queryByText('return x * 2')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Show 2 hidden lines' }))
    expect(screen.getByText('return x * 2', { exact: false })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Fold functions' }))
    expect(screen.queryByText('return x * 2', { exact: false })).toBeNull()
  })

  it('opens a plan from what the list already holds, and leaves a step with nothing more shut', () => {
    const fetchSpy = vi.fn()
    vi.stubGlobal('fetch', fetchSpy)
    renderWithProviders(<WhatIDid chatId="c-1" events={events} live />)
    fireEvent.click(screen.getByRole('button', { name: /Plan/ }))
    expect(screen.getByText('Raise it')).toBeInTheDocument()
    expect(fetchSpy).not.toHaveBeenCalled()
    expect(screen.queryByRole('button', { name: /quota\/old\.go/ })).toBeNull()
  })

  it('shows how long each timed step ran, and nothing for one the harness did not time', () => {
    vi.stubGlobal('fetch', vi.fn())
    const { container } = renderWithProviders(<WhatIDid chatId="c-1" events={events} live />)
    const durations = [...container.querySelectorAll('[data-part="tool-duration"]')]
    expect(durations.map((d) => d.textContent)).toEqual(['48s', '', '', '84ms'])
    expect(durations[0]).toHaveAttribute('title', `Took ${(48_300).toLocaleString()} ms`)
    expect(durations[0]).toHaveClass('text-text-muted')
    expect(durations[3]).toHaveClass('text-text-faint')

    fireEvent.click(screen.getByRole('button', { name: /Run/ }))
    expect(screen.getByText('Ran for 48s')).toBeInTheDocument()
  })
})
