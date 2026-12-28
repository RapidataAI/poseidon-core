import type { ComponentType, DragEvent, ReactNode } from 'react'
import type { LucideIcon } from 'lucide-react'
import type { QueryClient, QueryKey } from '@tanstack/react-query'
import type { Chat, InboxItem, Login, MessageAction, Session, SidebarServerSection, User } from '@/api/types'
export type { SidebarServerSection } from '@/api/types'
import type { ChatHostGone } from '@/lib/chat'
import type { RowAction } from '@/components/chat/chatRowActions'
import type { Keymap } from '@/lib/keymap'
import type { Availability, ChatAgent, ModelGroup } from '@/lib/providers'
import type { NavBadge } from '@/lib/navBadges'
import type { NavGroup, NavGroupId, NavTab } from '@/lib/navTabs'
import type { Theme } from '@/lib/theme'
import type { Wording } from '@/lib/wording'
import type { SlashCommand } from '@/lib/slashCommands'

// The dashboard half of a feature module (docs/design/modules.md). Core reads only
// this manifest; the gateway's runtime config says which modules are switched on.

export interface ModuleRoute {
  // Relative to the shell, as in App.tsx: 'notes/:noteId'.
  path: string
  element: ReactNode
}

export interface RailEntryProps {
  compact: boolean
  children: ReactNode
}

// A module's top-bar destination. Its id is a localStorage key: never rename one.
export interface ModuleNavTab extends NavTab {
  order?: number
  // A core or navGroups group id, or a new one (appended last using groupLabel/groupIcon).
  group: NavGroupId
  groupLabel?: string
  groupIcon?: LucideIcon
  // The tab's count. A hook: useNavBadges calls it on every render, so keep it unconditional.
  badge?: () => NavBadge
  // What the tab adds to its group's badge, which counts only what waits on the viewer. A hook too.
  groupBadge?: () => NavBadge
  // Wraps a solo rail entry so the module can attach a hover card, callout or attention cue.
  RailEntry?: ComponentType<RailEntryProps>
}

// One Inbox section: the bucket the Go module registers through h.Inbox().
export interface InboxContribution {
  // InboxItem.kind and counts.<kind>; equals the Go bucket's Kind.
  kind: string
  // buckets.<key>; equals the Go bucket's Key. The section shows only while the response has the key.
  key: string
  // Equals the Go bucket's Order; sections render in it (core's sit at 10 and 50–80).
  order: number
  label: string
  // A theme token for the section's accent, 'var(--status-waiting)'.
  colorVar: string
  // One or two sentences under the heading, for a section whose rows do not explain themselves.
  blurb?: string
  // The line under the section while its bucket is empty.
  empty: string
  // A row's React key and its "seen" identity (lib/inboxSeen); defaults to the vessel name.
  itemKey?: (item: InboxItem, index: number) => string
  // Where a row links in the app; defaults to its vessel's chat. Undefined: the row is no link.
  href?: (item: InboxItem) => string | undefined
  // Wraps every row of the section, so it can offer a button beside it (approve in place).
  RowAction?: ComponentType<InboxRowActionProps>
}

export interface InboxRowAction {
  // The Inbox runs it after the undo window (docs/design/undo.md); return the request so the row stays
  // hidden until it lands.
  onClick: () => unknown
  pending: boolean
  title: string
  // Defaults to 'Clear'.
  label?: string
}

// A RowAction renders children(action) for its row, or children() for no button; it may call
// its own hooks. viewingSelf is false on someone else's inbox, where nothing may be acted on.
// A secondary action sits left of the main one.
export interface InboxRowActionProps {
  item: InboxItem
  viewingSelf: boolean
  children: (action?: InboxRowAction, secondary?: InboxRowAction) => ReactNode
}

// What core does with one session overlay field (the Go overlay's wire key on GET /api/sessions).
// The module declares the field on Session by declaration merging in its types.ts.
export interface SessionOverlay<V> {
  // True when the value means a human must act (lib/sessions needsYou); called only when set.
  needsYou?: (value: V, session: Session) => boolean
  // Rendered in the chat transcript's pending area, before the question and plan cards.
  // chatId is the chat's id, sessionKey its pane ('' for the vessel's own chat): show only what belongs to it.
  ChatCard?: ComponentType<{ value: V; session: Session; chatId: string; sessionKey: string }>
}

