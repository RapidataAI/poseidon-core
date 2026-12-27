import { useMemo } from 'react'
import {
  Construction,
  Keyboard,
  KeyRound,
  MessageSquare,
  PanelLeft,
  Palette,
  Plug,
  Puzzle,
  Rows3,
  Share2,
  ShieldCheck,
  User,
  type LucideIcon,
} from 'lucide-react'
import { AccessPanel } from '@/components/AccessPanel'
import { ChatOpensOnSettings } from '@/components/ChatOpensOnSettings'
import { ChatWidthSettings } from '@/components/ChatWidthSettings'
import { CodeThemeSettings } from '@/components/CodeThemePicker'
import { CredentialsPanel } from '@/components/CredentialsPanel'
import { FontSettings } from '@/components/FontPicker'
import { CodeZoomSettings } from '@/components/CodeZoomSettings'
import { KeyboardSettings } from '@/components/KeyboardSettings'
import { LayoutPicker } from '@/components/LayoutPicker'
import { LayoutSettings } from '@/components/LayoutSettings'
import { MaintenancePanel } from '@/components/Maintenance'
import { LinkedAccountsPanel } from '@/components/LinkedAccountsPanel'
import { NavTabsSettings } from '@/components/NavTabsSettings'
import { ProfilePanel } from '@/components/ProfilePanel'
import { SESSIONS, SessionDefaultsPanel } from '@/components/SessionProfile'
import { RowActionsSettings } from '@/components/RowActionsSettings'
import { SidebarRulesSettings } from '@/components/SidebarRulesSettings'
import { UserSharedAccessPanel } from '@/components/SharedAccessEditor'
import { TerminalSceneSettings } from '@/components/TerminalScenePicker'
import { ThemeSettings } from '@/components/ThemePicker'
import { GlassSettings } from '@/layouts/tide/GlassSettings'
import { WallpaperSettings } from '@/layouts/tide/WallpaperSettings'
import { useLayoutParts } from '@/lib/layoutParts'
import { isLayerSlug } from '@/lib/layers'
import { contributors, settingsContributions } from '@/modules/slots'
import { useUser } from '@/api/hooks'
import type { SettingsBlock } from '@/modules/types'

export interface SettingsSection {
  slug: string
  label: string
  icon: LucideIcon
  blocks: SettingsBlock[]
  // The rail's heading above it; a module's own section has none and goes last.
  group?: string
  // A layer's page (isLayerSlug): its blocks render under the layer, and the rail lists the layer.
  layer?: boolean
}

// The rail in order (the first is the default; a slug is a URL the gateway may link to), and
// each section's block ids in page order: a contributed id fills only while it is switched on.
const SETTINGS_SLOTS: (Omit<SettingsSection, 'blocks'> & { blocks: string[] })[] = [
  { group: 'This device', slug: 'look', label: 'Look', icon: Palette, blocks: ['layouts', 'wallpaper', 'transparency', 'layout', 'theme', 'typography', 'code-size', 'code-theme', 'terminal', 'top-bar'] },
  { group: 'This device', slug: 'chats', label: 'Chats', icon: Rows3, blocks: ['opens-on', 'chat-width', 'row-actions'] },
  { group: 'This device', slug: 'keyboard', label: 'Keyboard', icon: Keyboard, blocks: ['keyboard'] },
  { group: 'Your account', slug: 'profile', label: 'Profile', icon: User, blocks: ['profile', 'linked-accounts'] },
  { group: 'Your account', slug: 'api-keys', label: 'API keys', icon: KeyRound, blocks: ['api-keys'] },
  { group: 'Your account', slug: 'mcp-servers', label: 'MCP servers', icon: Plug, blocks: ['mcp-servers'] },
  { group: 'Your account', slug: 'sharing', label: 'Sharing', icon: Share2, blocks: ['shared-access'] },
  { group: 'Your account', slug: 'sidebar', label: 'Sidebar', icon: PanelLeft, blocks: ['sidebar-rules'] },
  { group: 'What sessions get', slug: SESSIONS, label: 'Default', icon: MessageSquare, blocks: ['session-defaults'] },
  { group: 'Admin', slug: 'access', label: 'Access', icon: ShieldCheck, blocks: ['access'] },
  { group: 'Admin', slug: 'maintenance', label: 'Maintenance', icon: Construction, blocks: ['maintenance'] },
]

