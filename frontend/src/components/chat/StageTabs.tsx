import type { ComponentType, ReactNode } from 'react'
import { cn } from '@/lib/utils'

export interface StageTabSpec {
  id: string
  label: string
  Icon: ComponentType<{ size?: number; className?: string }>
  badge?: ReactNode
  onIntent?: () => void
}

// StageTabs switches the conversation's stage, outside the terminal's frame so it stays the way back
// once the frame has the keyboard (WCAG 2.1.2). Below a 60rem @container only the icons show.
export function StageTabs({
  tabs,
  view,
  onChange,
  className,
}: {
  tabs: StageTabSpec[]
  view: string
  onChange: (view: string) => void
  className?: string
}) {
  return (
    <div
      role="tablist"
      aria-label="Conversation view"
      className={cn('flex flex-none items-center gap-0.5 rounded-lg bg-surface-inset p-0.5', className)}
      data-part="stage-tabs"
    >
      {tabs.map(({ id, label, Icon, badge, onIntent }) => {
        const active = view === id
        return (
          <button
            key={id}
            type="button"
            role="tab"
            aria-selected={active}
            aria-label={label}
            title={label}
            onClick={() => onChange(id)}
            onPointerEnter={onIntent}
            onFocus={onIntent}
            className={cn(
              'flex min-h-[28px] items-center justify-center gap-1.5 rounded-md px-2 py-1 type-ui font-semibold transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-ring',
              active ? 'bg-surface-panel text-text-strong shadow-sm' : 'text-text-muted hover:text-text-strong',
            )}
          >
            <Icon size={13} className="flex-none" />
            <span className="@max-[60rem]:hidden">{label}</span>
            {badge}
          </button>
        )
      })}
    </div>
  )
}

// StageBadge is the count a tab carries, e.g. the files a PR changes.
export function StageBadge({ children }: { children: ReactNode }) {
  return <b className="rounded bg-border-hairline px-1 type-meta font-semibold text-text-body">{children}</b>
}
