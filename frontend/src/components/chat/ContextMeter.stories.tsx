import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { clickTrigger } from '@/test/play'
import { ContextMeter } from './ContextMeter'

const meta = {
  component: ContextMeter,
  args: { tokens: 128_000, window: 1_000_000, onCompact: fn() },
  decorators: [(S) => <div className="flex justify-end p-10 pt-56"><S /></div>],
} satisfies Meta<typeof ContextMeter>
export default meta
type Story = StoryObj<typeof meta>
export const Low: Story = {}
export const Filling: Story = { args: { tokens: 670_000 } }
export const NearlyFull: Story = { args: { tokens: 905_000 } }
export const Open: Story = { args: { tokens: 905_000 }, play: (ctx) => clickTrigger(ctx, 'Context') }
export const OpenSplit: Story = { args: { tokens: 275_000, baseline: 57_000 }, play: (ctx) => clickTrigger(ctx, 'Context') }
export const OpenReadOnly: Story = { args: { tokens: 670_000, onCompact: undefined }, play: (ctx) => clickTrigger(ctx, 'Context') }
