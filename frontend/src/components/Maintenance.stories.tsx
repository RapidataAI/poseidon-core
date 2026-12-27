import type { Meta, StoryObj } from '@storybook/react-vite'
import type { Maintenance } from '@/api/types'
import { MaintenanceBanner, MaintenancePage } from './Maintenance'

const on: Maintenance = {
  on: true,
  message: '',
  changedBy: 'riley@example.com',
  changedAt: '2026-11-02T18:00:00Z',
  notice: 'Poseidon is down for scheduled maintenance. Expected back by Mon 2 Nov 19:00 UTC.',
  admin: true,
}

const meta = { component: MaintenanceBanner, args: { state: on } } satisfies Meta<typeof MaintenanceBanner>
export default meta
export const Banner: StoryObj<typeof meta> = {}
export const Page: StoryObj<typeof meta> = { render: (args) => <MaintenancePage state={{ ...args.state, admin: false }} /> }
