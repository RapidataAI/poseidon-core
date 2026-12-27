import type { AgentAvailability, HarnessEntry, ProviderEntry } from '@/modules/types'
import { providerEntry } from '@/lib/agentCatalog'
import { providerConfigsForHarness, type ModelOption } from '@/lib/providers'
import type { SlashCommand } from '@/lib/slashCommands'
import { ClaudeGlyph } from './ClaudeGlyph'

// The model the pod's launcher runs for an empty pin (vessel/poseidon-cli-claude.sh defaults POSEIDON_MODEL to it).
const LAUNCH_DEFAULT_MODEL = 'claude-opus-5-5'

// An empty model value means the launch default.
export const CLAUDE_MODELS: ModelOption[] = [
  { value: '', label: `Default (${LAUNCH_DEFAULT_MODEL})`, short: 'Default', blurb: 'follows the launch default' },
  { value: 'claude-fable-5-2', label: 'Claude Fable 5.2', short: 'Fable 5.2', blurb: 'deepest reasoning · long-horizon work' },
  { value: 'claude-fable-5-1', label: 'Claude Fable 5.1', short: 'Fable 5.1' },
  { value: 'claude-fable-5', label: 'Claude Fable 5', short: 'Fable 5' },
  { value: 'claude-opus-5-6', label: 'Claude Opus 5.6', short: 'Opus 5.6', blurb: 'newest opus' },
  { value: 'claude-opus-5-5', label: 'Claude Opus 5.5', short: 'Opus 5.5', blurb: 'launch default' },
  { value: 'claude-opus-5', label: 'Claude Opus 5', short: 'Opus 5' },
  { value: 'claude-opus-4-8', label: 'Claude Opus 4.8', short: 'Opus 4.8' },
  { value: 'claude-opus-4-7', label: 'Claude Opus 4.7', short: 'Opus 4.7' },
  { value: 'claude-sonnet-5-6', label: 'Claude Sonnet 5.6', short: 'Sonnet 5.6', blurb: 'balanced · cheaper turns' },
  { value: 'claude-sonnet-4-6', label: 'Claude Sonnet 4.6', short: 'Sonnet 4.6' },
  { value: 'claude-haiku-4-5', label: 'Claude Haiku 4.5 (fast)', short: 'Haiku 4.5', blurb: 'fastest · light edits' },
]

// Curated, not mirrored: a command that opens a TUI dialog (/status, /model, /rewind, /config, …) swallows the
// next pasted prompt, so only inline-printing (/compact, /context, /clear, /recap) and prompt commands belong here.
const SLASH_COMMANDS: SlashCommand[] = [
  {
    name: 'compact',
    description: 'Free up context by summarizing the conversation so far',
    argumentHint: '[custom summarization instructions]',
  },
  { name: 'context', description: 'Visualize current context usage as a colored grid' },
  {
    name: 'clear',
    description: 'Start a new session with empty context; the previous one stays on disk',
  },
  { name: 'recap', description: 'Generate a one-line session recap now' },
  { name: 'init', description: 'Initialize a new CLAUDE.md file with codebase documentation' },
  {
    name: 'code-review',
    description: 'Review the current diff, or a PR / branch / path, for bugs and cleanups',
    argumentHint: '[target]',
  },
  {
    name: 'security-review',
    description: 'Complete a security review of the pending changes on the current branch',
  },
  {
    name: 'simplify',
    description: 'Review the changed code for reuse, simplification and efficiency, then fix it',
  },
  {
    name: 'verify',
    description: 'Verify a change end-to-end by exercising the affected flow',
    argumentHint: '[what to verify]',
  },
]


export const CLAUDE_CODE: HarnessEntry = {
  id: 'claude',
  label: 'Claude Code',
  order: 0,
  defaultModel: '',
  launchDefault: LAUNCH_DEFAULT_MODEL,
  tint: 'var(--agent-orange)',
  Glyph: ClaudeGlyph,
  caps: { slashCommands: SLASH_COMMANDS },
}

// "claude-opus-4-8" → "Opus 4.8"; an id off the family-version shape stays as it is.
function shortenClaudeModel(id: string): string {
  const parts = id.replace(/^claude-/, '').split('-')
  if (parts.length < 2) return ''
  return `${parts[0].charAt(0).toUpperCase() + parts[0].slice(1)} ${parts.slice(1).join('.')}`
}

export const ANTHROPIC: ProviderEntry = {
  id: 'claude',
  label: 'Anthropic',
  family: 'Anthropic',
  order: 0,
  vesselProvider: 'claude',
  // '' is Claude Code's launch default.
  owns: (model) => model === '' || model.startsWith('claude-'),
  harnesses: [{ harness: 'claude', tag: 'native' }],
  groups: () => [{ provider: 'claude', label: 'Claude', models: CLAUDE_MODELS }],
  shortLabel: shortenClaudeModel,
  contextWindow: (id) => (!id.startsWith('claude-') ? undefined : id.startsWith('claude-haiku-4') ? 200_000 : 1_000_000),
  Glyph: ClaudeGlyph,
}

// Claude Code always starts; its rail subtitle names the families it reaches here.
export function useClaudeAvailability(): AgentAvailability {
  const families = providerConfigsForHarness(CLAUDE_CODE.id).map((c) => providerEntry(c.provider)?.family ?? c.label)
  return { harnesses: { [CLAUDE_CODE.id]: { ok: true, detail: families.join(' · ') } } }
}
