import { describe, expect, it } from 'vitest'
import { separateLateOrderedLists as sep } from './markdownLists'

describe('separateLateOrderedLists', () => {
  it.each([
    ['**Write-only**\n6. `users.oidc_subject`\n7. `chat_shares`', '**Write-only**\n\n6. `users.oidc_subject`\n7. `chat_shares`'],
    ...['Intro\n1. a\n2. b', '5. a\n6. b', '5. a\n   more\n6. b', '- a\n6. b', 'Text\n\n6. a', '```\nx\n6. y\n```'].map((t) => [t, t]),
  ])('breaks a paragraph only before a list CommonMark would not parse: %j', (text, want) => {
    expect(sep(text)).toBe(want)
  })
})