export type SessionOverlays = { [K in keyof Session]?: SessionOverlay<NonNullable<Session[K]>> }

// A block in Settings (/settings/<section>).
export interface SettingsBlock {
  // A section core lists (SETTINGS_SLOTS in pages/settingsSections) or a new one, which then takes
  // its rail entry from sectionLabel, sectionIcon and sectionGroup (a rail heading) and goes last.
  section: string
  // Its slot in that section's SETTINGS_SLOTS entry, or last; unique across Settings.
  id: string
  title: string
  blurb: string
  Panel: ComponentType
  // A hook (called on every render of Settings, so keep it unconditional): false hides the block.
  useVisible?: () => boolean
  // An option of one layout (its id): it renders under the layout picker while that layout is drawn.
  layout?: string
  sectionLabel?: string
  sectionIcon?: LucideIcon
  sectionGroup?: string
}

// Renders a link in chat markdown as something richer than an anchor (a live PR badge).
export interface MarkdownLink {
  // Whether this renderer takes the external href; the first contributor's match wins.
  match: (href: string) => boolean
  Link: ComponentType<{ href: string; label: string }>
}

// What a conversation slot is drawn for; sessionKey is '' for a chat that owns its vessel.
export interface ChatSlotProps {
  chat: Chat
  session?: Session
  sessionKey: string
  // Why the chat's host can no longer take turns; unset while it can.
  gone?: ChatHostGone
  // The decomposition subtasks under this chat, at any depth, as the reader's chat list holds them.
  subtasks?: Chat[]
}

// A view on a conversation's stage between Chat and Terminal, e.g. a Changes diff view.
export interface StageTab {
  // The ?view= value links carry: never rename one.
  id: string
  label: string
  Icon: ComponentType<{ size?: number; className?: string }>
  // Whether this chat has anything to show; a link to a tab that doesn't show opens Chat.
  shows?: (props: ChatSlotProps) => boolean
  // shows as a hook, for a tab whose answer takes a read; core calls it instead of shows.
  useShows?: (props: ChatSlotProps) => boolean
  // After the label, e.g. a count.
  Badge?: ComponentType<ChatSlotProps>
  Body: ComponentType<ChatSlotProps>
  // Body may also show beside the transcript while Chat is the view.
  beside?: boolean
  // True when this tab owns the chat's pull-request view, hiding Tide's fallback list.
  handlesPullRequests?: boolean
  // Called as the reader points at or focuses the tab, to start the reads Body will make.
  prefetch?: (props: ChatSlotProps, qc: QueryClient) => void
}

// What a merge box draws a module's part for: one pull request and where it is in its life.
export interface MergeBoxProps {
  repo: string
  number: number
  state: 'open' | 'merged' | 'closed'
}

// A tool in both composers' toolbars that writes into the unsent draft (dictation, say).
export interface DraftToolProps {
  draft: string
  setDraft: (next: string) => void
  disabled?: boolean
}

export interface ComposerAccessoryProps extends ChatSlotProps {
  // A turn is running.
  running: boolean
  onPick: (text: string) => void
}

// A dashboard layout: everything under the router, the frame and the page in it. Core's Tide renders
// until a module layout claims `default` or the reader picks one (docs/design/themes-and-layouts.md).
export interface Layout {
  // The stored choice: never rename one.
  id: string
  label: string
  description: string
  // Renders <Outlet /> where the current page goes, or its own element for a path it takes over.
  Component: ComponentType
  // Shown to a reader who never picked a layout; the first enabled one wins over core's Tide.
  default?: boolean
}

// An agent's mark at size px, in its own tint.
export type AgentGlyph = ComponentType<{ size: number; className?: string }>

// What the dashboard offers on a harness's sessions beyond sending turns; fork and rewind come from
// the session payload's caps.
export interface HarnessCaps {
  // It parses a leading /command: the composer's menu offers these, then the session's skills.
  slashCommands?: SlashCommand[]
}

// An agent binary a vessel's pane runs (spec.harness): a row on the model picker's rail.
export interface HarnessEntry {
  // spec.harness, and a localStorage key (model.<id>, favorites): never rename one.
  id: string
  label: string
  // Rail position, lowest first.
  order: number
  // What a launch on it runs with nothing pinned; '' only with launchDefault set.
  defaultModel: string
  // The model its pod runs for an empty pin, which the dashboard names in its place.
  launchDefault?: string
  // The agent's colour: a CSS value, usually a theme hue ('var(--agent-green)').
  tint: string
  Glyph: AgentGlyph
  caps?: HarnessCaps
}

