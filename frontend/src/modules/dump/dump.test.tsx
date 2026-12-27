import { describe, expect, it } from 'vitest'
import '@/modules/install'
import { render } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { ActionNote } from '@/components/chat/ActionNote'

describe('dump module', () => {
  it.each(['dump.upload', 'dump.delete'])('gives a %s note its upload icon in the chat', (kind) => {
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <ActionNote
            message={{
              role: 'system',
              origin: 'action',
              text: 'Uploaded `reports/a.png` (2.0 KB) to the file dump.',
              action: { kind, url: 'https://dump.example/a.png', label: 'Open file' },
              seq: 1,
            }}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(container.querySelector('svg.lucide-upload')).not.toBeNull()
  })
})
