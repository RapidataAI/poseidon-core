import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn, userEvent, within } from 'storybook/test'
import type { Chat } from '@/api/types'
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Button } from '@/components/ui/button'
import { clickTrigger } from '@/test/play'
import { ChatRowMenu } from './ChatRowMenu'
import type { RowAction } from './chatRowActions'

const chat: Chat = { id: 'chat-1', title: 'Fix the flaky gateway webhook test', source: 'dashboard', vessel: 'session-abc', createdAt: '2026-10-20T08:00:00Z' }
const run = fn()
const actions: RowAction[] = [
  { id: 'read', label: 'Mark as unread', run },
  { id: 'done', label: 'Mark as done', run },
  { id: 'share', label: 'Share with', run },
  { id: 'rename', label: 'Rename…', run },
  { id: 'transfer', label: 'Transfer ownership', run },
  { id: 'delete', label: 'Delete chat', danger: true, run },
]

function RowMenu() {
  return (
    <div className="flex justify-end p-10">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="outline">Open</Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <ChatRowMenu kind="dropdown" chat={chat} actions={actions} />
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

const meta = { component: RowMenu, play: clickTrigger } satisfies Meta<typeof RowMenu>
export default meta
export const Open: StoryObj<typeof meta> = {}
export const Transfer: StoryObj<typeof meta> = {
  play: async (ctx) => {
    await clickTrigger(ctx)
    const body = within(ctx.canvasElement.ownerDocument.body)
    await userEvent.click(await body.findByRole('menuitem', { name: 'Transfer ownership' }))
  },
}
