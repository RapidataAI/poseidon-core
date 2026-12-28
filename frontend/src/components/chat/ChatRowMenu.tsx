import { Fragment, useState, type ReactNode } from 'react'
import { ChevronLeft, ChevronRight } from 'lucide-react'
import type { Chat } from '@/api/types'
import { Avatar } from '@/components/Avatar'
import {
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuSub,
  ContextMenuSubContent,
  ContextMenuSubTrigger,
} from '@/components/ui/context-menu'
import {
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
} from '@/components/ui/dropdown-menu'
import { useIsMobile } from '@/lib/useMediaQuery'
import { useTransferChat, type RowAction } from './chatRowActions'

const PARTS = {
  context: {
    Item: ContextMenuItem,
    Separator: ContextMenuSeparator,
    Sub: ContextMenuSub,
    SubTrigger: ContextMenuSubTrigger,
    SubContent: ContextMenuSubContent,
  },
  dropdown: {
    Item: DropdownMenuItem,
    Separator: DropdownMenuSeparator,
    Sub: DropdownMenuSub,
    SubTrigger: DropdownMenuSubTrigger,
    SubContent: DropdownMenuSubContent,
  },
}
type Kind = keyof typeof PARTS

// A phone has no room beside a menu for a side submenu, so there one opens in the menu's place.
type Nest = { inline: boolean; openId: string | null; drill: (id: string | null) => void }

// ChatRowMenu is the items of a row's right-click menu and of its ⋯ button, which are one list.
export function ChatRowMenu({ kind, chat, actions }: { kind: Kind; chat: Chat; actions: RowAction[] }) {
  const { Item, Separator } = PARTS[kind]
  const [openId, drill] = useState<string | null>(null)
  const nest: Nest = { inline: useIsMobile(), openId, drill }
  const manage = ['share', 'rename', 'fork', 'transfer']
  const drilled = nest.inline ? actions.filter((a) => a.id === openId) : []
  const groups = drilled.length
    ? [drilled]
    : [
        actions.filter((a) => !manage.includes(a.id) && a.id !== 'delete'),
        actions.filter((a) => manage.includes(a.id)),
        actions.filter((a) => a.id === 'delete'),
      ].filter((g) => g.length)
  return groups.map((g, i) => (
    <Fragment key={i}>
      {i > 0 && <Separator />}
      {g.map((a) =>
        a.id === 'transfer' ? (
          <TransferSubmenu key={a.id} kind={kind} nest={nest} chat={chat} />
        ) : a.choices?.length ? (
          <ChoiceSubmenu key={a.id} kind={kind} nest={nest} action={a} />
        ) : (
          <Item key={a.id} variant={a.danger ? 'destructive' : undefined} onClick={a.run}>
            {a.label}
          </Item>
        ),
      )}
    </Fragment>
  ))
}

type SubmenuProps = { kind: Kind; nest: Nest; id: string; label: string; className?: string; children: ReactNode }

function Submenu({ kind, nest, id, label, className, children }: SubmenuProps) {
  const { Item, Separator, Sub, SubTrigger, SubContent } = PARTS[kind]
  if (!nest.inline) {
    return (
      <Sub>
        <SubTrigger>{label}</SubTrigger>
        <SubContent className={className}>{children}</SubContent>
      </Sub>
    )
  }
  const drillTo = (next: string | null) => (e: Event) => {
    e.preventDefault()
    nest.drill(next)
  }
  if (nest.openId !== id) {
    return (
      <Item onSelect={drillTo(id)}>
        <span className="flex-1">{label}</span>
        <ChevronRight size={16} className="text-text-muted" />
      </Item>
    )
  }
  return (
    <>
      <Item className="gap-2" onSelect={drillTo(null)}>
        <ChevronLeft size={16} className="text-text-muted" />
        <span className="flex-1">{label}</span>
      </Item>
      <Separator />
      <div className="max-w-[calc(100vw-2rem)]">{children}</div>
    </>
  )
}

function ChoiceSubmenu({ kind, nest, action }: { kind: Kind; nest: Nest; action: RowAction }) {
  const { Item } = PARTS[kind]
  return (
    <Submenu kind={kind} nest={nest} id={action.id} label={action.label}>
      {action.choices?.map((c) => (
        <Item key={c.id} onClick={c.run}>
          <span className="flex-1">{c.label}</span>
          {c.hint && <span className="ml-4 type-meta text-text-faint">{c.hint}</span>}
        </Item>
      ))}
    </Submenu>
  )
}

// Transfer reassigns the chat's own vessel, so the chat moves to the new
// owner's sidebar. A plain list, no search box: Radix's menu typeahead fights a text input.
function TransferSubmenu({ kind, nest, chat }: { kind: Kind; nest: Nest; chat: Chat }) {
  const { Item } = PARTS[kind]
  const { users, transfer } = useTransferChat(chat)
  return (
    <Submenu kind={kind} nest={nest} id="transfer" label="Transfer ownership" className="max-h-64 overflow-y-auto">
      {users.length === 0 ? (
        <Item disabled>No teammates found</Item>
      ) : (
        users.map((u) => (
          <Item key={u.email} className="gap-2" onClick={() => transfer(u.id)}>
            <Avatar name={u.name} email={u.email} sizePx={18} />
            <span className="min-w-0 flex-1 truncate">{u.name || u.email}</span>
          </Item>
        ))
      )}
    </Submenu>
  )
}