// A model backend: a tab in the picker under each harness that reaches it.
export interface ProviderEntry {
  // The tab's id; a create call sends vesselProvider, not this.
  id: string
  // Who bills it, as tabs and subtitles name it ('OpenAI').
  label: string
  // Its family in a harness's rail subtitle ('GPT').
  family: string
  // Tab position, lowest first.
  order: number
  // spec.provider for its models.
  vesselProvider: string
  // Whether a model id is one of its; the first provider by order that owns an id wins, and an id none owns has no provider.
  owns: (model: string) => boolean
  // The harnesses that reach it, each with the tab's quiet suffix ('via proxy').
  harnesses: { harness: string; tag: string }[]
  // Its models are a fetched catalog: the pane leads with search.
  catalog?: boolean
  // Loads that catalog. A hook the picker calls on every render; enabled is whether it is needed.
  useCatalog?: (enabled: boolean) => unknown
  // Its model groups under a harness, given what useCatalog returned (undefined while loading).
  groups: (harness: string, catalog: unknown) => ModelGroup[]
  // A compact label for one of its ids, where a picker row has nothing better.
  shortLabel?: (id: string) => string
  // Tokens one of its ids holds in context; without it the composer shows no context meter.
  contextWindow?: (id: string) => number | undefined
  Glyph: AgentGlyph
}

// Whether this account can start a harness or reach a provider, by id; an id left out is available.
export interface AgentAvailability {
  harnesses?: Record<string, Availability>
  providers?: Record<string, Availability>
}

// What a module adds to what a vessel runs on.
export interface AgentContribution {
  harnesses?: HarnessEntry[]
  providers?: ProviderEntry[]
  // A hook every picker calls on every render, so keep it unconditional.
  useAvailability?: () => AgentAvailability
}

// A slot in Settings → Credentials, which the credential dialog renders too.
export interface CredentialSlotEntry {
  // What the dialog highlights.
  id: string
  // Position among slots: agent slots from 0, account slots typically from 100.
  order: number
  Slot: ComponentType<{ highlight: boolean }>
  // 428 error codes this slot fixes: a composer opens the dialog on it rather than show the message.
  errors?: string[]
  // 'account' connects a service on a tab of its own (its id is the tab's ?tab=, so permanent) labelled
  // tabLabel; an agent slot (the default) sits on Agents.
  kind?: 'agent' | 'account'
  tabLabel?: string
  // A hook the panel calls on every render: whether the slot's tab shows the needs-attention dot.
  useAttention?: () => boolean
  // The query parameter its OAuth callback returns to /settings with (?<param>=connected|failed).
  callbackParam?: string
}

// What a host fact is drawn for: a chat and the session of the vessel it runs on.
export interface HostFactProps {
  chat: Chat
  session: Session
  vessel: string
}

// A labelled line about a chat's host, in the context drawer's Host section and a layout's details.
export interface HostFact {
  id: string
  label: string
  // Whether the line shows; a plain function, called on every render.
  shows: (props: HostFactProps) => boolean
  Value: ComponentType<HostFactProps>
}

// What a module's login switch is drawn for: one row of a session's logins, the row itself as its trigger.
export interface LoginSwitchProps {
  chat: Chat
  session: Session
  vessel: string
  login: Login
  children: ReactNode
}

// A row's drop handlers, for a section that takes a dragged chat between its rows.
export interface SidebarRowDrop {
  // Draws the insertion gap above the row.
  insertBefore: boolean
  onDragOver: (e: DragEvent) => void
  onDrop: (e: DragEvent) => void
}

// A section of the server's sidebar (GET /api/sidebar) a module draws, named by the rules' render clause.
export interface SidebarRendererProps {
  section: SidebarServerSection
  // The section's rows as the list shows them: patched, held while the pointer is over the list,
  // and filtered by the list's query. Top-level chats only; renderRow draws their nested chats.
  chats: Chat[]
  // Every chat the renderer lays out (its fact holds), however the section pages or narrows: a write
  // that rebuilds the whole layout starts from this. 'unavailable' when the module's read failed: then
  // write nothing, since a layout rebuilt from partial data drops what it left out.
  layout: Chat[] | 'unavailable'
  // One chat with its nested children, as core's sections draw it.
  renderRow: (chat: Chat, drop?: SidebarRowDrop) => ReactNode
  // The section's fold: core owns it (useSidebarFold under the section's id).
  open: boolean
  toggle: () => void
  // The id of the chat row being dragged, and how to end that drag after a drop.
  dragId: string | null
  endDrag: () => void
  query: string
  // Loads the next page; undefined when the section has no more.
  showMore?: () => void
}

