import { memo, useCallback, useEffect, useMemo, useState, type ReactNode } from 'react'
import type { NavBadge } from '@/lib/navBadges'
import type { NavTabId } from '@/lib/navTabs'
import type { AccountAgents, ChatAgent } from '@/lib/providers'
import {
  availabilityRecordEqual,
  IsolatedAccountAgentsContext,
  IsolatedChatListHooksContext,
  IsolatedNavBadgesContext,
  type ChatPatchFn,
  type ChatRowActionsFn,
  type IsolatedChatListHooks,
  type IsolatedNavBadges,
} from './hookContexts'
import { enabledModules } from './registry'
import { SlotBoundary } from './SlotBoundary'
import type {
  AgentAvailability,
  BulkChatAction,
  ChatSlotProps,
  Contributor,
  CredentialSlotEntry,
  ModuleNavTab,
  ProviderEntry,
  SettingsBlock,
  StageTab,
} from './types'

function badgeEqual(a?: NavBadge, b?: NavBadge): boolean {
  if (!a && !b) return true
  if (!a || !b) return false
  return a.count === b.count && a.highlight === b.highlight && a.calm === b.calm
}

const NavTabBadgeAdapter = memo(function NavTabBadgeAdapter({
  tab,
  onTab,
  onGroup,
}: {
  tab: ModuleNavTab
  onTab: (id: NavTabId, b: NavBadge | undefined) => void
  onGroup: (id: NavTabId, b: NavBadge | undefined) => void
}) {
  const b = tab.badge ? tab.badge() : undefined
  const g = tab.groupBadge ? tab.groupBadge() : undefined
  const hasB = !!b
  const bCount = b?.count
  const bHighlight = b?.highlight
  const bCalm = b?.calm
  const hasG = !!g
  const gCount = g?.count
  const gHighlight = g?.highlight
  const gCalm = g?.calm
  useEffect(() => {
    onTab(tab.id, hasB ? { count: bCount, highlight: bHighlight, calm: bCalm } : undefined)
  }, [tab.id, hasB, bCount, bHighlight, bCalm, onTab])
  useEffect(() => {
    onGroup(tab.id, hasG ? { count: gCount, highlight: gHighlight, calm: gCalm } : undefined)
  }, [tab.id, hasG, gCount, gHighlight, gCalm, onGroup])
  useEffect(
    () => () => {
      onTab(tab.id, undefined)
      onGroup(tab.id, undefined)
    },
    [tab.id, onTab, onGroup],
  )
  return null
})

const ChatListContributorAdapter = memo(function ChatListContributorAdapter({
  contributor,
  onUpdate,
}: {
  contributor: Contributor
  onUpdate: (id: string, patch?: ChatPatchFn, rowActions?: ChatRowActionsFn, bulk?: BulkChatAction[]) => void
}) {
  const patch = contributor.useChatPatch ? contributor.useChatPatch() : undefined
  const rowActions = contributor.useChatRowActions ? contributor.useChatRowActions() : undefined
  const bulk = contributor.useBulkChatActions ? contributor.useBulkChatActions() : undefined
  useEffect(() => {
    onUpdate(contributor.id, patch, rowActions, bulk)
  }, [contributor.id, patch, rowActions, bulk, onUpdate])
  useEffect(() => () => onUpdate(contributor.id, undefined, undefined, undefined), [contributor.id, onUpdate])
  return null
})

const AgentAvailabilityAdapter = memo(function AgentAvailabilityAdapter({
  id,
  useAvailability,
  onUpdate,
}: {
  id: string
  useAvailability: () => AgentAvailability
  onUpdate: (id: string, avail: AgentAvailability | undefined) => void
}) {
  const avail = useAvailability()
  useEffect(() => {
    onUpdate(id, avail)
  }, [id, avail, onUpdate])
  useEffect(() => () => onUpdate(id, undefined), [id, onUpdate])
  return null
})

