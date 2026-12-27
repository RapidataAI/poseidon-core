import type { Meta, StoryObj } from '@storybook/react-vite'
import { userEvent, within } from 'storybook/test'
import { NavTabsSettings } from './NavTabsSettings'

const meta = { component: NavTabsSettings } satisfies Meta<typeof NavTabsSettings>
export default meta
export const Default: StoryObj<typeof meta> = {}
export const PlacePickerOpen: StoryObj<typeof meta> = {
  play: async ({ canvasElement }) => {
    await userEvent.click(await within(canvasElement).findByRole('combobox', { name: 'Where For you sits' }))
  },
}
