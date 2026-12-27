import type { Meta, StoryObj } from '@storybook/react-vite'
import { clickTrigger } from '@/test/play'
import { AccountSheet } from './AccountSheet'

const meta = { component: AccountSheet } satisfies Meta<typeof AccountSheet>
export default meta
export const Open: StoryObj<typeof meta> = { play: (ctx) => clickTrigger(ctx, 'Account') }
