import { afterEach, describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, renderHook, screen, waitFor, within } from '@testing-library/react'
import { useChatShares, useShareChat } from '@/api/hooks'
import { MemoryRouter } from 'react-router-dom'
import type { Chat, ChatShares } from '@/api/types'
import { TooltipProvider } from '@/components/ui/tooltip'
import { flash } from '@/lib/keymap'
import { flushAction, undoAction, undoAll } from '@/lib/pendingAction'
import { closeShareDialog, openShareDialog } from '@/lib/shareDialog'
import { stubFetchRoutes, type Captured } from '@/test/fetch'
import { renderWithProviders, testQueryClient } from '@/test/utils'
import { UndoToast } from '@/components/UndoToast'
import { ShareDialogHost } from './ShareDialog'

vi.mock('@/lib/keymap', async (load) => ({ ...(await load<typeof import('@/lib/keymap')>()), flash: vi.fn() }))

const ADA = { id: 'u-ada', email: 'ada@example.com', name: 'Ada' }
const BO = { id: 'u-bo', email: 'bo@example.com', name: 'Bo' }
const ME = { id: 'u-me', email: 'me@example.com', name: 'Me' }
const CY = { id: 'u-cy', email: 'cy@example.com', name: 'Cy' }

const shares: ChatShares = {
  items: [
    { ...ADA, role: 'viewer', via: 'share', sharedBy: ME, sharedAt: new Date().toISOString() },
    { ...BO, role: 'collaborator', via: 'posted' },
  ],
  visibility: 'private',
  vessel: { name: 'ves-1', shared: false, childVessels: 0 },
  vesselPeople: [],
}
const sharedVessel: ChatShares = { ...shares, vessel: { name: 'ves-1', shared: true, childVessels: 0 } }
const unknown: ChatShares = { ...shares, vessel: null, vesselUnknown: true }
const inheriting: ChatShares = { items: [], visibility: 'private', vessel: null, inheritsFrom: { id: 'c0', title: 'Parent' } }

const policy = {
  capabilities: [{ key: 'personal-secrets', title: 'Personal secrets' }],
  moduleCapabilities: [{ key: 'write-runs', module: 'write-runs', title: 'Write-run proposals' }],
  ceiling: { 'write-runs': true, 'personal-secrets': false },
  defaults: { 'write-runs': true },
  overrides: {},
  effective: { 'write-runs': true, 'personal-secrets': false },
  mcpServers: [],
}

let calls: Captured[] = []

// An ancestor makes c1 an unlisted chat that inherits its access from c0, which is shared as `ancestor`.
function open(
  chat: Partial<Chat> = {},
  body: unknown = shares,
  opts: {
    sharesStatus?: number
    ancestor?: ChatShares
    policyStatus?: number
    policyHangs?: boolean
    postStatus?: number
    policyBody?: unknown
    toast?: boolean
  } = {},
) {
  const c: Chat = { id: 'c1', title: 'Fix it', source: 'dashboard', vessel: 'ves-1', createdAt: '2026-01-01T00:00:00Z', ...chat }
  calls = stubFetchRoutes([
    ...(opts.postStatus ? [{ match: (_: string, init?: RequestInit) => init?.method === 'POST', body: {}, status: opts.postStatus }] : []),
    { match: /\/api\/chats\/c1\/shares/, body, status: opts.sharesStatus },
    { match: '/api/chats/c1', body: c },
    { match: /\/api\/chats\/c0\/shares/, body: opts.ancestor },
    { match: '/api/chats/c0', body: { ...c, id: 'c0', title: 'Parent' } },
    opts.policyHangs
      ? { match: '/api/sessions/ves-1/shared-policy', respond: () => new Promise(() => {}) }
      : { match: '/api/sessions/ves-1/shared-policy', body: opts.policyBody ?? policy, status: opts.policyStatus },
    { match: '/api/users', body: { items: [ADA, BO, ME, CY] } },
    { match: '/api/auth/user', body: ME },
  ])
  openShareDialog('c1')
  renderWithProviders(
    <MemoryRouter>
      <TooltipProvider>
        <ShareDialogHost />
        {opts.toast && <UndoToast />}
      </TooltipProvider>
    </MemoryRouter>,
  )
}

