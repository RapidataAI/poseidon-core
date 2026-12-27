import { fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import type { CapabilityRenderer } from '@/modules/types'
import { AccessGrantsTable } from './AccessGrantsTable'
import { CapabilityChips } from './CapabilityChips'
import { RunApprovalCard } from './RunApprovalCard'
import { changesOf, isRunOwner } from './runs'
import type { AgentRun, ReplacedRun } from './types'

describe('CapabilityChips', () => {
  it('renders plain chips for unmatched capabilities and delegates matched ones to capabilityRenderers', () => {
    const renderer: CapabilityRenderer = {
      id: 'acme',
      match: (c) => c.startsWith('acme:write->'),
      Chips: ({ capabilities, compact }) => (
        <div data-testid="acme-chips">
          {compact ? 'compact:' : 'full:'}
          {capabilities.join(',')}
        </div>
      ),
    }
    renderWithProviders(
      <CapabilityChips
        capabilities={['acme:write->orders:write', 'noop', 'acme:write->jobs:read']}
        renderers={[renderer]}
      />,
    )
    expect(screen.getByTestId('acme-chips').textContent).toBe('full:acme:write->orders:write,acme:write->jobs:read')
    expect(screen.getByText('noop')).toBeTruthy()
  })

  it('passes compact mode to contributed renderers', () => {
    const renderer: CapabilityRenderer = {
      id: 'acme',
      match: (c) => c.startsWith('acme:'),
      Chips: ({ compact }) => <span data-testid="acme-compact">{String(compact)}</span>,
    }
    renderWithProviders(<CapabilityChips capabilities={['acme:write->a']} compact renderers={[renderer]} />)
    expect(screen.getByTestId('acme-compact').textContent).toBe('true')
  })
})

describe('AccessGrantsTable', () => {
  it('sorts destructive and unknown severities ahead of write and read, deduplicates footnotes, and shares metric headers', () => {
    renderWithProviders(
      <AccessGrantsTable
        views={[
          { kind: 'postgres', action: 'read', target: 'main/orders/customers', severity: 'read', metricLabel: '≈ rows', metricValue: '1.2k', footnote: 'Provider note.' },
          { kind: 'clickhouse', action: 'append', target: 'analytics/items', severity: 'write', metricLabel: '≈ rows', metricValue: '3.4M', footnote: 'Provider note.' },
          { kind: 'postgres', action: 'remove (+read)', target: 'main/orders/orders', severity: 'destructive', metricLabel: '≈ rows', metricValue: '50' },
          { kind: 'custom', action: 'purge', target: 'alpha/bucket', severity: 'unknown' },
        ]}
      />,
    )
    const rows = screen.getAllByRole('row').slice(1)
    expect(rows[0].textContent).toContain('purge')
    expect(rows[1].textContent).toContain('remove (+read)')
    expect(rows[2].textContent).toContain('append')
    expect(rows[3].textContent).toContain('read')
    expect(screen.getByRole('columnheader', { name: '≈ rows' })).toBeTruthy()
    expect(screen.getAllByText('Provider note.')).toHaveLength(1)
  })

  it('hides the metric column when no metric values exist and prefixes units when metric labels differ', () => {
    const { rerender } = renderWithProviders(
      <AccessGrantsTable views={[{ kind: 'k8s', action: 'rollout', target: 'deploy/api', severity: 'write', metricLabel: 'Pods' }]} />,
    )
    expect(screen.getAllByRole('columnheader')).toHaveLength(2)

    rerender(
      <AccessGrantsTable
        views={[
          { kind: 'postgres', action: 'read', target: 't1', severity: 'read', metricLabel: '≈ rows', metricValue: '10' },
          { kind: 'gcs', action: 'write', target: 'b1', severity: 'write', metricLabel: 'Objects', metricValue: '3' },
        ]}
      />,
    )
    expect(screen.getByRole('columnheader', { name: 'Estimate' })).toBeTruthy()
    expect(screen.getByText('≈ rows: 10')).toBeTruthy()
    expect(screen.getByText('Objects: 3')).toBeTruthy()
  })

  it('falls back to raw grants when provider views are absent', () => {
    renderWithProviders(
      <AccessGrantsTable grants={[{ kind: 'demo:table', spec: { table: 'orders' } }]} />,
    )
    expect(screen.getByText('demo:table')).toBeTruthy()
    expect(screen.getByText('{"table":"orders"}')).toBeTruthy()
  })

  describe('RunApprovalCard grant guards and sha256 binding', () => {
    afterEach(() => {
      vi.useRealTimers()
      vi.unstubAllGlobals()
    })

    const baseRun: AgentRun = {
      id: 42,
      vesselName: 'session-a',
      intent: 'test run',
      sha256: 'abc123',
      capabilities: ['noop'],
      status: 'proposed',
      maxRuns: 1,
      runsUsed: 0,
      timeoutSeconds: 300,
      createdAt: '2026-01-01T00:00:00Z',
      runnable: false,
      lineCount: 3,
      script: '#!/usr/bin/env bash\necho hi\n',
      authorId: 'u-author',
      authorEmail: 'author@example.com',
    }

    it('disables approval on boolean accessGrantsError without interpolating boolean text', async () => {
      stubFetchRoutes({ '/api/auth/user': { id: 'u-author', email: 'author@example.com' } }, { ...baseRun, accessGrantsError: true })
      renderWithProviders(<RunApprovalCard run={{ ...baseRun, accessGrantsError: true }} />)
      await screen.findByText(/needs your approval/)
      expect(screen.getByText('Stored access grants could not be decoded. Approval is disabled.')).toBeTruthy()
      expect((screen.getByRole('button', { name: 'Approve' }) as HTMLButtonElement).disabled).toBe(true)
      expect((screen.getByRole('button', { name: 'Approve & run' }) as HTMLButtonElement).disabled).toBe(true)
    })

    it.each([
      { who: 'a teammate', user: { id: 'u-teammate', email: 'teammate@example.com', role: 'member' }, canDecide: false, title: /needs its author’s approval/ },
      { who: 'an admin', user: { id: 'u-admin', email: 'admin@example.com', role: 'admin' }, canDecide: true, title: /needs approval, running as its author/ },
    ])('lets $who approve and reject: $canDecide', async ({ user, canDecide, title }) => {
      stubFetchRoutes({ '/api/auth/user': user }, baseRun)
      renderWithProviders(<RunApprovalCard run={baseRun} />)
      await screen.findByText(title)
      await vi.waitFor(() => expect((screen.getByRole('button', { name: 'Approve & run' }) as HTMLButtonElement).disabled).toBe(!canDecide))
      expect((screen.getByRole('button', { name: 'Approve' }) as HTMLButtonElement).disabled).toBe(!canDecide)
      expect(Boolean(screen.queryByRole('button', { name: 'Reject' }))).toBe(canDecide)
    })

    it('hands a matched Grant renderer the run id, hash and stored grants', async () => {
      const grants = [{ kind: 'acme:plan', spec: { digest: 'd1' } }]
      const renderer: CapabilityRenderer = {
        id: 'acme',
        match: (c) => c === 'noop',
        Chips: () => null,
        Grant: ({ runId, sha256, accessGrants }) => <div data-testid="acme-grant">{`${runId} ${sha256} ${JSON.stringify(accessGrants)}`}</div>,
      }
      stubFetchRoutes({ '/api/auth/user': { id: 'u-author', email: 'author@example.com' } }, { ...baseRun, accessGrants: grants })
      renderWithProviders(<RunApprovalCard run={{ ...baseRun, accessGrants: grants }} renderers={[renderer]} />)
      expect((await screen.findByTestId('acme-grant')).textContent).toBe(`42 abc123 ${JSON.stringify(grants)}`)
    })

    it.each([
      { who: 'the person who approved it', approvedByYou: true, diff: true },
      { who: 'anyone else', approvedByYou: false, diff: false },
    ])('opens a fix on its changes only for $who', async ({ approvedByYou, diff }) => {
      const was: ReplacedRun = {
        id: 41, status: 'failed', sha256: 'old', approvedByYou, intent: 'test run', script: '#!/usr/bin/env bash\necho ho\n', capabilities: [], exitCode: 22, output: 'no such table',
      }
      const run = { ...baseRun, replaces: was, args: ['a b'] }
      stubFetchRoutes({ '/api/auth/user': { id: 'u-author', email: 'author@example.com' } }, run)
      renderWithProviders(<RunApprovalCard run={{ ...run, script: undefined }} />)
      await screen.findByText('no such table')
      expect(screen.getByText('Asks for more: noop')).toBeTruthy()
      expect(screen.getByText('$1 = "a b"')).toBeTruthy()
      expect(screen.queryByText('Changes since run #41') !== null).toBe(diff)
    })

    it('shows how long an undecided run can still be approved', async () => {
      const run = { ...baseRun, proposalExpiresAt: new Date(Date.now() + 3 * 3600_000).toISOString() }
      stubFetchRoutes({ '/api/auth/user': { id: 'u-author', email: 'author@example.com' } }, run)
      renderWithProviders(<RunApprovalCard run={run} />)
      expect(await screen.findByText(/expires in 3h/)).toBeTruthy()
    })

    it('forwards sha256 when approving a run', async () => {
      vi.useFakeTimers()
      const calls = stubFetchRoutes(
        [
          { match: '/api/auth/user', body: { id: 'u-author', email: 'author@example.com' } },
          { match: /\/api\/runs\/42$/, body: baseRun },
        ],
        { ...baseRun, status: 'approved' },
      )
      renderWithProviders(<RunApprovalCard run={baseRun} />)
      await vi.waitFor(() => expect((screen.getByRole('button', { name: 'Approve & run' }) as HTMLButtonElement).disabled).toBe(false))
      fireEvent.click(screen.getByRole('button', { name: 'Approve & run' }))
      await vi.advanceTimersByTimeAsync(5500)
      const approveCall = calls.find((c) => c.url === '/api/runs/42/approve' && c.method === 'POST')
      expect(approveCall?.body).toEqual({ startNow: true, sha256: 'abc123' })
    })
  })
})

describe('changesOf', () => {
  const run = { intent: 'i', capabilities: ['noop'], script: 's', args: ['a'], sha256: 'x' } as AgentRun
  const was = { ...run, id: 1, status: 'failed', approvedByYou: true } as unknown as ReplacedRun
  it.each([
    { name: 'nothing', change: {}, want: [] },
    { name: 'wider access', change: { capabilities: [] }, want: ['Asks for more: noop'] },
    { name: 'arguments', change: { args: ['b'] }, want: ['Arguments changed'] },
    { name: 'the description', change: { intent: 'less' }, want: ['Description changed'] },
    { name: 'bytes the page cannot tell apart', change: { sha256: 'y' }, want: ['Access changed in a value this page cannot show exactly'] },
  ])('names $name', ({ change, want }) => {
    expect(changesOf(run, { ...was, ...change }).map((c) => c.text)).toEqual(want)
  })
})

describe('isRunOwner', () => {
  it('matches case-insensitively', () => {
    expect(isRunOwner({ authorId: 'u-ada' }, 'u-ada')).toBe(true)
    expect(isRunOwner({ authorId: 'u-ada' }, 'u-bob')).toBe(false)
  })
})
