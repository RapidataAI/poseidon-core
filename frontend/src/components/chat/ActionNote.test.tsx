import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { Message } from '@/api/types'
import { ActionNote } from './ActionNote'

function mount(message: Message) {
  const urls: string[] = []
  vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
    urls.push(String(input))
    const body = {
      revision: { pack: 'org/example', rev: 7, parentRev: 6, message: 'go without approval' },
      files: [{ path: 'skills/deploy-service/SKILL.md', status: 'modified', before: 'wait\n', after: 'go\n' }],
    }
    return Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }))
  })
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <ActionNote message={message} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return urls
}

afterEach(() => vi.restoreAllMocks())

describe('ActionNote', () => {
  it('expands a pack publish into its diff and links its revision', async () => {
    const urls = mount({
      role: 'system',
      origin: 'action',
      text: 'Published `org/example` r7: go without approval',
      action: { kind: 'pack.publish', pack: 'org/example', rev: 7 },
      seq: 3,
    })
    expect(screen.getByText('org/example')).toBeInTheDocument()
    expect(screen.getByText('Pack history').closest('a')).toHaveAttribute('href', '/settings/org?history=org%2Fexample&rev=7')
    expect(urls).toHaveLength(0)
    fireEvent.click(screen.getByText('Show diff'))
    expect(await screen.findByText('skills/deploy-service/SKILL.md')).toBeInTheDocument()
    expect(screen.getByText('wait')).toBeInTheDocument()
    expect(screen.getByText('go')).toBeInTheDocument()
    expect(urls).toEqual(['/api/packs/org/example/revisions/7'])
  })

  it('links an external record in a new tab and an internal one in the app', () => {
    mount({
      role: 'system',
      origin: 'action',
      text: 'Uploaded `reports/a.png` (2.0 KB) to the file dump.',
      action: { kind: 'dump.upload', url: 'https://dump.example/a.png', label: 'Open file' },
      seq: 5,
    })
    const file = screen.getByText('Open file').closest('a')
    expect(file).toHaveAttribute('href', 'https://dump.example/a.png')
    expect(file).toHaveAttribute('target', '_blank')
    const subject = screen.getByText('reports/a.png').closest('a')
    expect(subject).toHaveAttribute('href', 'https://dump.example/a.png')
    expect(subject).toHaveAttribute('target', '_blank')
  })

  it('opens a module page inside the dashboard', () => {
    mount({
      role: 'system',
      origin: 'action',
      text: 'Created sketch **Agent notes**.',
      action: { kind: 'sketch.create', url: '/sketches/s1', label: 'Open sketch', ref: 's1' },
      seq: 6,
    })
    const link = screen.getByText('Open sketch').closest('a')
    expect(link).toHaveAttribute('href', '/sketches/s1')
    expect(link).not.toHaveAttribute('target')
    const title = screen.getByText('Agent notes').closest('a')
    expect(title).toHaveAttribute('href', '/sketches/s1')
    expect(title).not.toHaveAttribute('target')
  })

  it('leaves a note that already links its record alone', () => {
    mount({
      role: 'system',
      origin: 'action',
      text: 'Opened draft PR [example-org/poseidon#1](https://github.com/example-org/poseidon/pull/1): **fix** things',
      action: { kind: 'pr.open', url: 'https://github.com/example-org/poseidon/pull/1', label: 'Open on GitHub' },
      seq: 7,
    })
    expect(screen.getByText('fix').closest('a')).toBeNull()
  })

  it('offers no diff for an old team pack switch, and links the org pack it folded into', () => {
    mount({
      role: 'system',
      origin: 'action',
      text: 'Switched on `team/design` for riley@example.com, from their next session.',
      action: { kind: 'pack.join', pack: 'team/design' },
      seq: 4,
    })
    expect(screen.queryByText('Show diff')).not.toBeInTheDocument()
    expect(screen.getByText('Open in Settings').closest('a')).toHaveAttribute('href', '/settings/org')
  })
})
