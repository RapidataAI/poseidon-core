import type { Meta, StoryObj } from '@storybook/react-vite'
import { clickTrigger } from '@/test/play'
import { Trigger } from '@/test/stories'
import { CredentialPicker } from './CredentialPicker'

const meta = {
  component: CredentialPicker,
  args: { name: 'session-a1b2c3', currentTokenId: 'tok_mock01', children: <Trigger /> },
  play: clickTrigger,
} satisfies Meta<typeof CredentialPicker>
export default meta
export const Open: StoryObj<typeof meta> = {}
