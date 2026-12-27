import type { Meta, StoryObj } from '@storybook/react-vite'
import { useVariant } from '@/lib/variants'
import { VariantSwitcher } from './VariantSwitcher'

function Page() {
  useVariant('nav', [
    { id: 'a', label: 'A · Sidebar' },
    { id: 'b', label: 'B · Inbox + Directory' },
    { id: 'c', label: 'C · Trimmed tabs' },
  ])
  useVariant('card', ['a', 'b'])
  return <VariantSwitcher />
}

const meta = { component: Page } satisfies Meta<typeof Page>
export default meta
export const TwoFlags: StoryObj<typeof meta> = {}
