import type { Meta, StoryObj } from '@storybook/react-vite'
import { LoginRow } from './LoginRow'

const soon = (h: number) => new Date(Date.now() + h * 3600e3).toISOString()
const rows = [
  { label: 'Max plan', mode: 'oauth', usage: [{ label: '5h', usedPercent: 71, resetsAt: soon(2.3) }, { label: 'Week', usedPercent: 32, resetsAt: soon(84) }] },
  { label: 'Team API key', mode: 'api-key' },
  { label: 'Pro plan', mode: 'oauth', usage: [{ label: '5h', usedPercent: 4, resetsAt: soon(4) }, { label: 'Week', usedPercent: 93, resetsAt: soon(24) }] },
]

function List({ count }: { count: number }) {
  return (
    <div className="w-[520px] space-y-1.5">
      {rows.slice(0, count).map((r, i) => (
        <LoginRow key={r.label} {...r} isDefault={i === 0} onMakeDefault={() => {}} onRemove={() => {}} onRename={() => {}} observedAt={r.usage && soon(-0.05)} />
      ))}
    </div>
  )
}

const meta = { component: List } satisfies Meta<typeof List>
export default meta

export const OneLogin: StoryObj<typeof meta> = { args: { count: 1 } }
export const ThreeLogins: StoryObj<typeof meta> = { args: { count: 3 } }
