import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { ChatStarter, DockedChat } from './DockedChat'

const starter = {
  intro: 'Say what to change. Poseidon sees what you have open; its edits arrive as suggestions you accept.',
  placeholder: 'e.g. Tighten the selected paragraph',
  inputLabel: 'Ask Poseidon about this page',
  credentialHint: 'Add your credential in Settings to chat with this page.',
  pending: false,
  error: null,
  onSend: fn(),
}

const meta = {
  component: DockedChat,
  args: { title: 'Chat with this page', onClose: fn(), start: <ChatStarter {...starter} /> },
  decorators: [(S) => <div className="flex h-[640px] w-[420px] max-w-full border-l border-border-hairline bg-surface-panel"><S /></div>],
} satisfies Meta<typeof DockedChat>
export default meta
type Story = StoryObj<typeof meta>

export const Start: Story = {}
export const Loading: Story = { args: { loading: true } }
export const WithSlots: Story = {
  args: {
    start: (
      <ChatStarter
        {...starter}
        scroll
        beforeComposer={<span className="self-start rounded-full bg-surface-inset px-2 py-0.5 type-meta text-text-muted">experiment exp-42</span>}
        composerTop={<div className="px-3 pt-2 type-meta text-text-muted">About <strong className="text-text-strong">media-ux</strong></div>}
      />
    ),
  },
}
