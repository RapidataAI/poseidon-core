import type { Meta, StoryObj } from '@storybook/react-vite'
import { clickTrigger } from '@/test/play'
import { Trigger } from '@/test/stories'
import { ReassignPicker } from './ReassignPicker'

const meta = {
  component: ReassignPicker,
  args: { name: 'session-a1b2c3', currentEmail: 'riley@example.com', children: <Trigger /> },
  play: clickTrigger,
} satisfies Meta<typeof ReassignPicker>
export default meta
export const Open: StoryObj<typeof meta> = {}