// ModuleHooksProvider runs module-contributed React hooks inside per-module SlotBoundaries and
// exposes their outputs via context so a throwing module hook never unmounts the dashboard shell.
export function ModuleHooksProvider({ children }: { children: ReactNode }) {
  const modules = useMemo(() => enabledModules(), [])
  const [tabBadges, setTabBadges] = useState<Partial<Record<NavTabId, NavBadge>>>({})
  const [groupBadges, setGroupBadges] = useState<Partial<Record<NavTabId, NavBadge>>>({})
  const [patches, setPatches] = useState<Record<string, ChatPatchFn | undefined>>({})
  const [rowActions, setRowActions] = useState<Record<string, ChatRowActionsFn | undefined>>({})
  const [bulkActions, setBulkActions] = useState<Record<string, BulkChatAction[] | undefined>>({})
  const [avails, setAvails] = useState<Record<string, AgentAvailability | undefined>>({})

  const onTabBadge = useCallback((id: NavTabId, b: NavBadge | undefined) => {
    setTabBadges((prev) => {
      if (badgeEqual(prev[id], b)) return prev
      const next = { ...prev }
      if (b) next[id] = b
      else delete next[id]
      return next
    })
  }, [])
  const onGroupBadge = useCallback((id: NavTabId, b: NavBadge | undefined) => {
    setGroupBadges((prev) => {
      if (badgeEqual(prev[id], b)) return prev
      const next = { ...prev }
      if (b) next[id] = b
      else delete next[id]
      return next
    })
  }, [])
  const onChatList = useCallback((id: string, p?: ChatPatchFn, r?: ChatRowActionsFn, b?: BulkChatAction[]) => {
    setPatches((prev) => (prev[id] === p ? prev : { ...prev, [id]: p }))
    setRowActions((prev) => (prev[id] === r ? prev : { ...prev, [id]: r }))
    setBulkActions((prev) => (prev[id] === b ? prev : { ...prev, [id]: b }))
  }, [])
  const onAvail = useCallback((id: string, a: AgentAvailability | undefined) => {
    setAvails((prev) => {
      const cur = prev[id]
      if (!cur && !a) return prev
      if (cur && a && availabilityRecordEqual(cur.harnesses, a.harnesses) && availabilityRecordEqual(cur.providers, a.providers)) {
        return prev
      }
      const next = { ...prev }
      if (a) next[id] = a
      else delete next[id]
      return next
    })
  }, [])

  const navVal = useMemo<IsolatedNavBadges>(() => ({ tabs: tabBadges, waiting: groupBadges }), [tabBadges, groupBadges])
  const chatVal = useMemo<IsolatedChatListHooks>(() => ({ patches, rowActions, bulkActions }), [patches, rowActions, bulkActions])
  const agentVal = useMemo<AccountAgents>(() => {
    const out: AccountAgents = { harnesses: {}, providers: {} }
    for (const m of modules) {
      const a = avails[m.id]
      if (!a) continue
      Object.assign(out.harnesses, a.harnesses)
      Object.assign(out.providers, a.providers)
    }
    return out
  }, [modules, avails])

  return (
    <>
      {modules.flatMap((m) =>
        (m.navTabs ?? [])
          .filter((t) => t.badge || t.groupBadge)
          .map((t) => (
            <SlotBoundary key={`badge:${m.id}:${t.id}`} moduleId={m.id} slot="navBadge">
              <NavTabBadgeAdapter tab={t} onTab={onTabBadge} onGroup={onGroupBadge} />
            </SlotBoundary>
          )),
      )}
      {modules
        .filter((m) => m.useChatPatch || m.useChatRowActions || m.useBulkChatActions)
        .map((m) => (
          <SlotBoundary key={`chatlist:${m.id}`} moduleId={m.id} slot="chatListHooks">
            <ChatListContributorAdapter contributor={m} onUpdate={onChatList} />
          </SlotBoundary>
        ))}
      {modules
        .filter((m) => m.agents?.useAvailability)
        .map((m) => (
          <SlotBoundary key={`avail:${m.id}`} moduleId={m.id} slot="agentAvailability">
            <AgentAvailabilityAdapter id={m.id} useAvailability={m.agents!.useAvailability!} onUpdate={onAvail} />
          </SlotBoundary>
        ))}
      <IsolatedNavBadgesContext.Provider value={navVal}>
        <IsolatedChatListHooksContext.Provider value={chatVal}>
          <IsolatedAccountAgentsContext.Provider value={agentVal}>
            {children}
          </IsolatedAccountAgentsContext.Provider>
        </IsolatedChatListHooksContext.Provider>
      </IsolatedNavBadgesContext.Provider>
    </>
  )
}

const ChatSlotHookAdapter = memo(function ChatSlotHookAdapter({
  contributor,
  props,
  onAction,
  onAgent,
}: {
  contributor: Contributor
  props: ChatSlotProps
  onAction?: (id: string, action: string | undefined) => void
  onAgent?: (id: string, agent: ChatAgent | undefined) => void
}) {
  const action = contributor.useGoneChatAction ? contributor.useGoneChatAction(props) : undefined
  const agent = contributor.useGoneChatAgent ? contributor.useGoneChatAgent(props) : undefined
  useEffect(() => {
    onAction?.(contributor.id, action)
  }, [contributor.id, action, onAction])
  useEffect(() => {
    onAgent?.(contributor.id, agent)
  }, [contributor.id, agent, onAgent])
  useEffect(
    () => () => {
      onAction?.(contributor.id, undefined)
      onAgent?.(contributor.id, undefined)
    },
    [contributor.id, onAction, onAgent],
  )
  return null
})

const StageTabShowsAdapter = memo(function StageTabShowsAdapter({
  tab,
  props,
  onShows,
}: {
  tab: StageTab
  props: ChatSlotProps
  onShows: (tabId: string, shows: boolean) => void
}) {
  const shows = tab.useShows!(props)
  useEffect(() => {
    onShows(tab.id, shows)
  }, [tab.id, shows, onShows])
  useEffect(() => () => onShows(tab.id, false), [tab.id, onShows])
  return null
})

