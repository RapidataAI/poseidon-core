import type { Meta, StoryObj } from '@storybook/react-vite'
import { actLater, holdActions, undoAll } from '@/lib/pendingAction'
import { notify } from '@/lib/notice'
import { UndoToast } from './UndoToast'

function seed(labels: string[]) {
  return () => {
    for (const l of labels) actLater('story', [], l, () => {})
    const story = Symbol('story')
    holdActions(story, true)
    return () => {
      holdActions(story, false)
      undoAll()
    }
  }
}

const meta = { component: UndoToast } satisfies Meta<typeof UndoToast>
export default meta
export const One: StoryObj<typeof meta> = { beforeEach: seed(['Deleted “Quarantine the flaky billing tests in the settlement service”']) }
export const Several: StoryObj<typeof meta> = {
  beforeEach: seed(['Ignored Mara Weiss', 'Ignored Vera Zelenko', 'Deleted “Rewrite search to use the new index”', 'Ignored 4 trails']),
}
export const WithLink: StoryObj<typeof meta> = {
  beforeEach: () => notify({ label: 'Promoted “A PR with conflicts runs no CI, so rebase first”', link: { href: '/chat/story', label: 'Open chat' } }),
}
export const Failed: StoryObj<typeof meta> = {
  beforeEach: () => notify({ label: 'Promoted “A PR with conflicts runs no CI, so rebase first”', error: 'could not start your session: no Claude credentials' }),
}
