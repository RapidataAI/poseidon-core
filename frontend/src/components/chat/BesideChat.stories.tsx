import type { Meta, StoryObj } from '@storybook/react-vite'
import { Smartphone } from 'lucide-react'
import { expect, userEvent, within } from 'storybook/test'
import type { Chat } from '@/api/types'
import type { StageTab } from '@/modules/types'
import { floatMinimized, splitCollapsed } from '@/lib/besideChat'
import { FloatingBeside, SplitBeside } from './BesideChat'

const tab: StageTab = {
  id: 'device',
  label: 'Device',
  Icon: Smartphone,
  shows: () => true,
  beside: true,
  Body: () => (
    <div className="flex min-h-0 flex-1 items-center justify-center p-4">
      <div className="aspect-[9/20] h-full max-w-full rounded-xl border border-border-strong bg-black" />
    </div>
  ),
}
const slot = { chat: { id: 'chat-1', source: 'dashboard' } as Chat, sessionKey: '' }

// A stage tab's view beside the transcript, docked as a column or floating over it.
const meta = {
  title: 'Chat/BesideChat',
  component: SplitBeside,
  args: { tabs: [tab], slot },
  beforeEach: () => {
    splitCollapsed.set(false)
    floatMinimized.set(false)
  },
  render: (args) => (
    <div className="flex h-[720px] w-full max-w-full bg-surface-app">
      <div className="min-w-0 flex-1 p-6 type-body text-text-muted">Transcript</div>
      <SplitBeside {...args} />
    </div>
  ),
} satisfies Meta<typeof SplitBeside>
export default meta
type Story = StoryObj<typeof meta>

export const Docked: Story = {}

export const DockedCollapsed: Story = {
  play: async ({ canvasElement }) => {
    const c = within(canvasElement)
    await userEvent.click(c.getByLabelText('Collapse the side view'))
    await expect(c.getByLabelText('Show Device beside the chat')).toBeVisible()
  },
}

const renderFloating: Story['render'] = (args) => (
  <div className="relative flex h-[720px] w-full max-w-full bg-surface-app">
    <div className="p-6 type-body text-text-muted">Transcript</div>
    <FloatingBeside tabs={args.tabs} slot={args.slot} canDock />
  </div>
)

export const Floating: Story = { render: renderFloating }

export const FloatingMinimized: Story = {
  render: renderFloating,
  play: async ({ canvasElement }) => {
    const c = within(canvasElement)
    await userEvent.click(c.getByLabelText('Minimize the floating view'))
    await expect(c.getByRole('button', { name: 'Device' })).toBeVisible()
  },
}