// ChatSlotHooksBridge isolates per-chat module hooks (useGoneChatAction / useGoneChatAgent,
// stage tabs' useShows) in per-module SlotBoundaries so a throwing one cannot unmount the conversation.
export const ChatSlotHooksBridge = memo(function ChatSlotHooksBridge({
  props,
  onAction,
  onAgent,
  onTabShows,
}: {
  props: ChatSlotProps
  onAction?: (id: string, action: string | undefined) => void
  onAgent?: (id: string, agent: ChatAgent | undefined) => void
  onTabShows?: (tabId: string, shows: boolean) => void
}) {
  const modules = useMemo(() => enabledModules(), [])
  const resetKey = props.chat.id
  return (
    <>
      {modules
        .filter((m) => (onAction && m.useGoneChatAction) || (onAgent && m.useGoneChatAgent))
        .map((m) => (
          <SlotBoundary key={m.id} moduleId={m.id} slot="chatHooks" resetKey={resetKey}>
            <ChatSlotHookAdapter contributor={m} props={props} onAction={onAction} onAgent={onAgent} />
          </SlotBoundary>
        ))}
      {onTabShows &&
        modules.flatMap((m) =>
          (m.stageTabs ?? [])
            .filter((t) => t.useShows)
            .map((t) => (
              <SlotBoundary key={`tab:${t.id}`} moduleId={m.id} slot="stageTabs.useShows" resetKey={resetKey}>
                <StageTabShowsAdapter tab={t} props={props} onShows={onTabShows} />
              </SlotBoundary>
            )),
        )}
    </>
  )
})

const CredentialAttentionAdapter = memo(function CredentialAttentionAdapter({
  slot,
  onAttention,
}: {
  slot: CredentialSlotEntry
  onAttention: (id: string, attention: boolean) => void
}) {
  const attention = slot.useAttention ? slot.useAttention() : false
  useEffect(() => {
    onAttention(slot.id, attention)
  }, [slot.id, attention, onAttention])
  useEffect(() => () => onAttention(slot.id, false), [slot.id, onAttention])
  return null
})

// CredentialAttentionBridge isolates per-slot useAttention hooks inside SlotBoundaries.
export const CredentialAttentionBridge = memo(function CredentialAttentionBridge({
  slots,
  onAttention,
}: {
  slots: CredentialSlotEntry[]
  onAttention: (id: string, attention: boolean) => void
}) {
  return (
    <>
      {slots
        .filter((s) => s.useAttention)
        .map((s) => (
          <SlotBoundary key={s.id} moduleId={s.id} slot="credentialAttention" resetKey={s.id}>
            <CredentialAttentionAdapter slot={s} onAttention={onAttention} />
          </SlotBoundary>
        ))}
    </>
  )
})

const ProviderCatalogAdapter = memo(function ProviderCatalogAdapter({
  provider,
  enabled,
  onCatalog,
}: {
  provider: ProviderEntry
  enabled: boolean
  onCatalog: (id: string, catalog: unknown) => void
}) {
  const catalog = provider.useCatalog ? provider.useCatalog(enabled) : undefined
  useEffect(() => {
    onCatalog(provider.id, catalog)
  }, [provider.id, catalog, onCatalog])
  useEffect(() => () => onCatalog(provider.id, undefined), [provider.id, onCatalog])
  return null
})

// ProviderCatalogBridge isolates per-provider useCatalog hooks inside SlotBoundaries.
export const ProviderCatalogBridge = memo(function ProviderCatalogBridge({
  providers,
  open,
  canSwitch,
  lockedProvider,
  onCatalog,
}: {
  providers: ProviderEntry[]
  open: boolean
  canSwitch: boolean
  lockedProvider: string
  onCatalog: (id: string, catalog: unknown) => void
}) {
  return (
    <>
      {providers
        .filter((p) => p.useCatalog)
        .map((p) => (
          <SlotBoundary key={p.id} moduleId={p.id} slot="providerCatalog" resetKey={p.id}>
            <ProviderCatalogAdapter
              provider={p}
              enabled={open && (canSwitch || lockedProvider === p.id)}
              onCatalog={onCatalog}
            />
          </SlotBoundary>
        ))}
    </>
  )
})

const SettingsBlockVisibilityAdapter = memo(function SettingsBlockVisibilityAdapter({
  block,
  onVisible,
}: {
  block: SettingsBlock
  onVisible: (id: string, visible: boolean) => void
}) {
  const visible = block.useVisible ? block.useVisible() : true
  useEffect(() => {
    onVisible(block.id, visible)
  }, [block.id, visible, onVisible])
  useEffect(() => () => onVisible(block.id, false), [block.id, onVisible])
  return null
})

// SettingsVisibilityBridge isolates each settings block's useVisible hook inside its own SlotBoundary.
export const SettingsVisibilityBridge = memo(function SettingsVisibilityBridge({
  blocks,
  onVisible,
}: {
  blocks: SettingsBlock[]
  onVisible: (id: string, visible: boolean) => void
}) {
  return (
    <>
      {blocks
        .filter((b) => b.useVisible)
        .map((b) => (
          <SlotBoundary key={b.id} moduleId={b.id} slot="settingsVisibility" resetKey={b.id}>
            <SettingsBlockVisibilityAdapter block={b} onVisible={onVisible} />
          </SlotBoundary>
        ))}
    </>
  )
})