// A chat source a module owns (chats.source): how core names and marks that source's chats.
export interface ChatSource {
  source: string
  // In the conversation header's eyebrow.
  label: string
  // The compact chat list's mark for an idle row from it.
  Icon?: LucideIcon
  // The composer's placeholder while the dashboard cannot send into the chat.
  readOnlyPlaceholder?: string
}

export interface PaletteAction {
  id: string
  label: string
  Icon: ComponentType<{ size?: number }>
  // A key command (lib/keymap) the action runs.
  command: string
  hidden?: boolean
}

// A button on the chat list's selection bar; run gets every selected chat.
export interface BulkChatAction {
  id: string
  label: string
  Icon: ComponentType<{ size?: number }>
  run: (chats: Chat[]) => void
}

// Everything a module may put into core's slots besides routes, tabs and icons.
export interface ModuleContributions {
  inbox?: InboxContribution[]
  // Resolves where an inbox item opens (e.g. opening a draft_pr on a PR module's stage tab).
  resolveInboxHref?: (item: InboxItem) => { href?: string; external: boolean } | undefined
  sessionOverlays?: SessionOverlays
  settings?: SettingsBlock[]
  // Mounted once beside whichever layout renders: full-viewport decorations, a modal.
  ShellOverlay?: ComponentType
  // Inside the rail's brand link, after the trident; desktop only.
  BrandBadge?: ComponentType
  // Atop the layout's chat column (Tide's), or after its brand; desktop only.
  AfterBrand?: ComponentType
  // A conversation's parts: beside a layout's header crumb, after the transcript, in the context drawer.
  ChatHeaderItem?: ComponentType<ChatSlotProps>
  ChatCard?: ComponentType<ChatSlotProps>
  ChatDrawerSection?: ComponentType<ChatSlotProps>
  // After the attach button of the new-chat and conversation composers; DraftTool before ComposerTool.
  DraftTool?: ComponentType<DraftToolProps>
  // In a conversation composer's toolbar, after its attach button and draft tools.
  ComposerTool?: ComponentType<ChatSlotProps>
  // Over the conversation, first in it: an effect such as an animation on a failed vessel.
  ChatOverlay?: ComponentType<ChatSlotProps>
  // Lines of core's wording (lib/wording PLAIN) the module rewords.
  wording?: Wording
  // Command palette actions; a hidden one shows only for a query of 3+ letters found in its label.
  paletteActions?: PaletteAction[]
  // Chat sources it owns, by chats.source.
  chatSources?: ChatSource[]
  // The action it offers a chat whose host is gone (props.gone), e.g. 'Restore chat', which core's
  // notices name instead of a new chat; core calls it on every render, so keep it unconditional.
  useGoneChatAction?: (props: ChatSlotProps) => string | undefined
  // The agent a gone chat ran on, which its header and composer name; same hook rules as useGoneChatAction.
  useGoneChatAgent?: (props: ChatSlotProps) => ChatAgent | undefined
  // Views beside the conversation, switched from its header.
  stageTabs?: StageTab[]
  // Above the conversation's composer; onPick sends text as the person's next message.
  ComposerAccessory?: ComponentType<ComposerAccessoryProps>
  // Inside a pull request's merge box: above its merge button while open, under its checks after.
  mergeBox?: ComponentType<MergeBoxProps>
  // Runs once before the first paint (main.tsx), only while the module is enabled.
  boot?: () => void
  // Attributes every browser span carries once the viewer is known; keys a trace store already reads.
  spanAttributes?: (user: User) => Record<string, string>
  // Queries that list features (product items); featuresChanged(qc) refreshes them.
  featureQueries?: QueryKey[]
  // Chat markdown links it renders itself; any other link stays a plain anchor.
  markdownLinks?: MarkdownLink[]
  // Agent binaries and model backends a vessel can run on.
  agents?: AgentContribution
  // Credential slots in Settings and the credential dialog.
  credentials?: CredentialSlotEntry[]
  // Lines about a chat's host vessel.
  hostFacts?: HostFact[]
  // Wraps one of its rows in a session's Logins in a popover that switches the session to another login.
  loginSwitch?: ComponentType<LoginSwitchProps>
  // Scripts the dashboard's service worker imports (a push handler), as `?url&no-inline` imports:
  // it refuses any URL outside the build's /assets/.
  serviceWorkerScripts?: string[]
  // Settings › Look offers them after core's; each is a [data-theme] block in the module's CSS.
  themes?: Theme[]
  // Settings › Look offers them beside core's Tide and Minimal.
  layouts?: Layout[]
  // Keys for core's commands or the module's own (lib/keymap); keymapConflicts must stay empty.
  keymaps?: Keymap[]
  // Renderers for the sidebar's sections, by the name a rules section's render clause gives.
  sidebarRenderers?: Record<string, ComponentType<SidebarRendererProps>>
  // A hook the chat list calls on every render: how it shows a chat before the server confirms a change.
  // Must return a stable callback whose identity changes only when its output changes.
  useChatPatch?: () => (chat: Chat) => Chat
  // A hook the chat list calls on every render: what each row offers after Mark as done.
  useChatRowActions?: () => (chat: Chat, opts: { top: boolean; now: number }) => RowAction[]
  // A hook the chat list calls on every render: buttons on its bar for the selected chats.
  useBulkChatActions?: () => BulkChatAction[]
  // A later time the chat moved for the reader than its last message (a snooze's wake), for sort and age.
  chatTouched?: (chat: Chat, now: number) => string | undefined
  // A time ahead the row counts down to instead of showing its age, and its tooltip.
  chatCountdown?: (chat: Chat, now: number) => { at: string; title: string } | undefined
  // Custom renderers for write-run capabilities in CapabilityChips and RunApprovalCard.
  capabilityRenderers?: CapabilityRenderer[]
}