const writes = () => calls.filter((c) => c.method !== 'GET').map((c) => `${c.method} ${c.url.replace(/^.*\/api/, '')}`)
const posted = () => calls.filter((c) => c.method === 'POST').map((c) => c.body)
const search = (q: string) => fireEvent.change(screen.getByLabelText('Add people'), { target: { value: q } })

// choose opens a role menu and picks an item: a role by its label, or Remove access.
async function choose(menu: string, item: string) {
  fireEvent.keyDown(screen.getByRole('button', { name: menu }), { key: 'Enter' })
  fireEvent.click(await screen.findByRole('menuitem', { name: new RegExp(`^${item}`) }))
}

afterEach(() => {
  undoAll()
  act(() => closeShareDialog())
  cleanup()
  vi.mocked(flash).mockClear()
})

describe('ShareDialog', () => {
  it('shows a posted person read-only', async () => {
    open()
    expect(await screen.findByText('Can edit because they posted here')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Access for Ada' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Access for Bo' })).toBeNull()
  })

  it.each<{
    name: string
    steps: ('viewer' | 'editor' | 'remove' | 'add' | 'flush' | 'invite editor' | 'review')[]
    undo?: 'row' | 'panel'
    sent: string[]
    body?: ChatShares
    ancestor?: ChatShares
    policyStatus?: number
    panel?: RegExp
    immediate?: boolean
  }>([
    { name: 'remove waits, Undo in its row drops it', steps: ['remove'], undo: 'row', sent: [] },
    { name: 'remove reaches the server after its window', steps: ['remove'], sent: ['DELETE /chats/c1/shares/u-ada'] },
    {
      name: 'remove on an inheriting chat removes them on the chat it inherits from',
      steps: ['remove'],
      sent: ['DELETE /chats/c0/shares/u-ada'],
      body: inheriting,
      ancestor: shares,
    },
    { name: 'first editor waits, Undo in the session panel drops it', steps: ['editor'], undo: 'panel', sent: [] },
    {
      name: 'first editor reaches the server after its window',
      steps: ['editor'],
      sent: ['POST /chats/c1/shares'],
      panel: /Making Ada an editor shares this session for good\.Switched off: Personal secrets/,
    },
    {
      name: 'first editor keeps its warning and Undo when the limits fail to load',
      steps: ['editor'],
      undo: 'panel',
      sent: [],
      policyStatus: 500,
      panel: /^Making Ada an editor shares this session for good\.Couldn't load what switches off/,
    },
    {
      name: 'first editor waits when the vessel state is unknown',
      steps: ['editor'],
      sent: ['POST /chats/c1/shares'],
      body: unknown,
      panel: /Making Ada an editor may share this session for good/,
    },
    {
      name: 'with the vessel state unknown, an editor already there means no wait',
      steps: ['editor'],
      sent: ['POST /chats/c1/shares'],
      body: { ...unknown, items: [...unknown.items, { ...CY, role: 'collaborator', via: 'share' }] },
      immediate: true,
    },
    { name: 'the opposite action replaces the pending one', steps: ['editor', 'remove'], sent: ['DELETE /chats/c1/shares/u-ada'] },
    { name: 'going back to the saved role sends nothing', steps: ['editor', 'viewer'], sent: [] },
    { name: 're-adding during the remove window only cancels the removal', steps: ['remove', 'add'], sent: [] },
    {
      name: 're-adding as a viewer during the remove window downgrades an editor',
      steps: ['remove', 'add'],
      sent: ['POST /chats/c1/shares'],
      body: { ...sharedVessel, items: [{ ...ADA, role: 'collaborator', via: 'share' }] },
    },
    {
      name: 'each pending editor has its own Undo',
      steps: ['editor', 'invite editor'],
      undo: 'row',
      sent: ['POST /chats/c1/shares'],
      panel: /Making Ada and Cy editors shares this session for good\..*Undo all/,
    },
    { name: 'Undo stays on the Session page while a first editor is pending', steps: ['editor', 'review'], undo: 'panel', sent: [] },
    {
      name: 're-adding once the removal was sent queues a share behind it',
      steps: ['remove', 'flush', 'add'],
      sent: ['DELETE /chats/c1/shares/u-ada', 'POST /chats/c1/shares'],
    },
  ])('$name', async ({ steps, undo, sent, body = shares, ancestor, policyStatus, panel, immediate }) => {
    open({}, body, { ancestor, policyStatus })
    await screen.findByRole('button', { name: 'Access for Ada' })
    if (ancestor) expect(screen.getByText(/^Access is managed on/)).toBeTruthy()
    if ((ancestor ?? body).vessel && !policyStatus) await screen.findByText(/^(Private|Shared) session$/)
    for (const s of steps) {
      if (s === 'review') fireEvent.click(screen.getByRole('button', { name: /Review limits/ }))
      else if (s === 'invite editor') {
        await choose('Role for people you invite', 'Can edit')
        search('cy')
        fireEvent.keyDown(screen.getByLabelText('Add people'), { key: 'Enter' })
      } else if (s === 'flush') {
        flushAction()
        await Promise.resolve()
      } else if (s === 'add') {
        search('ada')
        fireEvent.click(screen.getByRole('button', { name: /Ada/ }))
      } else await choose('Access for Ada', s === 'viewer' ? 'Can view' : s === 'editor' ? 'Can edit' : 'Remove access')
    }
    if (immediate) await waitFor(() => expect(writes()).toEqual(sent))
    else if (!steps.includes('flush')) expect(writes()).toEqual([])
    if (panel) expect(screen.getByRole('status').textContent).toMatch(panel)
    if (undo === 'row') fireEvent.click(within(screen.getByText('Ada').closest('li')!).getByRole('button', { name: 'Undo' }))
    if (steps.includes('review')) expect(screen.getByRole('heading', { name: 'Off while shared' })).toBeTruthy()
    if (undo === 'panel') fireEvent.click(within(screen.getByRole('status')).getByRole('button', { name: 'Undo' }))
    flushAction()
    await waitFor(() => expect(writes()).toEqual(sent))
  })

  // An add posts no role for a viewer, so an existing editor keeps theirs; a first editor is staged and sent as one
  // editor share after its window, flashing nothing until then.
  it.each([
    { name: 'a viewer', role: 'Can view', body: shares, now: [{ userId: 'u-cy' }], later: [], flashed: 'Shared with Cy · can view' },
    {
      name: 'an editor on a shared session',
      role: 'Can edit',
      body: sharedVessel,
      now: [{ userId: 'u-cy', role: 'collaborator' }],
      later: [],
      flashed: 'Shared with Cy · can edit',
    },
    { name: 'a first editor', role: 'Can edit', body: shares, now: [], later: [{ userId: 'u-cy', role: 'collaborator' }] },
    {
      name: 'a first editor whose share fails',
      role: 'Can edit',
      body: shares,
      now: [],
      later: [{ userId: 'u-cy', role: 'collaborator' }],
      postStatus: 500,
      flashed: "Couldn't share with Cy",
    },
  ])('invites $name', async ({ role, body, now, later, flashed, postStatus }) => {
    open({}, body, { postStatus })
    await screen.findByText(/session$/)
    await choose('Role for people you invite', role)
    search('cy')
    fireEvent.keyDown(screen.getByLabelText('Add people'), { key: 'Enter' })
    await waitFor(() => expect(posted()).toEqual(now))
    if (later.length) expect(screen.getByText('Editor in a few seconds')).toBeTruthy()
    flushAction()
    await waitFor(() => expect(posted()).toEqual([...now, ...later]))
    if (flashed) await waitFor(() => expect(flash).toHaveBeenCalledWith(flashed))
    else expect(flash).not.toHaveBeenCalled()
    if (postStatus) {
      await waitFor(() => expect(screen.queryByText('Editor in a few seconds')).toBeNull())
      expect(undoAction()).toBe(false)
    }
  })

  it.each([
    { name: 'a private chat', visibility: 'private' as const, onlyYou: true },
    { name: 'a chat open to the organization', visibility: 'org' as const, onlyYou: false },
    { name: 'a session others edit through other chats', visibility: 'private' as const, onlyYou: false, vesselPeople: [CY] },
  ])('says "Only you" for $name with nobody added only when it is private', async ({ visibility, onlyYou, vesselPeople = [] }) => {
    open({}, { ...shares, items: [], visibility, vesselPeople })
    await screen.findByLabelText('General access')
    expect(!!screen.queryByText('Only you')).toBe(onlyYou)
    if (vesselPeople.length) {
      fireEvent.click(screen.getByRole('button', { name: '1 person edits this session through other chats' }))
      expect(await screen.findByText(/^Also editing through other chats: Cy/)).toBeTruthy()
    }
  })

  // The toast lists what no drawn row or panel undoes, and looking at it holds the clock only while it is drawn.
  it.each<{ name: string; steps: ('editor' | 'remove cy' | 'session' | 'back' | 'look' | 'undo in toast' | 'close')[]; toast: string[] }>([
    { name: 'a removal is claimed by its row on Access', steps: ['remove cy'], toast: [] },
    { name: 'a removal returns to the toast on the Session page', steps: ['remove cy', 'session'], toast: ['Removed Cy'] },
    { name: 'everything returns on close', steps: ['editor', 'remove cy', 'close'], toast: ['Removed Cy', 'Ada can edit'] },
    {
      name: 'the hold ends when the toast empties',
      steps: ['editor', 'remove cy', 'session', 'look', 'undo in toast', 'back', 'close'],
      toast: ['Ada can edit'],
    },
  ])('$name', async ({ steps, toast }) => {
    open({}, { ...shares, items: [...shares.items, { ...CY, role: 'viewer', via: 'share' }] }, { toast: true })
    await screen.findByText(/^Private session$/)
    // The open dialog hides the toast from the accessibility tree, so its buttons are found by label.
    const card = () => document.querySelector<HTMLElement>('[data-undo-toast]')
    const undos = () => [...(card()?.querySelectorAll<HTMLButtonElement>('button[aria-label^="Undo:"]') ?? [])]
    for (const s of steps) {
      if (s === 'editor') await choose('Access for Ada', 'Can edit')
      else if (s === 'remove cy') await choose('Access for Cy', 'Remove access')
      else if (s === 'session') fireEvent.click(screen.getByRole('button', { name: /^(Private session|Review limits)/ }))
      else if (s === 'back') fireEvent.click(screen.getByRole('button', { name: 'Back to Access' }))
      else if (s === 'look') fireEvent.pointerEnter(card()!, { pointerType: 'mouse' })
      else if (s === 'undo in toast') fireEvent.click(undos()[0])
      else act(() => closeShareDialog())
    }
    expect(undos().map((b) => b.getAttribute('aria-label'))).toEqual(toast.map((t) => `Undo: ${t}`))
    if (card()) expect(card()!.textContent).toMatch(/^Sending in a moment/)
  })

  it('groups the Session page by what is on when it opens, and keeps rows in place on a flip', async () => {
    const overridden = { ...policy, overrides: { 'write-runs': false }, effective: { ...policy.effective, 'write-runs': false } }
    open({}, shares, { policyBody: overridden })
    fireEvent.click(await screen.findByRole('button', { name: /^Private session/ }))
    const off = await screen.findByRole('region', { name: 'Off while shared' })
    expect(within(off).getByText('Write-run proposals')).toBeTruthy()
    fireEvent.click(within(off).getByRole('switch', { name: 'Write-run proposals' }))
    expect(within(off).getByText('Write-run proposals')).toBeTruthy()
  })

  it('shows the host vessel owner as a fixed editor the picker leaves out', async () => {
    open({}, { items: [], visibility: 'private', vessel: null, hostOwner: CY })
    expect(await screen.findByText('Runs this session')).toBeTruthy()
    expect(screen.getByText("Runs on Cy's session")).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Access for Cy' })).toBeNull()
    expect(screen.queryByText('Only you')).toBeNull()
    search('cy')
    expect(screen.getByText('Cy already has access')).toBeTruthy()
  })

  it.each([
    { name: 'a private session', body: shares, says: 'Adding an editor turns off 1 capability' },
    { name: 'a shared session', body: sharedVessel, says: '1 capability off while others can edit' },
    { name: 'limits still loading', body: shares, policyHangs: true, says: 'Checking this session…' },
    { name: 'limits that failed to load', body: shares, policyStatus: 500, says: "Couldn't load this session's limits" },
    { name: 'an unknown vessel state', body: unknown, says: "Couldn't check this session" },
    { name: 'a gateway too old to send the vessel', body: { items: shares.items, visibility: 'private' }, says: "Couldn't check this session" },
  ])('draws the session row for $name', async ({ body, policyStatus, policyHangs, says }) => {
    open({}, body, { policyStatus, policyHangs })
    expect(await screen.findByText(says)).toBeTruthy()
  })

  it('says it could not load the shares instead of drawing the chat as private', async () => {
    open({}, shares, { sharesStatus: 500 })
    expect(await screen.findByText("Couldn't load who has access to this chat.")).toBeTruthy()
    expect(screen.queryByText('Only you')).toBeNull()
    expect(screen.queryByLabelText('Add people')).toBeNull()
  })

  it.each([
    { name: 'viewer', viewOnly: true, says: 'Read the chat and fork it' },
    { name: 'editor', viewOnly: false, says: 'Prompt the agent and use its terminal' },
    { name: 'editor of a channel chat', viewOnly: false, source: 'github', says: "Use the session's terminal and SSH" },
    { name: 'editor of a detached channel chat', viewOnly: false, source: 'github', detached: true, says: 'Prompt the agent and use its terminal' },
  ])('tells a recipient $name what they can do, without the owner controls', async ({ viewOnly, source = 'dashboard', detached, says }) => {
    open({ ownerEmail: 'ada@example.com', viewOnly, source, detached })
    expect(await screen.findByText(says)).toBeTruthy()
    expect(screen.queryByLabelText('General access')).toBeNull()
    expect(screen.queryByLabelText('Add people')).toBeNull()
  })
})

