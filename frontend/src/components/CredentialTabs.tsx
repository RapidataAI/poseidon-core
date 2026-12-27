import { useSearchParams } from 'react-router-dom'
import { tabFor, type CredentialCard, type CredentialTab } from '@/lib/credentialTabs'
import { cn } from '@/lib/utils'

// CredentialTabs splits the credential cards into tabs; the open tab lives in ?tab= so links land on it.
export function CredentialTabs({ tabs, cards, highlight }: { tabs: CredentialTab[]; cards: CredentialCard[]; highlight?: string }) {
  const [params, setParams] = useSearchParams()
  const open = tabFor(tabs, cards, params, highlight)
  const select = (id: string) =>
    setParams(
      (p) => {
        const next = new URLSearchParams(p)
        next.set('tab', id)
        return next
      },
      { replace: true },
    )
  return (
    <div>
      {/* Wraps instead of scrolling: overflow-x would also clip the tabs' -mb-px underline into a scroll bar. */}
      <div role="tablist" aria-label="Credentials" className="mb-3 flex flex-wrap gap-x-1 border-b border-border-hairline">
        {tabs.map((t) => {
          const attention = cards.some((c) => t.holds(c) && c.attention)
          return (
            <button
              key={t.id}
              id={`credentials-tab-${t.id}`}
              type="button"
              role="tab"
              aria-selected={open === t.id}
              aria-controls={`credentials-panel-${t.id}`}
              onClick={() => select(t.id)}
              className={cn(
                '-mb-px flex flex-none items-center gap-1.5 border-b-2 px-3 py-2 type-ui',
                open === t.id ? 'border-primary font-medium text-text-strong' : 'border-transparent text-text-muted hover:text-text-strong',
              )}
            >
              {t.label}
              {attention && (
                <>
                  <span className="size-1.5 rounded-full bg-status-failed" aria-hidden />
                  <span className="sr-only">{' (needs attention)'}</span>
                </>
              )}
            </button>
          )
        })}
      </div>
      {tabs.map((t) => (
        <div
          key={t.id}
          id={`credentials-panel-${t.id}`}
          role="tabpanel"
          aria-labelledby={`credentials-tab-${t.id}`}
          hidden={open !== t.id}
          className="space-y-3"
        >
          {cards.filter((c) => t.holds(c)).map((c) => (
            <div key={c.id}>{c.node}</div>
          ))}
        </div>
      ))}
    </div>
  )
}
