import type { Meta, StoryObj } from '@storybook/react-vite'
import { userEvent, within } from 'storybook/test'
import { undoAll } from '@/lib/pendingAction'
import { closeShareDialog, openShareDialog } from '@/lib/shareDialog'
import { ShareDialogHost } from './ShareDialog'

const meta = {
  render: () => <ShareDialogHost />,
  args: { chatId: 'chat-ves-dark-mode' },
  beforeEach: ({ args }) => {
    openShareDialog(args.chatId)
    return () => {
      undoAll()
      closeShareDialog()
    }
  },
} satisfies Meta<{ chatId: string }>
export default meta
type Story = StoryObj<typeof meta>

// The dialog renders in a portal outside the story's canvas; below 640px it is a bottom sheet.
const body = (canvasElement: HTMLElement) => within(canvasElement.ownerDocument.body)

const openSessionPage: Story['play'] = async ({ canvasElement }) =>
  userEvent.click(await body(canvasElement).findByRole('button', { name: /^(Shared|Private) session/ }))

export const OwnerPrivate: Story = {}
export const SharedWithEditors: Story = { args: { chatId: 'chat-ves-budget-cap' } }
// holdShareWrites keeps every share write in flight, so the story shows the pending state without changing the shared mock.
function holdShareWrites() {
  const realFetch = window.fetch
  window.fetch = (input, init) =>
    init?.method && init.method !== 'GET' && /\/shares/.test(String(input)) ? new Promise<Response>(() => {}) : realFetch(input, init)
  return () => {
    undoAll()
    window.fetch = realFetch
  }
}

const inviteFirstEditor: Story['play'] = async ({ canvasElement }) => {
  const page = body(canvasElement)
  await userEvent.click(await page.findByRole('button', { name: 'Role for people you invite' }))
  await userEvent.click(await page.findByRole('menuitem', { name: /^Can edit/ }))
  await userEvent.type(page.getByRole('combobox', { name: 'Add people' }), 'mona{Enter}')
  await page.findByText(/shares this session for good/)
}

export const FirstEditorPending: Story = { beforeEach: holdShareWrites, play: inviteFirstEditor }
export const FirstEditorReviewLimits: Story = {
  beforeEach: holdShareWrites,
  play: async (ctx) => {
    await inviteFirstEditor(ctx)
    await userEvent.click(await body(ctx.canvasElement).findByRole('button', { name: /Review limits/ }))
    await body(ctx.canvasElement).findByRole('button', { name: 'Undo' })
  },
}
export const SessionPageShared: Story = { args: { chatId: 'chat-ves-budget-cap' }, play: openSessionPage }
export const SessionPagePrivate: Story = { play: openSessionPage }
export const StillSharedNobodyLeft: Story = { args: { chatId: 'chat-ves-trace-review' } }
export const OrgOn: Story = { args: { chatId: 'chat-ves-search-rewrite' } }
export const PostedPerson: Story = { args: { chatId: 'chat-ves-oauth-refresh' } }
export const EditorsThroughOtherChats: Story = { args: { chatId: 'chat-lounge-quickq' }, play: openSessionPage }
export const HostOwner: Story = { args: { chatId: 'chat-flaky-clock' } }
export const InheritedFromParent: Story = {
  args: { chatId: 'chat-review-quota-412' },
  play: async ({ canvasElement }) => {
    await body(canvasElement).findByText(/^Access is managed on/)
  },
}
export const LongNames: Story = { args: { chatId: 'chat-ves-otel-cleanup' } }
export const RecipientViewer: Story = { args: { chatId: 'chat-ves-settlement-audit' } }
export const RecipientEditor: Story = { args: { chatId: 'chat-ves-flaky-tests' } }
