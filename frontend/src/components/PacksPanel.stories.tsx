import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { HistoryDialog } from './PacksPanel'

const meta = {
  component: HistoryDialog,
  args: { pack: 'org/example', rev: 4, onClose: fn() },
} satisfies Meta<typeof HistoryDialog>
export default meta
export const History: StoryObj<typeof meta> = {}
