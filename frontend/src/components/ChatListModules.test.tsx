import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import type { Chat } from '@/api/types'
import type { RowAction } from '@/components/chat/chatRowActions'
import { undoAll } from '@/lib/pendingAction'
import { stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { placeSidebar } from '@/test/sidebar'
import { ChatList } from './ChatList'
import { UndoToast } from './UndoToast'

const now = new Date().toISOString()
const later = new Date(Date.now() + 60_000).toISOString()

function chat(id: string, extra: Partial<Chat> = {}): Chat {
  return { id, title: id, source: 'dashboard', vessel: id, createdAt: now, lastActive: now, state: 'open', ...extra }
}

const ran: string[] = []
let customActions: ((c: Chat) => RowAction[]) | undefined

vi.mock('@/modules/slots', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/modules/slots')>()
  const { createElement } = await import('react')
  const starred = {
    id: 'stars',
    sidebarRenderers: {
      starred: ({ chats, layout, renderRow, open, toggle }: import('@/modules/types').SidebarRendererProps) =>
        createElement(
          'div',
          { 'data-testid': 'starred', 'data-layout': layout === 'unavailable' ? layout : layout.length },
          createElement('button', { onClick: toggle }, `Starred ${chats.length}`),
          open && chats.map((c) => renderRow(c)),
        ),
    },
    useChatRowActions: () => (c: Chat) => [
      { id: 'pin' as const, label: `Star ${c.id}`, run: () => ran.push(c.id) },
      ...(customActions ? customActions(c) : []),
    ],
    chatTouched: (c: Chat) => (c.id === 'woken' ? later : undefined),
    chatCountdown: (c: Chat) => (c.id === 'plain' ? { at: later, title: 'back soon' } : undefined),
    useBulkChatActions: () => [{ id: 'star', label: 'Star all', Icon: () => null, run: (cs: Chat[]) => ran.push(...cs.map((c) => 'bulk ' + c.id)) }],
  }
  const from = () => [...actual.contributors(), starred]
  return {
    ...actual,
    sidebarRenderer: (name: string) => actual.sidebarRenderer(name, from()),
    useChatRowActions: () => actual.useChatRowActions(from()),
    chatTouched: (c: Chat, at?: number) => actual.chatTouched(c, at, from()),
    chatCountdown: (c: Chat, at?: number) => actual.chatCountdown(c, at, from()),
    useBulkChatActions: () => actual.useBulkChatActions(from()),
  }
})

const starred = { id: 'starred', title: 'Starred', when: (c: Chat) => c.id.startsWith('star'), render: 'starred' }

function renderList(chats: Chat[]) {
  stubFetchRoutes([{ match: '/api/sidebar', respond: (url) => placeSidebar(chats, url, starred) }])
  return renderWithProviders(
    <MemoryRouter>
      <ChatList />
      <UndoToast />
    </MemoryRouter>,
  )
}

afterEach(() => {
  undoAll()
  localStorage.clear()
  ran.length = 0
  customActions = undefined
})

describe('ChatList module slots', () => {
  it('hands a section its rules render to the module renderer, with its rows, layout and fold', async () => {
    renderList([chat('star-b'), chat('star-a'), chat('plain'), chat('busy', { state: 'working' })])
    const box = await screen.findByTestId('starred')
    expect(within(box).getAllByRole('link').map((a) => a.textContent)).toEqual([expect.stringContaining('star-b'), expect.stringContaining('star-a')])
    expect(box).toHaveAttribute('data-layout', '2')
    fireEvent.click(within(box).getByRole('button', { name: 'Starred 2' }))
    await waitFor(() => expect(within(screen.getByTestId('starred')).queryAllByRole('link')).toHaveLength(0))
  })

  it('adds a module row action, a countdown and a selection-bar button', async () => {
    renderList([chat('plain')])
    const row = await screen.findByRole('link', { name: /plain/ })
    expect(row.getAttribute('title') ?? row.textContent).toMatch(/back soon|in /)
    fireEvent.contextMenu(row)
    fireEvent.click(await screen.findByText('Star plain'))
    expect(ran).toEqual(['plain'])
    fireEvent.click(row, { shiftKey: true })
    fireEvent.click(await screen.findByRole('button', { name: 'Star all' }))
    expect(ran).toEqual(['plain', 'bulk plain'])
  })

  it.each([
    {
      name: 'custom frequent action with Icon appears as a hover button and leaves the hover menu',
      action: (c: Chat): RowAction => ({ id: 'bookmark', label: `Bookmark ${c.id}`, frequent: true, Icon: () => <span>B</span>, run: () => ran.push('bookmark') }),
      inQuick: true,
    },
    {
      name: 'custom frequent action without Icon stays in the menu',
      action: (c: Chat): RowAction => ({ id: 'no-icon', label: `NoIcon ${c.id}`, frequent: true, run: () => ran.push('no-icon') }),
      inQuick: false,
    },
    {
      name: 'custom frequent action with choices stays in the menu',
      action: (c: Chat): RowAction => ({
        id: 'with-choices',
        label: `Choices ${c.id}`,
        frequent: true,
        Icon: () => <span>C</span>,
        choices: [{ id: 'a', label: 'A', run: () => {} }],
        run: () => {},
      }),
      inQuick: false,
    },
    {
      name: 'frequent: false overrides a built-in FREQUENT id so it stays in the menu',
      action: (c: Chat): RowAction => ({ id: 'pin', label: `QuietPin ${c.id}`, frequent: false, Icon: () => <span>P</span>, run: () => ran.push('quiet-pin') }),
      inQuick: false,
    },
  ])('$name', async ({ action, inQuick }) => {
    const origMatchMedia = window.matchMedia
    window.matchMedia = ((q: string) => ({
      matches: q === '(hover: hover)',
      media: q,
      addEventListener: () => {},
      removeEventListener: () => {},
    })) as unknown as typeof window.matchMedia
    customActions = (c) => [action(c)]
    try {
      renderList([chat('plain')])
      const rowLink = await screen.findByRole('link', { name: /plain/ })
      const row = rowLink.closest('[data-part="chat-row"]') as HTMLElement
      const label = action(chat('plain')).label
      if (inQuick) {
        expect(within(row).getByRole('button', { name: label })).toBeInTheDocument()
      } else {
        expect(within(row).queryByRole('button', { name: label })).toBeNull()
      }
      fireEvent.contextMenu(rowLink)
      if (inQuick) {
        await screen.findByRole('menuitem', { name: 'Rename…' })
        expect(screen.queryByRole('menuitem', { name: label })).toBeNull()
      } else {
        expect(await screen.findByRole('menuitem', { name: label })).toBeInTheDocument()
      }
    } finally {
      window.matchMedia = origMatchMedia
    }
  })
})
