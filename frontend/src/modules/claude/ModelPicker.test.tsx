import { afterEach, describe, expect, it, vi } from 'vitest'
import '@/modules/install'
import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { ModelPicker } from '@/components/chat/ModelPicker'
import { toggleFavorite } from '@/lib/favorites'
import { renderWithProviders } from '@/test/utils'

function atWidth(wide: boolean) {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: wide && query.includes('min-width'),
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
  }))
}

async function openPicker(harness: string, model: string, onSelect = vi.fn()) {
  renderWithProviders(<ModelPicker harness={harness} model={model} onSelect={onSelect} variant="band" />)
  await userEvent.click(screen.getByRole('button', { name: 'Model' }))
  return onSelect
}

describe('a running Claude chat', () => {
  afterEach(() => localStorage.clear())

  it('leaves a running Claude chat its own models', async () => {
    atWidth(true)
    const onSelect = await openPicker('claude', 'claude-opus-5')
    expect(screen.getByRole('button', { name: 'Model' })).toHaveTextContent('Claude Code · Anthropic')
    await userEvent.click(screen.getByText('Opus 5.5'))
    expect(onSelect).toHaveBeenCalledWith('claude', 'claude-opus-5-5')
  })

  it('lets an unavailable favorite still be unstarred', async () => {
    atWidth(true)
    toggleFavorite({ harness: 'claude', model: 'claude-opus-5-5' })
    await openPicker('other', 'other-model')
    await userEvent.click(screen.getByRole('button', { name: /Favorites/ }))
    const pick = await screen.findByRole('button', { name: /Opus 5\.5/ })
    expect(pick).toBeDisabled()
    const unstar = screen.getByRole('button', { name: 'Remove from favorites' })
    expect(unstar).not.toBeDisabled()
    await userEvent.click(unstar)
    expect(screen.queryByRole('button', { name: 'Remove from favorites' })).not.toBeInTheDocument()
  })

  it('lists one agent at a time on a phone', async () => {
    atWidth(false)
    renderWithProviders(<ModelPicker harness="claude" model="claude-opus-5-5" onSelect={vi.fn()} canSwitch />)
    await userEvent.click(screen.getByRole('button', { name: 'Model' }))
    expect(screen.getByText('Fable 5.2')).toBeInTheDocument()
    expect(screen.queryByText('claude-sonnet-5')).not.toBeInTheDocument()
    await userEvent.type(screen.getByRole('textbox', { name: 'Search agents and models' }), 'sonnet-5')
    expect(screen.getAllByText('claude-sonnet-5').length).toBeGreaterThan(0)
  })
})
