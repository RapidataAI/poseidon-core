import type { Meta, StoryObj } from '@storybook/react-vite'
import { CodeZoomBadge } from './CodeZoom'

const meta = { component: CodeZoomBadge, args: { zoom: 120, onReset: () => {} } } satisfies Meta<typeof CodeZoomBadge>
export default meta
export const Zoomed: StoryObj<typeof meta> = {}
export const AtDefault: StoryObj<typeof meta> = { args: { zoom: 100 } }
