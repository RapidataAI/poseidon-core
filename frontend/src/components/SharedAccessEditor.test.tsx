import { describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { useSharedPolicy } from '@/api/hooks'
import type { SharedPolicyResponse } from '@/api/types'
import { applySharedPolicyPatch } from '@/lib/sharedPolicy'
import { SharedAccessEditor } from './SharedAccessEditor'

const samplePolicy: SharedPolicyResponse = {
  capabilities: [
    { key: 'org-repo-pr', title: 'Org pull requests' },
    { key: 'personal-secrets', title: 'Personal secrets' },
  ],
  ceiling: {
    'org-repo-pr': true,
    'write-runs': true,
    splits: true,
    message: true,
    'personal-secrets': false,
    'mcp:example': true,
    'mcp:blocked': false,
    'module:alpha.publish': true,
    'module:alpha.secrets': false,
  },
  defaults: { 'org-repo-pr': true, 'write-runs': true, splits: true },
  overrides: { message: true },
  effective: { 'org-repo-pr': true, 'write-runs': true, splits: true, message: true, 'mcp:example': false },
  mcpServers: [
    { id: 'example', title: 'Example Server' },
    { id: 'blocked', title: 'Blocked Server' },
  ],
  moduleCapabilities: [
    { key: 'write-runs', module: 'write-runs', title: 'Write-run proposals' },
    { key: 'splits', module: 'splits', title: 'Fleet splits' },
    { key: 'message', module: 'splits', title: 'Cross-session messages' },
    { key: 'module:alpha.publish', module: 'alpha', title: 'Publish alpha', description: 'Publish your alpha items.' },
    { key: 'module:alpha.secrets', module: 'alpha', title: 'Change alpha secrets' },
  ],
}

const userPolicy: SharedPolicyResponse = { ...samplePolicy, overrides: { 'write-runs': false } }

describe('SharedAccessEditor', () => {
  it.each([
    ['row of yours', 'Write-run proposals', 'Yours'],
    ['row from the org default', 'Org pull requests', 'Org default'],
  ] as const)('badges a %s', (_name, label, badge) => {
    render(<SharedAccessEditor data={userPolicy} onPatch={vi.fn()} />)
    const row = screen.getByRole('switch', { name: label }).closest('tr')!
    expect(row).toHaveTextContent(badge)
  })

  it('resets an override of yours to the org default', () => {
    const onPatch = vi.fn()
    render(<SharedAccessEditor data={userPolicy} onPatch={onPatch} />)
    fireEvent.click(screen.getByRole('button', { name: 'Reset Write-run proposals to org default (On)' }))
    expect(onPatch).toHaveBeenCalledWith({ overrides: { 'write-runs': null } })
  })

  it.each([
    ['Org pull requests', 'On', false],
    ['Cross-session messages', 'Off', false],
    ['Personal secrets', 'Off — set by your administrator', true],
  ])('shows %s as org %s in the settings table', (label, org, disabled) => {
    render(<SharedAccessEditor data={userPolicy} onPatch={vi.fn()} />)
    const sw = screen.getByRole('switch', { name: label })
    expect(sw.closest('tr')!.querySelectorAll('td')[0]).toHaveTextContent(org)
    expect((sw as HTMLButtonElement).disabled).toBe(disabled)
  })

  it('keeps switches interactive when a save fails', () => {
    const onPatch = vi.fn()
    render(
      <SharedAccessEditor data={samplePolicy} saveError={new Error('boom')} onPatch={onPatch} />,
    )
    expect(screen.getByRole('alert')).toHaveTextContent('boom')
    fireEvent.click(screen.getByRole('switch', { name: 'Example Server' }))
    expect(onPatch).toHaveBeenCalledWith({ overrides: { 'mcp:example': true } })
  })

  const afterA = applySharedPolicyPatch(samplePolicy, { overrides: { 'mcp:example': true } }, true)
  const afterAB = applySharedPolicyPatch(afterA, { overrides: { 'org-repo-pr': false } }, true)

  const sharedAB = { ...afterAB, shared: true }

  // Each row toggles A then B (with overlap, B once A's PATCH is answered but still settling; with invalidated,
  // a share invalidates the policy while both are out); every GET hangs until the row answers it.
  it.each([
    { name: 'a failure drops only its own patch, and a failed refetch keeps the confirmed policy', statuses: [200, 500], late: false, want: afterA },
    { name: 'two consecutive failures fall back to the confirmed policy', statuses: [500, 500], late: false, want: samplePolicy },
    { name: 'a GET started after the toggles cannot overwrite the final answer', statuses: [200, 200], late: true, want: afterAB },
    { name: 'a toggle made while the previous PATCH settles keeps its state', statuses: [200, 200], late: false, overlap: true, want: afterAB },
    { name: 'an invalidation while PATCHes are out refetches on drain over the last PATCH answer', statuses: [200, 200], late: false, invalidated: true, want: sharedAB },
  ])('$name', async ({ statuses, late, overlap, invalidated, want }) => {
    const gets: ((res: Response) => void)[] = []
    const patches: { body: unknown; resolve: (res: Response) => void }[] = []
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation((_url, init) =>
      new Promise<Response>((resolve) => (init?.method === 'PATCH' ? patches.push({ body: JSON.parse(String(init.body)), resolve }) : gets.push(resolve))),
    )
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    qc.setQueryData(['sessionSharedPolicy', 'ves-1'], samplePolicy)
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    )
    const answer = (status: number, body: unknown) => new Response(JSON.stringify(body), { status })
    try {
      const { result } = renderHook(() => useSharedPolicy('ves-1', true), { wrapper })
      const toggleB = () => result.current.update.mutate({ overrides: { 'org-repo-pr': false } })
      act(() => {
        result.current.update.mutate({ overrides: { 'mcp:example': true } })
        if (!overlap) toggleB()
      })
      if (invalidated) act(() => void qc.invalidateQueries({ queryKey: ['sessionSharedPolicy'] }))
      if (overlap) {
        await waitFor(() => expect(patches).toHaveLength(1))
        let release = () => {}
        const cancel = vi.spyOn(qc, 'cancelQueries').mockImplementationOnce(() => new Promise<void>((r) => (release = r)))
        patches[0].resolve(answer(200, afterA))
        await waitFor(() => expect(cancel).toHaveBeenCalled())
        cancel.mockRestore()
        act(toggleB)
        await waitFor(() => expect(result.current.data).toEqual(afterAB))
        await act(async () => {
          release()
          await new Promise((r) => setTimeout(r, 20))
        })
        expect(result.current.data).toEqual(afterAB)
      }
      await waitFor(() => expect(result.current.data).toEqual(afterAB))
      await waitFor(() => expect(patches).toHaveLength(overlap ? 2 : 1))
      if (!overlap) patches[0].resolve(statuses[0] === 200 ? answer(200, afterA) : answer(500, {}))
      await waitFor(() => expect(patches).toHaveLength(2))
      expect(patches[1].body).toEqual({ overrides: { 'org-repo-pr': false } })
      if (late) {
        const started = gets.length
        act(() => void qc.refetchQueries({ queryKey: ['sessionSharedPolicy', 'ves-1'] }))
        await waitFor(() => expect(gets.length).toBeGreaterThan(started))
      }
      const before = gets.length
      patches[1].resolve(statuses[1] === 200 ? answer(200, afterAB) : answer(500, {}))
      await waitFor(() => expect(result.current.update.isPending).toBe(false))
      if (statuses.includes(500) || invalidated) await waitFor(() => expect(gets.length).toBeGreaterThan(before))
      await act(async () => {
        for (const [i, resolve] of gets.entries()) resolve(i < before ? answer(200, samplePolicy) : invalidated ? answer(200, sharedAB) : answer(500, {}))
        await new Promise((r) => setTimeout(r, 20))
      })
      expect(result.current.data).toEqual(want)
    } finally {
      fetchSpy.mockRestore()
    }
  })
})
