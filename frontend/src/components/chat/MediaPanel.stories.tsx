import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect, fn, userEvent, within } from 'storybook/test'
import type { ChatMediaItem } from '@/lib/chatMedia'
import { MediaPanel } from './MediaPanel'

const swatch = (fill: string) =>
  `data:image/svg+xml,${encodeURIComponent(`<svg xmlns="http://www.w3.org/2000/svg" width="320" height="200"><rect width="320" height="200" fill="${fill}"/></svg>`)}`
const at = (hours: number) => new Date(Date.now() - hours * 3_600_000).toISOString()

const images: ChatMediaItem[] = ['#4f7cff', '#ff8a4c', '#36b37e', '#a259ff', '#f2c94c', '#eb5757', '#2d9cdb', '#9b51e0'].map((fill, i) => ({
  key: `img-${i}`,
  url: swatch(fill),
  kind: 'image',
  name: `frame-${i + 1}.png`,
  where: 'reports/frames',
  preview: true,
  seq: 40 - i,
  at: at(i),
}))
const items: ChatMediaItem[] = [
  ...images.slice(0, 2),
  { key: 'v1', url: '#', kind: 'video', name: 'clip.mp4', where: 'cdn.example.org', preview: false, seq: 39, at: at(1) },
  ...images.slice(2),
  { key: 'p1', url: '#', kind: 'page', name: 'report.html', where: 'reports', preview: true, seq: 39, at: at(1) },
  { key: 'p2', url: '#', kind: 'page', name: 'preview', where: 'app.ves-1xk2.poseidon.example', preview: true, seq: 30, at: at(5) },
  { key: 'f1', url: '#', kind: 'file', name: 'results.csv', where: 'reports/data', preview: true, seq: 38, at: at(2) },
  { key: 'f2', url: '#', kind: 'file', name: 'prompts.jsonl', where: 'reports/prompts', preview: true, seq: 20, at: at(26) },
  { key: 'f3', url: '#', kind: 'file', name: 'clips.zip', where: 'reports', preview: true, seq: 12, at: at(50) },
  { key: 'f4', url: '#', kind: 'file', name: 'paper-draft.pdf', where: '', preview: true, seq: 3, at: at(80) },
  { key: 'f5', url: '#', kind: 'file', name: 'run.log', where: 'reports/logs', preview: true, seq: 2, at: at(90) },
]

// What a chat shared, docked where the details panel sits.
const meta = {
  title: 'Chat/MediaPanel',
  component: MediaPanel,
  args: { items, onShowInChat: fn(), onClose: fn() },
  render: (args) => (
    <div className="flex h-[720px] w-full max-w-full bg-surface-app">
      <div className="min-w-0 flex-1 p-6 type-body text-text-muted">Transcript</div>
      <MediaPanel {...args} />
    </div>
  ),
} satisfies Meta<typeof MediaPanel>
export default meta
type Story = StoryObj<typeof meta>

export const All: Story = {}

export const SeeAllFiles: Story = {
  play: async ({ canvasElement }) => {
    const c = within(canvasElement)
    await userEvent.click(c.getByRole('button', { name: 'See all 5' }))
    await expect(c.getByRole('tab', { name: /Files/ })).toHaveAttribute('aria-selected', 'true')
    await expect(c.getByText('run.log')).toBeVisible()
  },
}

export const Empty: Story = { args: { items: [] } }
