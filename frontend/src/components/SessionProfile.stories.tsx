import type { Meta, StoryObj } from '@storybook/react-vite'
import { clickTrigger } from '@/test/play'
import { ProfileRow } from './SessionProfile'

const meta = {
  component: ProfileRow,
  args: { railLink: () => 'flex items-center gap-2 rounded-lg px-3 py-2 type-ui font-medium' },
  decorators: [(S) => <div className="w-[200px] p-10"><S /></div>],
} satisfies Meta<typeof ProfileRow>
export default meta
export const Row: StoryObj<typeof meta> = {}
export const Switching: StoryObj<typeof meta> = { play: (ctx) => clickTrigger(ctx, 'Switch profile') }
