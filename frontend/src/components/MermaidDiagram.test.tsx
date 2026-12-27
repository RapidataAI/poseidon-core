import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Markdown } from './Markdown'

const renderDiagram = vi.fn(async (_id: string, source: string) => {
  if (source.includes('???')) throw new Error('parse error')
  return { svg: `<svg data-testid="diagram"><text>${source.length}</text></svg>` }
})
vi.mock('mermaid', () => ({ default: { initialize: vi.fn(), render: renderDiagram } }))

const fence = (body: string) => '```mermaid\n' + body + '\n```'

describe('mermaid fences', () => {
  it('draws a mermaid fence as a diagram, passing its source untouched', async () => {
    render(
      <MemoryRouter>
        <Markdown>{fence('flowchart LR\n  a["GET /x"] --> b')}</Markdown>
      </MemoryRouter>,
    )
    expect(await screen.findByTestId('diagram')).toBeInTheDocument()
    expect(renderDiagram).toHaveBeenLastCalledWith(expect.any(String), 'flowchart LR\n  a["GET /x"] --> b')
  })

  it('keeps a fence mermaid cannot parse as its source', async () => {
    render(
      <MemoryRouter>
        <Markdown>{fence('flowchart ???')}</Markdown>
      </MemoryRouter>,
    )
    await waitFor(() => expect(screen.getByText('flowchart ???')).toBeInTheDocument())
    expect(screen.queryByTestId('diagram')).toBeNull()
  })
})
