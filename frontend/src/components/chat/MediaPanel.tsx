import { useState } from 'react'
import {
  File,
  FileArchive,
  FileAudio,
  FileBox,
  FileSpreadsheet,
  FileText,
  Film,
  Image as ImageGlyph,
  ImageOff,
  Images,
  MessageSquareText,
  PanelsTopLeft,
  Play,
  X,
  type LucideIcon,
} from 'lucide-react'
import type { ChatMediaItem, ChatMediaKind } from '@/lib/chatMedia'
import { timeAgo } from '@/lib/format'
import { cn } from '@/lib/utils'
import { Lightbox, type GalleryImage } from './Lightbox'

type Tab = 'all' | 'media' | 'pages' | 'files'

const TABS: { id: Tab; label: string; kinds: ChatMediaKind[] }[] = [
  { id: 'all', label: 'All', kinds: ['image', 'video', 'page', 'file'] },
  { id: 'media', label: 'Media', kinds: ['image', 'video'] },
  { id: 'pages', label: 'Pages', kinds: ['page'] },
  { id: 'files', label: 'Files', kinds: ['file'] },
]

// How many of each the All tab shows before "See all".
const PREVIEW = { media: 6, list: 4 }

export function MediaToggle({ open, onToggle }: { open: boolean; onToggle: () => void }) {
  return (
    <button
      onClick={onToggle}
      aria-label="Media and files in this chat"
      title="Media and files in this chat"
      aria-pressed={open}
      className={cn('rounded-md p-2 hover:bg-surface-hover', open ? 'text-primary' : 'text-text-muted hover:text-text-strong')}
    >
      <Images size={16} />
    </button>
  )
}

export interface MediaBodyProps {
  items: ChatMediaItem[]
  // Older turns are still being read, so the list may grow.
  loading?: boolean
  onShowInChat: (item: ChatMediaItem) => void
  // Opens the viewer outside a modal sheet, whose locked page would leave it unclickable.
  onView?: (images: GalleryImage[], index: number) => void
}

// MediaPanel docks beside the transcript like the details panel, in its place while open.
export function MediaPanel({ onClose, fullHeight, ...body }: MediaBodyProps & { onClose: () => void; fullHeight?: boolean }) {
  return (
    <aside data-part="media-panel" aria-label="Media and files" className="flex w-[300px] flex-none flex-col border-l border-border-hairline bg-surface-panel">
      <div className={cn('flex flex-none items-center justify-between border-b border-border-hairline px-4', fullHeight ? 'h-12 pr-2' : 'h-14')}>
        <span className="type-heading text-text-strong">In this chat</span>
        <button onClick={onClose} aria-label="Close" className="rounded-md p-1.5 text-text-muted hover:bg-surface-hover hover:text-text-strong">
          <X size={16} />
        </button>
      </div>
      <div className="scroll min-h-0 flex-1 overflow-y-auto">
        <MediaBody {...body} />
      </div>
    </aside>
  )
}

