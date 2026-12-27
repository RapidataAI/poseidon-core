import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { Pin } from 'lucide-react'
import { clickTrigger } from '@/test/play'
import { SelectionBar } from './ChatListBars'

const meta = {
  component: SelectionBar,
  decorators: [(Story) => <div className="w-72 p-2 pt-72"><Story /></div>],
  args: {
    count: 3,
    onDone: fn(),
    onRead: fn(),
    extra: [{ id: 'pin', label: 'Pin', Icon: Pin, run: fn() }],
    onExtra: fn(),
    onShare: fn(),
    onDelete: fn(),
    onClear: fn(),
  },
} satisfies Meta<typeof SelectionBar>
export default meta
export const Bar: StoryObj<typeof meta> = {}
export const SharedOnly: StoryObj<typeof meta> = { args: { sharedOnly: true } }
export const ShareToView: StoryObj<typeof meta> = { play: (ctx) => clickTrigger(ctx, 'Share to view…') }
