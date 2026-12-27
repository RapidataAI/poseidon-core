import { afterEach, describe, expect, it } from 'vitest'
import { applyCodeTheme } from './codeTheme'

afterEach(() => applyCodeTheme('auto'))

describe('code themes', () => {
  it('writes the chosen palette per scheme, and nothing for the app theme default', () => {
    applyCodeTheme('github')
    const css = document.getElementById('poseidon-code-theme')?.textContent ?? ''
    expect(css).toContain(':root[data-scheme="light"] { --hl-base: #24292f;')
    expect(css).toContain(':root[data-scheme="dark"] { --hl-base: #e6edf3;')
    applyCodeTheme('auto')
    expect(document.getElementById('poseidon-code-theme')).toBeNull()
  })

  it('leaves a dark-only theme off the light scheme', () => {
    applyCodeTheme('monokai')
    expect(document.getElementById('poseidon-code-theme')?.textContent).not.toContain('light')
  })

})
