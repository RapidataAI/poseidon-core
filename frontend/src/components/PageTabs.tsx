import type { ReactNode } from 'react'
import { useSearchParams } from 'react-router-dom'
import { cn } from '@/lib/utils'

export interface TabPart {
  id: string
  title: string
  blurb?: string
  count?: string
  summary?: ReactNode
  body: ReactNode
}

const OVERVIEW = 'overview'

// PageTabs opens on an overview card per part; a card or a tab shows that part alone.
// The open tab lives in ?tab=, so a save that remounts the page keeps it; without one, `fallback` opens.
export function PageTabs({ parts, label, fallback }: { parts: TabPart[]; label: string; fallback?: string }) {
  const [params, setParams] = useSearchParams()
  if (parts.length === 1) return <Part part={parts[0]} heading />
  const asked = params.get('tab')
  const tab = [asked, fallback].find((id) => parts.some((x) => x.id === id)) ?? OVERVIEW
  const part = parts.find((x) => x.id === tab)
  const open = (id: string) => {
    const next = new URLSearchParams(params)
    next.set('tab', id)
    setParams(next, { replace: true })
  }
  return (
    <>
      <div role="tablist" aria-label={label} className="scroll flex gap-1 overflow-x-auto border-b border-border-hairline">
        {[{ id: OVERVIEW, title: 'Overview' } as TabPart, ...parts].map((t) => (
          <button
            key={t.id}
            type="button"
            role="tab"
            aria-selected={tab === t.id}
            onClick={() => open(t.id)}
            className={cn(
              '-mb-px flex flex-none items-center gap-1.5 border-b-2 px-3 py-2 type-ui',
              tab === t.id ? 'border-primary font-medium text-text-strong' : 'border-transparent text-text-muted hover:text-text-strong',
            )}
          >
            {t.title}
            {t.count && <span className="rounded bg-surface-inset px-1.5 type-meta text-text-muted">{t.count}</span>}
          </button>
        ))}
      </div>
      {part ? (
        <Part part={part} />
      ) : (
        <div role="tabpanel" aria-label="Overview" className="grid gap-2 pt-5 sm:grid-cols-2">
          {parts.map((x, i) => (
            <button
              key={x.id}
              type="button"
              onClick={() => open(x.id)}
              className={cn(
                'flex flex-col gap-1 rounded-lg border border-border-hairline p-3 text-left hover:bg-surface-hover',
                i === parts.length - 1 && parts.length % 2 === 1 && 'sm:col-span-2',
              )}
            >
              <span className="flex items-center gap-2 type-label uppercase text-text-muted">
                {x.title}
                {x.count && <span className="normal-case">{x.count}</span>}
              </span>
              <span className="line-clamp-2 type-ui text-text-body">{x.summary ?? x.blurb}</span>
            </button>
          ))}
        </div>
      )}
    </>
  )
}

function Part({ part, heading }: { part: TabPart; heading?: boolean }) {
  return (
    <section role="tabpanel" aria-label={part.title} className={cn('flex flex-col gap-3', heading ? 'pt-2' : 'pt-5')}>
      {heading && <h2 className="type-heading text-text-strong">{part.title}</h2>}
      {part.blurb && <p className="type-meta text-text-muted">{part.blurb}</p>}
      {part.body}
    </section>
  )
}
