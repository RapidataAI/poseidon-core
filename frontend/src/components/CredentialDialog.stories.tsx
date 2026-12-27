import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { CredentialDialog } from './CredentialDialog'

const meta = { component: CredentialDialog, args: { open: true, onOpenChange: fn() } } satisfies Meta<typeof CredentialDialog>
export default meta
type Story = StoryObj<typeof meta>
export const Default: Story = {}
export const HighlightOpenRouter: Story = { args: { highlight: 'openrouter' } }
