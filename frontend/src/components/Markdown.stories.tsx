import type { Meta, StoryObj } from '@storybook/react-vite'
import { clickTrigger } from '@/test/play'
import { Markdown } from './Markdown'

const text = 'The new icon:\n\n![app icon](/icon-512.png)\n\nAnd the touch icon:\n\n![touch icon](/apple-touch-icon.png)'

const meta = { component: Markdown, args: { children: text } } satisfies Meta<typeof Markdown>
export default meta
type Story = StoryObj<typeof meta>
export const Images: Story = {}
export const ImageExpanded: Story = { play: (ctx) => clickTrigger(ctx, 'Expand image: app icon') }