const CORE_BLOCKS: SettingsBlock[] = [
  {
    section: 'look',
    id: 'theme',
    title: 'Theme',
    blurb: 'Choose how Poseidon looks on this device.',
    Panel: ThemeSettings,
  },
  {
    section: 'look',
    id: 'typography',
    title: 'Typography',
    blurb:
      'Pick the interface and monospace faces. Both are bundled with the dashboard, so they load without reaching out to a font CDN.',
    Panel: FontSettings,
  },
  {
    section: 'look',
    id: 'code-size',
    title: 'Code size',
    blurb:
      'How large code is in chats and pull request diffs; the text around it keeps its size. Hold ⌘ or Ctrl and scroll over a chat or a diff to change it there, as in a code editor. Applies to this device only.',
    Panel: CodeZoomSettings,
  },
  {
    section: 'look',
    id: 'code-theme',
    title: 'Code theme',
    blurb: 'Colours for code in chats and diffs. A theme with a light and a dark side follows the app theme; applies to this device only.',
    Panel: CodeThemeSettings,
  },
  {
    section: 'look',
    id: 'terminal',
    title: 'Terminal',
    blurb:
      'Set the browser terminal into a scene: a wallpaper behind a see-through window, with colours to match. Applies to this device only.',
    Panel: TerminalSceneSettings,
    useVisible: () => !useLayoutParts().terminal,
  },
  {
    section: 'look',
    id: 'layouts',
    title: 'Dashboard layout',
    blurb:
      'Choose how the dashboard is arranged on this device. A module may add layouts; when this deployment lacks the one you chose, the default comes back.',
    Panel: LayoutPicker,
  },
  {
    section: 'look',
    id: 'layout',
    title: 'Frame',
    blurb:
      'Hide the parts around the page in any layout, and choose what fills the chat sidebar. Applies to this device only.',
    Panel: LayoutSettings,
  },
  {
    section: 'look',
    id: 'wallpaper',
    title: 'Wallpaper',
    blurb:
      "The picture behind Glass, and the terminal's colours with it: one of ours, or your own images in Night's colours. Applies to this device only.",
    Panel: WallpaperSettings,
    layout: 'glass',
  },
  {
    section: 'look',
    id: 'transparency',
    title: 'Transparency',
    blurb: 'How solid the panels are, how much they blur the wallpaper behind them, and how far the wallpaper is dimmed. Applies to this device only.',
    Panel: GlassSettings,
    layout: 'glass',
  },
  {
    section: 'chats',
    id: 'opens-on',
    title: 'Opening a chat',
    blurb: 'Whether a chat opens on its conversation or on its terminal. Applies to this device only.',
    Panel: ChatOpensOnSettings,
  },
  {
    section: 'chats',
    id: 'chat-width',
    title: 'Conversation width',
    blurb: 'How wide the conversation and the message box grow on a large screen. Applies to this device only.',
    Panel: ChatWidthSettings,
  },
  {
    section: 'sidebar',
    id: 'sidebar-rules',
    title: 'Your sidebar rules',
    blurb:
      'Rules that place your chats in the sidebar, applied after Poseidon\'s and your organization\'s: add sections, replace one by its id, drop or move one, or add a Needs-you trigger with let needs_you = needs_you or …. The preview shows your sidebar as these rules draw it.',
    Panel: SidebarRulesSettings,
  },
  {
    section: 'chats',
    id: 'row-actions',
    title: 'Chat row actions',
    blurb: "Where a chat row's buttons appear when you hover it. Applies to this device only.",
    Panel: RowActionsSettings,
  },
  {
    section: 'look',
    id: 'top-bar',
    title: 'Navigation',
    blurb:
      'Arrange the desktop navigation: which pages it offers, which group each sits in, or Top level for an entry of its own, and the order of the entries. A hidden page keeps its URL, and the phone tab bar is unaffected. Applies to this device only.',
    Panel: NavTabsSettings,
  },
  {
    section: 'keyboard',
    id: 'keyboard',
    title: 'Keyboard',
    blurb:
      'Every key, explained. Single keys work while you are not typing, the way they do in vim: the line under the message box says whether you are typing (INSERT) or not (NORMAL). Applies to this device only.',
    Panel: KeyboardSettings,
  },
  {
    section: 'profile',
    id: 'profile',
    title: 'Profile',
    blurb:
      'Upload a profile image to replace your generated initials across the sidebar and chats. Remove it any time to fall back to your initials.',
    Panel: ProfilePanel,
  },
  {
    section: 'profile',
    id: 'linked-accounts',
    title: 'Linked accounts',
    blurb:
      'The accounts Poseidon knows you by. A chat bot or webhook acts for you only from an account linked here; link one by connecting it, or get a code here and send `link <code>` from that account.',
    Panel: LinkedAccountsPanel,
  },
  {
    section: 'api-keys',
    id: 'api-keys',
    title: 'API keys',
    blurb:
      'Register your provider credentials so sessions run under your identity. Each key is stored per-user and is never shared with teammates.',
    Panel: CredentialsPanel,
  },
  {
    section: 'sharing',
    id: 'shared-access',
    title: 'Shared session defaults',
    blurb:
      'A session turns shared once you give someone edit access, and then runs with these limits. Organization shows what your administrator set; Yours is your default. To change one session, open its header › Share › Session access.',
    Panel: UserSharedAccessPanel,
  },
  {
    section: SESSIONS,
    id: 'session-defaults',
    title: 'Session defaults',
    blurb: 'How each new chat of yours answers, compacts and tells you it is done. A running session keeps what it started with.',
    Panel: SessionDefaultsPanel,
  },
  {
    section: 'access',
    id: 'access',
    title: 'Access',
    blurb: 'Who may do what: the roles, who holds them, and every permission they are made of.',
    Panel: AccessPanel,
  },
  {
    section: 'maintenance',
    id: 'maintenance',
    title: 'Maintenance',
    blurb:
      'Keep everyone but admins out while Poseidon moves. Admins keep working and see a banner, but what they change after it turns on may not survive the move.',
    Panel: MaintenancePanel,
  },
]

