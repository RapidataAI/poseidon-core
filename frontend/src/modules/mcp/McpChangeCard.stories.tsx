import type { Meta, StoryObj } from '@storybook/react-vite'
import { McpChangeCard } from './McpChangeCard'
import type { McpChangeSet } from './types'

const IMAGE_OVERLAY: McpChangeSet = {
  id: 41,
  vesselName: 'ves-budget-cap',
  ownerId: 'u-riley',
  ownerEmail: 'riley@example.com',
  serverId: 'gslides',
  serverTitle: 'Google Slides',
  state: 'pending',
  summary: 'Swap the Q3 P&L chart on slide 4 for the corrected one',
  callCount: 1,
  createdAt: '2026-11-16T09:00:00Z',
  expiresAt: '2099-11-17T09:00:00Z',
}

const FILE_OVERLAY: McpChangeSet = {
  ...IMAGE_OVERLAY,
  id: 42,
  serverId: 'gdrive',
  serverTitle: 'Google Drive',
  summary: 'Upload the Q3 report PDF to the board folder',
}

const meta = { title: 'Modules/MCP/Change card', component: McpChangeCard, args: { change: IMAGE_OVERLAY } } satisfies Meta<typeof McpChangeCard>
export default meta
type Story = StoryObj<typeof meta>

export const PublishesImages: Story = {}

export const UploadsAFile: Story = { args: { change: FILE_OVERLAY } }