// MediaBody is the panel's content without a frame, for the docked panel and the phone's sheet alike.
export function MediaBody({ items, loading, onShowInChat, onView }: MediaBodyProps) {
  const [tab, setTab] = useState<Tab>('all')
  // The gallery as it was when opened, so a share arriving meanwhile doesn't swap the picture shown.
  const [viewer, setViewer] = useState<{ images: GalleryImage[]; index: number } | null>(null)
  const counts = Object.fromEntries(TABS.map((t) => [t.id, items.filter((i) => t.kinds.includes(i.kind)).length])) as Record<Tab, number>
  const tabs = TABS.filter((t) => t.id === 'all' || counts[t.id] > 0)
  const shown = tabs.some((t) => t.id === tab) ? tab : 'all'
  const of = (id: Tab) => items.filter((i) => TABS.find((t) => t.id === id)!.kinds.includes(i.kind))
  const media = of('media')
  const open = (item: ChatMediaItem) => {
    const images = media.map((m) => ({ src: m.url, alt: m.name, video: m.kind === 'video' }))
    if (onView) onView(images, media.indexOf(item))
    else setViewer({ images, index: media.indexOf(item) })
  }

  if (items.length === 0) {
    return (
      <div className="px-4 py-10 text-center">
        <p className="type-ui text-text-muted">{loading ? 'Reading this chat…' : 'Nothing shared yet'}</p>
        {!loading && <p className="mt-1 type-meta text-text-faint">Images, pages and files from this chat land here.</p>}
      </div>
    )
  }
  return (
    <div className="space-y-4 p-3">
      {tabs.length > 2 && (
        <div role="tablist" aria-label="What to show" className="flex items-center gap-0.5 rounded-lg bg-surface-inset p-0.5">
          {tabs.map((t) => (
            <button
              key={t.id}
              type="button"
              role="tab"
              aria-selected={shown === t.id}
              onClick={() => setTab(t.id)}
              className={cn(
                'flex min-h-[28px] flex-1 items-center justify-center gap-1 rounded-md px-1.5 py-1 type-ui font-semibold transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                shown === t.id ? 'bg-surface-panel text-text-strong shadow-sm' : 'text-text-muted hover:text-text-strong',
              )}
            >
              {t.label}
              <span className="type-meta font-normal text-text-faint">{counts[t.id]}</span>
            </button>
          ))}
        </div>
      )}
      {(shown === 'all' || shown === 'media') && media.length > 0 && (
        <Group title="Media" count={media.length} more={shown === 'all' && media.length > PREVIEW.media ? () => setTab('media') : undefined}>
          <div className="grid grid-cols-3 gap-1.5">
            {(shown === 'all' ? media.slice(0, PREVIEW.media) : media).map((item) => (
              <Thumb key={item.key} item={item} onOpen={() => open(item)} onShowInChat={() => onShowInChat(item)} />
            ))}
          </div>
        </Group>
      )}
      {(['pages', 'files'] as const).map((id) => {
        const list = of(id)
        if (list.length === 0 || (shown !== 'all' && shown !== id)) return null
        const cut = shown === 'all' && list.length > PREVIEW.list
        return (
          <Group key={id} title={id === 'pages' ? 'Pages' : 'Files'} count={list.length} more={cut ? () => setTab(id) : undefined}>
            <ul className="-mx-1">
              {(cut ? list.slice(0, PREVIEW.list) : list).map((item) => (
                <ItemRow key={item.key} item={item} onShowInChat={() => onShowInChat(item)} />
              ))}
            </ul>
          </Group>
        )
      })}
      {loading && <p className="text-center type-meta text-text-faint">Reading older messages…</p>}
      <Lightbox
        images={viewer?.images ?? []}
        index={viewer?.index ?? null}
        onIndexChange={(index) => setViewer((v) => (v ? { ...v, index } : v))}
        onClose={() => setViewer(null)}
      />
    </div>
  )
}

function Group({ title, count, more, children }: { title: string; count: number; more?: () => void; children: React.ReactNode }) {
  return (
    <section>
      <div data-part="drawer-head" className="mb-2 flex items-baseline justify-between gap-2 px-0.5 text-text-faint">
        <h3 className="type-label">{title}</h3>
        {more && (
          <button type="button" onClick={more} className="type-meta hover:text-text-strong hover:underline">
            See all {count}
          </button>
        )}
      </div>
      {children}
    </section>
  )
}

const SHOW_IN_CHAT = 'Show in chat'