// buildSettings places core's blocks and the contributed ones into their sections. A section
// left without blocks is dropped; one only a module names goes last, or last in its sectionGroup.
export function buildSettings(contributed: SettingsBlock[]): SettingsSection[] {
  const blocks = [...CORE_BLOCKS, ...contributed]
  const slotted = SETTINGS_SLOTS.map(({ blocks: ids, ...section }) => {
    const own = blocks.filter((b) => b.section === section.slug)
    const placed = ids.flatMap((id) => own.filter((b) => b.id === id))
    return { ...section, blocks: [...placed, ...own.filter((b) => !ids.includes(b.id))] }
  })
  const extra = new Map<string, SettingsSection>()
  for (const b of blocks) {
    if (SETTINGS_SLOTS.some((s) => s.slug === b.section)) continue
    const section = extra.get(b.section) ?? {
      slug: b.section,
      label: b.sectionLabel ?? b.title,
      icon: b.sectionIcon ?? Puzzle,
      blocks: [],
      ...(b.sectionGroup && { group: b.sectionGroup }),
      ...(isLayerSlug(b.section) && { layer: true }),
    }
    section.blocks.push(b)
    extra.set(b.section, section)
  }
  return [...slotted, ...extra.values()].filter((s) => s.blocks.length > 0)
}

// Built on first use, never at import: the contributions come from the module registry.
let sections: SettingsSection[] | undefined

export function settingsSections(): SettingsSection[] {
  return (sections ??= buildSettings(settingsContributions()))
}

// usePermittedSettings is settingsSections without the blocks of modules the signed-in person may not open.
export function usePermittedSettings(): SettingsSection[] {
  const hidden = useUser().data?.hiddenModules
  return useMemo(
    () => (hidden?.length ? buildSettings(settingsContributions(contributors().filter((c) => !hidden.includes(c.id)))) : settingsSections()),
    [hidden],
  )
}