export interface CapabilityCatalogMeta {
  name: string
  summary?: string
  neverDoes?: string
  apiHost?: string
  scopes?: string[]
}

export interface CapabilityChipsRenderProps {
  capabilities: string[]
  compact?: boolean
  capMeta?: (name: string) => CapabilityCatalogMeta | undefined
}

// One structured grant hashed into a run's approval, as the run approval card holds it.
export interface CapabilityAccessGrant {
  readonly kind: string
  readonly spec: unknown
  readonly meta?: unknown
}

export interface CapabilityGrantRenderProps {
  capabilities: string[]
  authorEmail?: string
  capMeta?: (name: string) => CapabilityCatalogMeta | undefined
  // runId does not prove a fetched artifact is the one approved: bind its digest into
  // a grant's spec (hashed into sha256), and check the digest before showing it.
  runId: number
  sha256: string
  accessGrants: readonly CapabilityAccessGrant[]
}

export interface CapabilityRenderer {
  id: string
  match: (capability: string) => boolean
  Chips: ComponentType<CapabilityChipsRenderProps>
  Grant?: ComponentType<CapabilityGrantRenderProps>
}

// What fills core's slots: an enabled module.
export interface Contributor extends ModuleContributions {
  id: string
}

export interface PoseidonModule extends Contributor {
  // Equals the Go manifest's ID.
  id: string
  title: string
  routes: ModuleRoute[]
  accountLabels?: Record<string, string>
  navTabs?: ModuleNavTab[]
  // Rail groups of its own, after core's, that any module's tabs join by id.
  navGroups?: Omit<NavGroup, 'tabs'>[]
  // Chat action-note icons by kind prefix ('note' for 'note.edit').
  actionIcons?: Record<string, LucideIcon>
  // Chat action notes by full kind ('mcp.applied'): an outcome's look, and what the note expands to.
  actionNotes?: Record<string, ActionNoteKind>
}

// How the chat renders one action-note kind; the look outlives the module being switched off.
export interface ActionNoteKind {
  icon: LucideIcon
  // The icon's text color class ('text-status-done'), and its tooltip.
  tint: string
  title: string
  // Opened in place behind "Show <noun>" while the module is enabled; the note's action.ref names the record.
  detail?: { noun: string; Component: ComponentType<{ action: MessageAction }> }
}

export function defineModule(module: PoseidonModule): PoseidonModule {
  return module
}
