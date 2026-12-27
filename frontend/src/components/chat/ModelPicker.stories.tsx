import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { clickTrigger } from '@/test/play'
import { ModelPicker } from './ModelPicker'

const meta = {
  component: ModelPicker,
  args: { harness: 'claude', model: 'claude-opus-5-5', onSelect: fn(), onEffort: fn(), effort: 'high', canSwitch: true },
  decorators: [(S) => <div className="p-10"><S /></div>],
} satisfies Meta<typeof ModelPicker>
export default meta
type Story = StoryObj<typeof meta>
export const Chip: Story = {}
export const Band: Story = { args: { variant: 'band', note: 'applies to this vessel' } }
export const ChipOpen: Story = { play: (ctx) => clickTrigger(ctx, 'Model') }
export const BandOpen: Story = { ...Band, play: (ctx) => clickTrigger(ctx, 'Model') }
export const BandOpenPinnable: Story = {
  ...BandOpen,
  args: { ...BandOpen.args, onPin: fn(), pinnedModel: 'claude-opus-5-5', note: 'applies to this new chat' },
}
