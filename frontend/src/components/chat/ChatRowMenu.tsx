import { Fragment } from 'react'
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

// ChatRowMenu is the items of a row's right-click menu and of its ⋯ button, which are one list.
export function ChatRowMenu({ kind, chat, actions }: { kind: Kind; chat: Chat; actions: RowAction[] }) {
  const { Item, Separator } = PARTS[kind]
  const manage = ['share', 'rename', 'fork', 'transfer']
  const groups = [
    actions.filter((a) => !manage.includes(a.id) && a.id !== 'delete'),
    actions.filter((a) => manage.includes(a.id)),
    actions.filter((a) => a.id === 'delete'),
  ].filter((g) => g.length)
  return groups.map((g, i) => (
    <Fragment key={i}>
      {i > 0 && <Separator />}
      {g.map((a) =>
        a.id === 'transfer' ? (
          <TransferSubmenu key={a.id} kind={kind} chat={chat} />
        ) : a.choices?.length ? (
          <ChoiceSubmenu key={a.id} kind={kind} action={a} />
        ) : (
          <Item key={a.id} variant={a.danger ? 'destructive' : undefined} onClick={a.run}>
            {a.label}
          </Item>
        ),
      )}
    </Fragment>
  ))
}

function ChoiceSubmenu({ kind, action }: { kind: Kind; action: RowAction }) {
  const { Item, Sub, SubTrigger, SubContent } = PARTS[kind]
  return (
    <Sub>
      <SubTrigger>{action.label}</SubTrigger>
      <SubContent>
        {action.choices?.map((c) => (
          <Item key={c.id} onClick={c.run}>
            <span className="flex-1">{c.label}</span>
            {c.hint && <span className="ml-4 type-meta text-text-faint">{c.hint}</span>}
          </Item>
        ))}
      </SubContent>
    </Sub>
  )
}

// Transfer reassigns the chat's own vessel, so the chat moves to the new
// owner's sidebar. A plain list, no search box: Radix's menu typeahead fights a text input.
function TransferSubmenu({ kind, chat }: { kind: Kind; chat: Chat }) {
  const { Item, Sub, SubTrigger, SubContent } = PARTS[kind]
  const { users, transfer } = useTransferChat(chat)
  return (
    <Sub>
      <SubTrigger>Transfer ownership</SubTrigger>
      <SubContent className="max-h-64 overflow-y-auto">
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
      </SubContent>
    </Sub>
  )
}
