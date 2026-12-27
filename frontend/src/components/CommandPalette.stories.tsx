import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { CommandPalette } from './CommandPalette'

const meta = { component: CommandPalette, args: { open: true, onOpenChange: fn() } } satisfies Meta<typeof CommandPalette>
export default meta
export const Default: StoryObj<typeof meta> = {}
