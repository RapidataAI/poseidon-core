import { type RefObject } from 'react'

import { filterSlashCommands, type SlashCommand } from '@/lib/slashCommands'
import { useTextareaAutocomplete } from '@/lib/useTextareaAutocomplete'
import { cn } from '@/lib/utils'

// Anchored to position 0 (only place a harness parses a command); stops at the first space.
const TRIGGER = /^\/([a-z0-9:_-]*)$/i
const NO_SKILLS: SlashCommand[] = []

export function useSlashAutocomplete(
  ref: RefObject<HTMLTextAreaElement | null>,
  value: string,
  onChange: (next: string) => void,
  // The harness's own commands; undefined when it parses none, which turns the menu off.
  commands: SlashCommand[] | undefined,
  skills: SlashCommand[] = NO_SKILLS,
) {
  return useTextareaAutocomplete<SlashCommand>(ref, value, onChange, {
    trigger: TRIGGER,
    enabled: !!commands,
    revision: skills,
    search: (q) => filterSlashCommands(q, commands ?? [], skills),
    replacement: (cmd) => '/' + cmd.name + (cmd.argumentHint ? ' ' : ''),
    suppressAfterSelect: (cmd) => cmd.name,
    keyOf: (cmd) => cmd.name,
    widthClassName: 'w-[min(30rem,calc(100%-1rem))]',
    itemClassName: (active) =>
      cn(
        'flex w-full items-baseline gap-2 rounded-lg px-2 py-1.5 text-left type-ui',
        active ? 'bg-surface-hover' : '',
      ),
    renderItem: (cmd, active) => (
      <>
        <span className={cn('flex-none font-medium', active ? 'text-text-strong' : 'text-text-body')}>
          /{cmd.name}
        </span>
        {cmd.argumentHint && <span className="flex-none type-meta text-text-faint">{cmd.argumentHint}</span>}
        <span className="truncate type-meta text-text-muted">{cmd.description}</span>
      </>
    ),
    footer: (
      <div className="border-t border-border-hairline px-3 py-1.5 type-meta text-text-faint">
        ↑↓ to browse · Tab to complete · Esc to dismiss
      </div>
    ),
  })
}
