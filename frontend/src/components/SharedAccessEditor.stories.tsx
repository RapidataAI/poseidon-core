import type { Meta, StoryObj } from '@storybook/react-vite'
import type { SharedPolicyResponse } from '@/api/types'
import { SharedAccessEditor } from './SharedAccessEditor'

const policy: SharedPolicyResponse = {
  ceiling: {
    'org-repo-pr': true,
    'write-runs': true,
    splits: true,
    message: true,
    'personal-repo-pr': true,
    'dump-public': true,
    'other-sessions': false,
    'personal-memory': true,
    'personal-secrets': false,
    'personal-packs': true,
    'mcp:gmail': true,
    'mcp:calendar-with-a-rather-long-server-identifier': false,
    'module:crm.write': true,
  },
  defaults: { 'org-repo-pr': true, 'write-runs': true, splits: true },
  userOverrides: { splits: false, 'personal-memory': true },
  overrides: { message: true, 'write-runs': false },
  effective: { 'org-repo-pr': true, message: true, 'personal-memory': true },
  mcpServers: [
    { id: 'gmail', title: 'Gmail' },
    { id: 'calendar-with-a-rather-long-server-identifier', title: 'Google Calendar for the whole organization' },
  ],
  moduleCapabilities: [
    { key: 'module:crm.write', module: 'crm', title: 'Update customer records', description: 'Create and edit CRM people, companies and notes.' },
  ],
}

const userPolicy: SharedPolicyResponse = { ...policy, userOverrides: undefined, overrides: { 'personal-memory': true }, shared: undefined }

const meta = {
  component: SharedAccessEditor,
  args: { onPatch: () => {}, data: userPolicy },
} satisfies Meta<typeof SharedAccessEditor>
export default meta

type Story = StoryObj<typeof meta>
export const SettingsTable: Story = {}