describe('share writes', () => {
  const S0: ChatShares = { ...shares, items: [shares.items[0]] }
  const S1: ChatShares = { ...S0, items: [...S0.items, { ...CY, role: 'viewer', via: 'share' }] }
  const S2: ChatShares = { ...S1, items: S1.items.map((x) => (x.id === ADA.id ? { ...x, role: 'collaborator' } : x)) }

  // Every GET hangs until the row answers it: the ones from before the writes drained with S0, later ones with refetch.
  it.each([
    { name: 'a GET started after the write cannot overwrite its answer', statuses: [200], late: true, want: S1 },
    { name: 'a failed final write drops the saved answer and refetches', statuses: [200, 500], late: false, want: S2 },
  ])('$name', async ({ statuses, late, want }) => {
    const gets: ((res: Response) => void)[] = []
    const posts: ((res: Response) => void)[] = []
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation((_url, init) =>
      new Promise<Response>((resolve) => (init?.method === 'POST' ? posts.push(resolve) : gets.push(resolve))),
    )
    const qc = testQueryClient()
    qc.setQueryData(['chatShares', 'c1'], S0)
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    const answer = (status: number, body: unknown) => new Response(JSON.stringify(body), { status })
    try {
      const { result } = renderHook(() => ({ shares: useChatShares('c1'), share: useShareChat() }), { wrapper })
      act(() => {
        result.current.share.mutate({ chatId: 'c1', userId: CY.id, user: CY })
        if (statuses.length > 1) result.current.share.mutate({ chatId: 'c1', userId: ADA.id, role: 'collaborator' })
      })
      await waitFor(() => expect(posts).toHaveLength(1))
      if (late) {
        const started = gets.length
        act(() => void qc.refetchQueries({ queryKey: ['chatShares', 'c1'] }))
        await waitFor(() => expect(gets.length).toBeGreaterThan(started))
      }
      if (statuses.length > 1) {
        posts[0](answer(200, S1))
        await waitFor(() => expect(posts).toHaveLength(2))
      }
      const before = gets.length
      posts.at(-1)!(statuses.at(-1) === 200 ? answer(200, S1) : answer(500, {}))
      await waitFor(() => expect(result.current.share.isPending).toBe(false))
      if (statuses.includes(500)) await waitFor(() => expect(gets.length).toBeGreaterThan(before))
      await act(async () => {
        for (const [i, resolve] of gets.entries()) resolve(answer(200, i < before ? S0 : S2))
        await new Promise((r) => setTimeout(r, 20))
      })
      expect(result.current.shares.data).toEqual(want)
    } finally {
      fetchSpy.mockRestore()
    }
  })
})
