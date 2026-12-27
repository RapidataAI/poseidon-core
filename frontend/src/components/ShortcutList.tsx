import { keyLabel, shortcutSheet, useKeymapVersion } from '@/lib/keymap'
import { cn } from '@/lib/utils'

// ShortcutList explains every key by group: the ? sheet shows what is on and dims what this page
// has no use for; Settings › Keyboard (all) also lists the keys a switched-off keymap would add.
export function ShortcutList({ all = false }: { all?: boolean }) {
  useKeymapVersion()
  const { groups } = shortcutSheet(all)
  return (
    <div className="space-y-4">
      {groups.map(({ group, blurb, rows }) => (
        <section key={group}>
          <h3 className="type-label text-text-faint">{group}</h3>
          {blurb && <p className="pb-1 pt-0.5 type-meta text-text-muted">{blurb}</p>}
          <ul>
            {rows.map((r) => (
              <li
                key={`${r.command.id} ${r.keys[0]}`}
                title={all || r.available ? undefined : 'Nothing on this page uses it'}
                className={cn('flex items-center gap-3 py-1 type-ui', all || r.available ? 'text-text-body' : 'text-text-faint')}
              >
                <span className="min-w-0 flex-1">{r.label}</span>
                <span className="flex max-w-[50%] flex-none flex-wrap justify-end gap-1.5">
                  {r.keys.map((k) => (
                    <Keys key={k} keys={k} />
                  ))}
                </span>
              </li>
            ))}
          </ul>
        </section>
      ))}
    </div>
  )
}

function Keys({ keys }: { keys: string }) {
  return (
    <span className="flex items-center gap-0.5">
      {keyLabel(keys).map((k, i) => (
        <kbd key={i} className="min-w-5 rounded border border-border-hairline px-1 text-center type-code text-text-muted">
          {k}
        </kbd>
      ))}
    </span>
  )
}
