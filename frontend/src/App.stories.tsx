import type { Meta, StoryObj } from '@storybook/react-vite'
import App from './App'

// Every core page inside the real shell, against the mock gateway.
const meta = { title: 'Pages', component: App } satisfies Meta<typeof App>
export default meta
type Story = StoryObj<typeof meta>

const page = (route: string): Story => ({ parameters: { route } })

export const Chat = page('/chat/chat-ves-budget-cap')
export const NewChat = page('/new')
export const Inbox = page('/inbox')
export const Runs = page('/runs')
export const SettingsLook = page('/settings/look')
export const SettingsChats = page('/settings/chats')
export const SettingsKeyboard = page('/settings/keyboard')
export const SettingsProfile = page('/settings/profile')
export const SettingsApiKeys = page('/settings/api-keys')
export const SettingsLayer = page('/settings/org')
export const SettingsDefaultProfile = page('/settings/sessions')
export const SettingsLayerAsProfile = page('/settings/org?profile=example-triage')
export const SettingsMcpServers = page('/settings/mcp-servers')
export const SettingsMembers = page('/settings/members')
export const SettingsModule = page('/settings/modules/model-watch')
