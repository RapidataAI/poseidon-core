import type { Meta, StoryObj } from '@storybook/react-vite'
import { Inbox, MessageSquare, Play, Settings } from 'lucide-react'
import { clickTrigger } from '@/test/play'
import { MoreTab } from './MobileTabBar'

const tab = (id: string, label: string, icon: typeof Inbox) => ({ id, label, path: `/${id}`, icon, match: [`/${id}`] })

const meta = {
  component: MoreTab,
  decorators: [(Story) => <nav className="flex w-full border-t border-border-strong bg-surface-panel"><Story /></nav>],
  args: {
    active: false,
    rest: [
      { group: { id: 'chat', label: 'Chat', icon: MessageSquare, tabs: ['chat'] }, tabs: [tab('chat', 'Chat', MessageSquare)] },
      {
        group: { id: 'inbox', label: 'For you', icon: Inbox, tabs: ['inbox', 'runs'] },
        tabs: [tab('inbox', 'Inbox', Inbox), tab('runs', 'Runs', Play)],
      },
      { group: { id: 'settings', label: 'Settings', icon: Settings, tabs: ['settings'] }, tabs: [tab('settings', 'Settings', Settings)] },
    ],
  },
} satisfies Meta<typeof MoreTab>
export default meta
export const Open: StoryObj<typeof meta> = { play: (ctx) => clickTrigger(ctx, 'More') }
