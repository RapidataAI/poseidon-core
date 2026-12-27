import type { Meta, StoryObj } from '@storybook/react-vite'
import { KeyboardShortcuts } from './KeyboardShortcuts'

const meta = { component: KeyboardShortcuts, args: { defaultOpen: true } } satisfies Meta<typeof KeyboardShortcuts>
export default meta
export const Default: StoryObj<typeof meta> = {}
