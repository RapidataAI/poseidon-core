import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { SettingsPage } from '@/pages/SettingsPage'

const packs = {
  packs: [
    {
      name: 'platform',
      scope: 'platform',
      skills: [{ name: 'share-files', description: 'Upload.', path: 'skills/share-files/SKILL.md' }],
      rules: [],
      required: true,
      on: true,
      rev: 0,
      readOnly: true,
    },
    { name: 'user/riley', scope: 'user', skills: [], rules: [], required: true, on: true, rev: 0 },
    {
      name: 'org/example',
      scope: 'org',
      skills: [
        { name: 'metrics', description: 'Metrics.', path: 'skills/metrics/SKILL.md' },
        { name: 'open', description: 'Open.', path: 'skills/open/SKILL.md', overriddenBy: 'user/riley' },
        { name: 'share-files', description: 'Mine.', path: 'skills/share-files/SKILL.md', ignoredFor: 'platform' },
      ],
      rules: [],
      required: true,
      on: true,
      rev: 4,
    },
  ],
  settings: { outputStyle: '', notifyTerminal: false, disableAutoCompact: false, autoCompactWindow: 0, progressUpdates: false },
  outputStyles: [''],
}

function json(body: unknown, status = 200) {
  return Promise.resolve(new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }))
}

type Call = { url: string; method: string; body?: unknown }

function mount(handle: (c: Call) => Promise<Response> | undefined, url = '/settings/org?tab=skills') {
  const calls: Call[] = []
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    const c: Call = { url: String(input), method: init?.method ?? 'GET', body: init?.body ? JSON.parse(String(init.body)) : undefined }
    calls.push(c)
    if (c.url === '/api/packs') return json(packs)
    if (c.url === '/api/secrets') return json({ secrets: [], writable: [] })
    if (c.url === '/api/settings/modules') return json([])
    if (c.url === '/api/memory') return json({ pack: 'memory/riley', rev: 0, files: [] })
    return handle(c) ?? json({})
  })
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[url]}>
        <Routes>
          <Route path="/settings/:section" element={<SettingsPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return calls
}

afterEach(() => vi.restoreAllMocks())

