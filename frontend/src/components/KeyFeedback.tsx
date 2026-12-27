import { continuations, KEY_GROUPS, useKeyState } from '@/lib/keymap'

// KeyFeedback answers keys whose effect is out of sight: after the first step of a sequence a panel in
// the middle of the screen lists what can follow, by group; after a copy or a pin a toast says so.
export function KeyFeedback() {
  const { pending, flash } = useKeyState()
  const next = pending.length ? continuations() : []
  const names = KEY_GROUPS.map((g) => g.name)
  const groups = [...new Set(next.map((n) => n.group))].sort((a, b) => names.indexOf(a) - names.indexOf(b))

  return (
    <>
      {next.length > 0 && (
        <div
          role="status"
          aria-live="polite"
          data-part="which-key"
          className="pointer-events-none fixed left-1/2 top-[42%] z-[60] w-max max-w-[calc(100vw-2rem)] -translate-x-1/2 -translate-y-1/2 rounded-2xl border border-border-hairline bg-surface-panel p-4 text-text-body shadow-2xl"
        >
          <p className="flex items-center gap-2 pb-3 type-meta text-text-muted">
            <kbd className="rounded border border-border-hairline px-1.5 type-code text-text-strong">{pending.join(' ')}</kbd>
            then a key
            <span className="ml-auto pl-6 text-text-faint">Esc closes</span>
          </p>
          <div className="flex flex-wrap gap-x-8 gap-y-4">
            {groups.map((group) => (
              <section key={group}>
                <h3 className="pb-1.5 type-label text-text-faint">{group}</h3>
                <ul className="grid grid-cols-[auto_1fr] items-center gap-x-2.5 gap-y-1 type-ui">
                  {next
                    .filter((n) => n.group === group)
                    .map(({ key, label }) => (
                      <li key={key} className="contents">
                        <kbd className="min-w-6 rounded border border-border-hairline px-1 text-center type-code text-text-strong">
                          {key}
                        </kbd>
                        <span>{label}</span>
                      </li>
                    ))}
                </ul>
              </section>
            ))}
          </div>
        </div>
      )}
      {flash && !next.length && (
        <div
          role="status"
          aria-live="polite"
          className="pointer-events-none fixed left-1/2 top-4 z-[60] w-max max-w-[calc(100vw-2rem)] -translate-x-1/2 rounded-full border border-border-hairline bg-surface-panel px-3.5 py-1.5 type-ui text-text-body shadow-lg"
        >
          {flash}
        </div>
      )}
    </>
  )
}
