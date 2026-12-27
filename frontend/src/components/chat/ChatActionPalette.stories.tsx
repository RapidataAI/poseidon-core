import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import type { Chat } from '@/api/types'
import { ChatActionPalette } from './ChatActionPalette'

const chat: Chat = { id: 'chat-1', title: 'Fix the flaky gateway webhook test', source: 'dashboard', vessel: 'session-abc', createdAt: '2026-10-20T08:00:00Z' }
const run = fn()

const meta = {
  component: ChatActionPalette,
  args: {
    chat,
    title: chat.title!,
    onOpenChange: fn(),
    actions: [
      { id: 'read', label: 'Mark as unread', run },
      { id: 'done', label: 'Mark as done', run },
      { id: 'pin', label: 'Pin to top', run },
      { id: 'share', label: 'Share…', run },
      { id: 'rename', label: 'Rename…', run },
      { id: 'fork', label: 'Fork chat', run },
      { id: 'transfer', label: 'Transfer ownership', run },
      { id: 'delete', label: 'Delete chat', danger: true, run },
    ],
  },
} satisfies Meta<typeof ChatActionPalette>
export default meta
export const Open: StoryObj<typeof meta> = {}