function Thumb({ item, onOpen, onShowInChat }: { item: ChatMediaItem; onOpen: () => void; onShowInChat: () => void }) {
  const [broken, setBroken] = useState(false)
  return (
    <div className="group relative aspect-square overflow-hidden rounded-md bg-surface-inset">
      <button type="button" onClick={onOpen} aria-label={`Open ${item.name}`} title={item.name} className="block size-full focus:outline-none focus-visible:ring-2 focus-visible:ring-ring">
        {broken ? (
          <span className="flex size-full items-center justify-center text-text-faint">
            <ImageOff size={18} />
          </span>
        ) : !item.preview ? (
          // An outside URL the transcript never loads waits for a click, so opening the panel contacts no new host.
          <span className="flex size-full flex-col items-center justify-center gap-1 p-1.5 text-text-muted">
            {item.kind === 'video' ? <Film size={18} /> : <ImageGlyph size={18} />}
            <span className="w-full truncate text-center type-meta text-text-faint">{item.where}</span>
          </span>
        ) : item.kind === 'video' ? (
          <>
            <video src={`${item.url}#t=0.1`} preload="metadata" muted playsInline onError={() => setBroken(true)} className="size-full object-cover" />
            <span className="absolute bottom-1 left-1 flex size-5 items-center justify-center rounded-full bg-black/60 text-white">
              <Play size={11} fill="currentColor" />
            </span>
          </>
        ) : (
          <img src={item.url} alt={item.name} loading="lazy" referrerPolicy="no-referrer" onError={() => setBroken(true)} className="size-full object-cover" />
        )}
      </button>
      <button
        type="button"
        onClick={onShowInChat}
        aria-label={`${SHOW_IN_CHAT}: ${item.name}`}
        title={SHOW_IN_CHAT}
        className="absolute right-1 top-1 flex size-6 items-center justify-center rounded-md bg-black/60 text-white opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100 [@media(hover:none)]:opacity-100"
      >
        <MessageSquareText size={13} />
      </button>
    </div>
  )
}

function ItemRow({ item, onShowInChat }: { item: ChatMediaItem; onShowInChat: () => void }) {
  const meta = [item.where, timeAgo(item.at)].filter(Boolean).join(' · ')
  return (
    <li className="group flex items-center gap-1 rounded-lg hover:bg-surface-hover">
      <a href={item.url} target="_blank" rel="noopener noreferrer" title={item.name} className="flex min-w-0 flex-1 items-center gap-2.5 rounded-lg px-1 py-1.5 focus:outline-none focus-visible:ring-2 focus-visible:ring-ring">
        <span className="flex size-8 flex-none items-center justify-center rounded-md bg-surface-inset text-text-muted">
          <ItemGlyph item={item} />
        </span>
        <span className="min-w-0">
          <span className="block truncate type-ui text-text-strong">{item.name}</span>
          {meta && <span className="block truncate type-meta text-text-faint">{meta}</span>}
        </span>
      </a>
      <button
        type="button"
        onClick={onShowInChat}
        aria-label={`${SHOW_IN_CHAT}: ${item.name}`}
        title={SHOW_IN_CHAT}
        className="mr-1 flex size-7 flex-none items-center justify-center rounded-md text-text-muted opacity-0 transition-opacity hover:bg-surface-panel hover:text-text-strong group-hover:opacity-100 focus-visible:opacity-100 [@media(hover:none)]:opacity-100"
      >
        <MessageSquareText size={14} />
      </button>
    </li>
  )
}

const FILE_GLYPHS: [string[], LucideIcon][] = [
  [['csv', 'tsv', 'xls', 'xlsx', 'parquet'], FileSpreadsheet],
  [['zip', 'tar', 'gz', 'tgz', '7z'], FileArchive],
  [['mp3', 'wav', 'ogg', 'm4a', 'flac'], FileAudio],
  [['glb', 'gltf', 'obj', 'ply'], FileBox],
  [['pdf', 'txt', 'md', 'log', 'doc', 'docx', 'json', 'jsonl'], FileText],
]

function ItemGlyph({ item }: { item: ChatMediaItem }) {
  const ext = item.name.split('.').pop()?.toLowerCase() ?? ''
  if (item.kind === 'page') return <PanelsTopLeft size={15} />
  const Glyph = FILE_GLYPHS.find(([exts]) => exts.includes(ext))?.[1]
  return Glyph ? <Glyph size={15} /> : <File size={15} />
}