describe('a layer page', () => {
  // An edit publishes on the pack's newest rev, so a concurrent publish is caught as a 409.
  it('publishes an edited file on the current rev and surfaces a stale conflict', async () => {
    const calls = mount((c) =>
      c.method === 'GET'
        ? json({ path: 'skills/metrics/SKILL.md', content: 'old' })
        : json({ error: 'stale', message: 'someone published rev 5 first; reload and re-apply your change' }, 409),
    )
    fireEvent.click(await screen.findByText('metrics'))
    const editor = await screen.findByLabelText('File content')
    await waitFor(() => expect(editor).toHaveValue('old'))
    fireEvent.change(editor, { target: { value: 'new' } })
    fireEvent.click(screen.getByText('Publish'))

    expect(await screen.findByText(/someone published rev 5 first/)).toBeInTheDocument()
    const put = calls.find((c) => c.method === 'PUT')
    expect(put?.url).toBe('/api/packs/org/example/files/skills/metrics/SKILL.md')
    expect(put?.body).toEqual({ content: 'new', baseRev: 4, message: '' })
    expect(screen.getByText('Load newest')).toBeInTheDocument()
  })

  it('shows the platform pack read-only', async () => {
    mount(() => undefined, '/settings/platform')
    expect(await screen.findByText('share-files')).toBeInTheDocument()
    expect(screen.queryByText('New skill')).not.toBeInTheDocument()
    expect(screen.getByText('share-files')).toBeInTheDocument()
    expect(screen.queryByLabelText('Move share-files')).not.toBeInTheDocument()
  })

  it('marks skills the layering replaces or ignores', async () => {
    mount(() => undefined)
    expect(await screen.findByText('replaced by your personal copy')).toBeInTheDocument()
    expect(screen.getByText('ignored: Platform keeps its own')).toBeInTheDocument()
  })

  it('moves a skill into the personal pack on both packs’ revs', async () => {
    const calls = mount((c) => (c.method === 'POST' ? json({ rev: 5 }) : undefined))
    fireEvent.click(await screen.findByLabelText('Move metrics'))
    expect(screen.getByLabelText('Target pack')).toHaveValue('user/riley')
    fireEvent.click(screen.getByRole('button', { name: 'Move' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    const post = calls.find((c) => c.method === 'POST')
    expect(post?.url).toBe('/api/packs/org/example/skills/metrics/move')
    expect(post?.body).toEqual({ to: 'user/riley', keep: false, baseRev: 4, toBaseRev: 0 })
  })

  it('shows what a revision changed as a line diff', async () => {
    mount((c) => {
      if (c.url === '/api/packs/org/example/revisions')
        return json([
          { pack: 'org/example', rev: 4, parentRev: 3, state: 'live', authorEmail: 'ani@example.com', authorKind: 'human', message: 'tighten metrics', sha256: 'x', createdAt: '2026-10-07T09:00:00Z' },
        ])
      if (c.url === '/api/packs/org/example/revisions/4')
        return json({
          revision: { pack: 'org/example', rev: 4, parentRev: 3, message: 'tighten metrics' },
          files: [{ path: 'skills/metrics/SKILL.md', status: 'modified', before: 'a\nold\nc\n', after: 'a\nnew\nc\n' }],
        })
      return undefined
    })
    fireEvent.click(await screen.findByText(/History/))
    expect(await screen.findByText('skills/metrics/SKILL.md')).toBeInTheDocument()
    expect(screen.getByText('r4 against r3 · 1 file changed')).toBeInTheDocument()
    expect(screen.getByText('old')).toBeInTheDocument()
    expect(screen.getByText('new')).toBeInTheDocument()
    expect(screen.getByText('+1')).toBeInTheDocument()
  })

  // A chat's pack-publish note links here, so it lands on that revision.
  it('opens the history at the revision a link names', async () => {
    mount((c) => {
      if (c.url === '/api/packs/org/example/revisions')
        return json([
          { pack: 'org/example', rev: 4, parentRev: 3, state: 'live', authorEmail: 'a@example.com', authorKind: 'human', message: 'newest', sha256: 'x', createdAt: '2026-10-07T09:00:00Z' },
          { pack: 'org/example', rev: 3, parentRev: 2, state: 'live', authorEmail: 'a@example.com', authorKind: 'agent', message: 'linked', sha256: 'y', createdAt: '2026-10-06T09:00:00Z' },
        ])
      if (c.url === '/api/packs/org/example/revisions/3')
        return json({
          revision: { pack: 'org/example', rev: 3, parentRev: 2, message: 'linked' },
          files: [{ path: 'skills/metrics/SKILL.md', status: 'modified', before: 'x\n', after: 'y\n' }],
        })
      return undefined
    }, '/settings/org?history=org%2Fexample&rev=3')
    expect(await screen.findByText('r3 against r2 · 1 file changed')).toBeInTheDocument()
  })

  it('creates a skill with routing frontmatter', async () => {
    const calls = mount((c) => (c.method === 'PUT' ? json({ rev: 1 }) : undefined), '/settings/you')
    fireEvent.click(await screen.findByRole('tab', { name: /Skills and rules/ }))
    fireEvent.click(screen.getByText('New skill'))
    fireEvent.change(screen.getByPlaceholderText('billing-pacing'), { target: { value: 'my-flow' } })
    fireEvent.change(screen.getByPlaceholderText(/Check billing pacing/), { target: { value: 'Do X. Use for "x".' } })
    fireEvent.click(screen.getByText('Create skill'))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    const put = calls.find((c) => c.method === 'PUT')
    expect(put?.url).toBe('/api/packs/user/riley/files/skills/my-flow/SKILL.md')
    expect((put?.body as { content: string }).content).toMatch(/^---\nname: my-flow\ndescription: Do X\. Use for "x"\.\n---\n/)
  })
})
