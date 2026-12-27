import { describe, expect, it } from 'vitest'

import { filterSlashCommands, type SlashCommand } from './slashCommands'

const commands: SlashCommand[] = [
  { name: 'compact', description: 'Free up context by summarizing the conversation so far' },
  { name: 'context', description: 'Visualize current context usage' },
]
const skills: SlashCommand[] = [
  { name: 'share-files', description: 'Upload docs, plots or logs and get a URL' },
  { name: 'grill-with-docs', description: 'A relentless interview to sharpen a plan' },
  { name: 'compact', description: 'A pack skill named like a built-in' },
  { name: 'docs-search', description: 'Search the handbook' },
]

describe('filterSlashCommands', () => {
  it.each<[string, string, SlashCommand[], string[]]>([
    ['bare slash: built-ins, then skills; a built-in name wins', '', skills, ['compact', 'context', 'share-files', 'grill-with-docs', 'docs-search']],
    ['no skills', 'grill', [], []],
    ['a skill by name', 'grill', skills, ['grill-with-docs']],
    ['a skill by description', 'url', skills, ['share-files']],
    ['name prefix, then name, then description', 'docs', skills, ['docs-search', 'grill-with-docs', 'share-files']],
  ])('%s', (_, query, list, want) => {
    expect(filterSlashCommands(query, commands, list).map((c) => c.name)).toEqual(want)
  })
})
