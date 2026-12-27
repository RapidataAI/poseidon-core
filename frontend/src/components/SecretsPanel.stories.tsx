import type { Meta, StoryObj } from '@storybook/react-vite'
import { clickTrigger } from '@/test/play'
import { SecretsPanel } from './SecretsPanel'

const meta = {
  component: SecretsPanel,
  args: { layer: 'user' },
  decorators: [(S) => <div className="max-w-[560px] p-6"><S /></div>],
} satisfies Meta<typeof SecretsPanel>
export default meta
export const Mine: StoryObj<typeof meta> = {}
export const Org: StoryObj<typeof meta> = { args: { layer: 'org' } }
export const EditWriteRuns: StoryObj<typeof meta> = { play: (ctx) => clickTrigger(ctx, 'Edit what write runs get for DATABASE_URL') }
export const NewSecret: StoryObj<typeof meta> = { parameters: { route: '/?secret=LINEAR_API_KEY' } }
