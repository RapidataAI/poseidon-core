import { useRef, useState, type PointerEvent } from 'react'
import { GripHorizontal, Minus, PanelRightClose, PanelRightOpen, PictureInPicture2 } from 'lucide-react'
import type { ChatSlotProps, StageTab } from '@/modules/types'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { RailSash } from '@/components/RailSash'
import { besideFloating, floatMinimized, splitCollapsed } from '@/lib/besideChat'
import { useRailWidth, type RailSize } from '@/lib/railWidth'

interface BesideProps {
  tabs: StageTab[]
  slot: ChatSlotProps
}

const SPLIT: RailSize = { key: 'besideChatWidth', initial: 360, min: 260 }

// SplitBeside docks the tabs' views as a resizable column right of the transcript, collapsible to a slim rail.
export function SplitBeside({ tabs, slot }: BesideProps) {
  const [width, setWidth] = useRailWidth(SPLIT)
  const collapsed = splitCollapsed.use()
  if (collapsed)
    return (
      <div data-part="beside-chat" className="flex w-11 flex-none flex-col items-center gap-1 border-l border-border-hairline bg-surface-panel py-2">
        {tabs.map(({ id, label, Icon }) => (
          <button
            key={id}
            type="button"
            title={`Show ${label} beside the chat`}
            aria-label={`Show ${label} beside the chat`}
            onClick={() => splitCollapsed.set(false)}
            className="rounded-md p-2 text-text-muted hover:bg-surface-hover hover:text-text-strong"
          >
            <Icon size={16} />
          </button>
        ))}
      </div>
    )
  return (
    <>
      <RailSash size={SPLIT} width={width} onWidth={setWidth} side="right" label="Resize the side view" />
      <aside data-part="beside-chat" style={{ width }} className="flex flex-none flex-col bg-surface-panel">
        <div className="flex h-9 flex-none items-center justify-end gap-0.5 border-b border-border-hairline px-2">
          <button
            type="button"
            title="Pop out"
            aria-label="Float the side view over the chat"
            onClick={() => besideFloating.set(true)}
            className="rounded-md p-1.5 text-text-muted hover:bg-surface-hover hover:text-text-strong"
          >
            <PictureInPicture2 size={16} />
          </button>
          <button
            type="button"
            title="Collapse"
            aria-label="Collapse the side view"
            onClick={() => splitCollapsed.set(true)}
            className="rounded-md p-1.5 text-text-muted hover:bg-surface-hover hover:text-text-strong"
          >
            <PanelRightClose size={16} />
          </button>
        </div>
        {tabs.map(({ id, Body }) => (
          <div key={id} className="flex min-h-0 flex-1 flex-col">
            <SlotBoundary moduleId={id} slot="besideTab" resetKey={slot.chat.id}>
              <Body {...slot} />
            </SlotBoundary>
          </div>
        ))}
      </aside>
    </>
  )
}

const FLOAT_W = 300
const EDGE = 16

// FloatingBeside floats the tabs' views over the transcript as a phone you drag by its grip or tuck into a pill.
export function FloatingBeside({ tabs, slot, canDock }: BesideProps & { canDock: boolean }) {
  const minimized = floatMinimized.use()
  // Offset from the stage's bottom-right corner, so the window stays put as the stage resizes.
  const [at, setAt] = useState({ right: EDGE, bottom: EDGE })
  const drag = useRef<{ x: number; y: number; right: number; bottom: number } | null>(null)
  const box = useRef<HTMLDivElement>(null)

  const onDown = (e: PointerEvent<HTMLElement>) => {
    if (e.button !== 0) return
    e.currentTarget.setPointerCapture(e.pointerId)
    drag.current = { x: e.clientX, y: e.clientY, ...at }
  }
  const onMove = (e: PointerEvent<HTMLElement>) => {
    const d = drag.current
    const el = box.current
    const stage = el?.offsetParent?.getBoundingClientRect()
    if (!d || !el || !stage) return
    const maxRight = stage.width - el.offsetWidth - EDGE
    const maxBottom = stage.height - el.offsetHeight - EDGE
    setAt({
      right: Math.min(maxRight, Math.max(EDGE, d.right - (e.clientX - d.x))),
      bottom: Math.min(maxBottom, Math.max(EDGE, d.bottom - (e.clientY - d.y))),
    })
  }

  if (minimized)
    return (
      <div data-part="beside-chat" className="absolute right-4 bottom-28 z-20 flex gap-1">
        {tabs.map(({ id, label, Icon }) => (
          <button
            key={id}
            type="button"
            onClick={() => floatMinimized.set(false)}
            className="flex items-center gap-1.5 rounded-full border border-border-hairline bg-surface-panel px-3 py-1.5 type-ui text-text-muted shadow-lg hover:text-text-strong"
          >
            <Icon size={14} />
            {label}
          </button>
        ))}
      </div>
    )
  return (
    <div
      ref={box}
      data-part="beside-chat"
      style={{ right: at.right, bottom: at.bottom, width: FLOAT_W }}
      className="absolute z-20 flex h-[min(720px,calc(100%-2rem))] flex-col overflow-hidden rounded-2xl border border-border-hairline bg-surface-panel shadow-2xl"
    >
      <div
        onPointerDown={onDown}
        onPointerMove={onMove}
        onPointerUp={() => (drag.current = null)}
        onPointerCancel={() => (drag.current = null)}
        className="flex h-7 flex-none cursor-grab touch-none items-center justify-center border-b border-border-hairline text-text-faint active:cursor-grabbing"
      >
        <GripHorizontal size={14} aria-hidden />
        {canDock && (
          <button
            type="button"
            title="Dock beside the chat"
            aria-label="Dock the floating view beside the chat"
            onPointerDown={(e) => e.stopPropagation()}
            onClick={() => besideFloating.set(false)}
            className="absolute right-8 rounded p-1 text-text-muted hover:bg-surface-hover hover:text-text-strong"
          >
            <PanelRightOpen size={14} />
          </button>
        )}
        <button
          type="button"
          title="Minimize"
          aria-label="Minimize the floating view"
          onPointerDown={(e) => e.stopPropagation()}
          onClick={() => floatMinimized.set(true)}
          className="absolute right-1.5 rounded p-1 text-text-muted hover:bg-surface-hover hover:text-text-strong"
        >
          <Minus size={14} />
        </button>
      </div>
      {tabs.map(({ id, Body }) => (
        <div key={id} className="flex min-h-0 flex-1 flex-col">
          <SlotBoundary moduleId={id} slot="besideTab" resetKey={slot.chat.id}>
            <Body {...slot} />
          </SlotBoundary>
        </div>
      ))}
    </div>
  )
}
