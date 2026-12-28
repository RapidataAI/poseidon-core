import { useContext, useMemo, type ComponentType } from 'react'
import type { QueryClient } from '@tanstack/react-query'
import type { Chat, InboxItem, Session, User } from '@/api/types'
import { qk } from '@/api/hooks'
import { IsolatedChatListHooksContext } from './hookContexts'
import { disabledModules, enabledModules } from './registry'
import type { Keymap } from '@/lib/keymap'
import type { Theme } from '@/lib/theme'
import type { Wording } from '@/lib/wording'
import type {
  AgentContribution,
  CapabilityRenderer,
  ChatSlotProps,
  ChatSource,
  ComposerAccessoryProps,
  DraftToolProps,
  MergeBoxProps,
  Contributor,
  CredentialSlotEntry,
  HostFact,
  LoginSwitchProps,
  InboxContribution,
  Layout,
  MarkdownLink,
  PaletteAction,
  PoseidonModule,
  RailEntryProps,
  SessionOverlay,
  SettingsBlock,
  BulkChatAction,
  SidebarRendererProps,
  StageTab,
} from './types'
import type { NavTabId } from '@/lib/navTabs'
import type { RowAction } from '@/components/chat/chatRowActions'

// Readers of the slots (docs/design/modules.md, "Dashboard extension points"), over each
// enabled module; built on first use, never at import.

let active: Contributor[] | undefined

export function contributors(): Contributor[] {
  return (active ??= enabledModules())
}

// moduleEnabled is true for a module switched on here.
export function moduleEnabled(id: string, from: Contributor[] = contributors()): boolean {
  return from.some((c) => c.id === id)
}

// The enabled set is fixed for the page load, so this is a plain read; it is a hook so a
// later live toggle needs no caller to change.
export function useModuleEnabled(id: string): boolean {
  return moduleEnabled(id)
}

export function inboxContributions(from: Contributor[] = contributors()): InboxContribution[] {
  return from.flatMap((c) => c.inbox ?? [])
}

// safeCall runs a plain module callback and returns fallback on throw so one buggy
// contributor cannot crash core render, sort, or predicate paths.
export function safeCall<T>(moduleId: string, point: string, fn: () => T, fallback: T): T {
  try {
    return fn()
  } catch (err) {
    console.error(`[poseidon] module "${moduleId}" ${point} failed`, err)
    return fallback
  }
}

export type SessionOverlayEntry = [keyof Session, SessionOverlay<unknown>, string?]

// Memoized per contributor list: needsYou reads it for every session on every render.
const overlays = new WeakMap<Contributor[], SessionOverlayEntry[]>()

export function sessionOverlays(from: Contributor[] = contributors()): SessionOverlayEntry[] {
  let entries = overlays.get(from)
  if (!entries) {
    entries = from.flatMap((c) =>
      Object.entries(c.sessionOverlays ?? {}).map(([k, v]) => [k as keyof Session, v as SessionOverlay<unknown>, c.id] as SessionOverlayEntry),
    )
    overlays.set(from, entries)
  }
  return entries
}

export function settingsContributions(from: Contributor[] = contributors()): SettingsBlock[] {
  return from.flatMap((c) => c.settings ?? [])
}

export function themeContributions(from: Contributor[] = contributors()): Theme[] {
  return from.flatMap((c) => c.themes ?? [])
}

export function layoutContributions(from: Contributor[] = contributors()): Layout[] {
  return from.flatMap((c) => c.layouts ?? [])
}

export function keymapContributions(from: Contributor[] = contributors()): Keymap[] {
  return from.flatMap((c) => c.keymaps ?? [])
}

export function wordingContributions(from: Contributor[] = contributors()): Wording[] {
  return from.flatMap((c) => (c.wording ? [c.wording] : []))
}

export function paletteContributions(from: Contributor[] = contributors()): PaletteAction[] {
  return from.flatMap((c) => c.paletteActions ?? [])
}

export type ShellSlot = 'ShellOverlay' | 'BrandBadge' | 'AfterBrand'
export type ChatSlot = 'ChatHeaderItem' | 'ChatCard' | 'ChatDrawerSection' | 'ComposerTool' | 'ChatOverlay'

// railEntrySlot returns at most one wrapper a module registered for a solo rail destination.
export function railEntrySlot(tabId: NavTabId, from: PoseidonModule[] = enabledModules()): { id: string; Component: ComponentType<RailEntryProps> }[] {
  for (const m of from) {
    const Component = m.navTabs?.find((t) => t.id === tabId)?.RailEntry
    if (Component) return [{ id: m.id, Component }]
  }
  return []
}

// The components filling one shell slot, keyed by their contributor's id.
export function shellSlot(slot: ShellSlot, from: Contributor[] = contributors()): { id: string; Component: ComponentType }[] {
  return from.flatMap((c) => {
    const Component = c[slot]
    return Component ? [{ id: c.id, Component }] : []
  })
}

// The components filling one conversation slot, keyed by their contributor's id.
export function chatSlot(slot: ChatSlot, from: Contributor[] = contributors()): { id: string; Component: ComponentType<ChatSlotProps> }[] {
  return from.flatMap((c) => {
    const Component = c[slot]
    return Component ? [{ id: c.id, Component }] : []
  })
}

// chatSource is the contributor's entry for a chats.source, if a module owns it.
export function chatSource(source: string, from: Contributor[] = contributors()): ChatSource | undefined {
  for (const c of from) {
    const entry = c.chatSources?.find((s) => s.source === source)
    if (entry) return entry
  }
  return undefined
}

export function stageTabContributions(from: Contributor[] = contributors()): StageTab[] {
  return from.flatMap((c) => c.stageTabs ?? [])
}

// True when an enabled module owns the chat's pull-request view.
export function hasPullRequestStageTab(from: Contributor[] = contributors()): boolean {
  return stageTabContributions(from).some((t) => t.handlesPullRequests)
}

// First contributor's override for where an inbox item opens, if any.
export function resolveModuleInboxHref(
  item: InboxItem,
  from: Contributor[] = contributors(),
): { href?: string; external: boolean } | undefined {
  for (const c of from) {
    const res = c.resolveInboxHref?.(item)
    if (res) return res
  }
  return undefined
}

// The components above a conversation's composer, keyed by their contributor's id.
export function composerSlot(from: Contributor[] = contributors()): { id: string; Component: ComponentType<ComposerAccessoryProps> }[] {
  return from.flatMap((c) => (c.ComposerAccessory ? [{ id: c.id, Component: c.ComposerAccessory }] : []))
}

// The draft tools in both composers' toolbars, keyed by their contributor's id.
export function draftToolSlot(from: Contributor[] = contributors()): { id: string; Component: ComponentType<DraftToolProps> }[] {
  return from.flatMap((c) => (c.DraftTool ? [{ id: c.id, Component: c.DraftTool }] : []))
}

// The components filling a pull request's merge box, keyed by their contributor's id.
export function mergeBoxSlot(from: Contributor[] = contributors()): { id: string; Component: ComponentType<MergeBoxProps> }[] {
  return from.flatMap((c) => (c.mergeBox ? [{ id: c.id, Component: c.mergeBox }] : []))
}

// Same-origin scripts the dashboard's service worker imports (a push handler), in contributor order.
export function serviceWorkerScripts(from: Contributor[] = contributors()): string[] {
  return from.flatMap((c) => c.serviceWorkerScripts ?? [])
}

// bootContributors runs each contributor's boot hook; main.tsx calls it once, before first paint.
export function bootContributors(from: Contributor[] = contributors()) {
  for (const c of from) {
    try {
      c.boot?.()
    } catch (err) {
      console.error(`[poseidon] module "${c.id}" boot failed`, err)
    }
  }
}

// viewerSpanAttributes merges what each contributor stamps on spans for user, in contributor order.
export function viewerSpanAttributes(user: User, from: Contributor[] = contributors()): Record<string, string> {
  return Object.assign({}, ...from.map((c) => (c.spanAttributes ? safeCall(c.id, 'spanAttributes', () => c.spanAttributes!(user), {}) : {})))
}

// featuresChanged refreshes everything that lists features after one was created, moved or
// started: core's session list and each contributor's declared featureQueries.
export function featuresChanged(qc: QueryClient, from: Contributor[] = contributors()) {
  void qc.invalidateQueries({ queryKey: qk.sessions })
  for (const queryKey of from.flatMap((c) => c.featureQueries ?? [])) void qc.invalidateQueries({ queryKey })
}

// markdownLink is the contributed renderer that takes href, if any.
export function markdownLink(href: string, from: Contributor[] = contributors()): MarkdownLink | undefined {
  for (const c of from) {
    const link = c.markdownLinks?.find((l) => safeCall(c.id, 'markdownLinks.match', () => l.match(href), false))
    if (link) return link
  }
  return undefined
}

// agentContributions are what enabled modules add to the model picker (lib/agentCatalog).
export function agentContributions(from: Contributor[] = contributors()): AgentContribution[] {
  return from.flatMap((c) => (c.agents ? [c.agents] : []))
}

// switchedOffAgents are what compiled-in modules switched off here would add, so a pick they own
// reads as unavailable rather than as one of core's.
export function switchedOffAgents(): AgentContribution[] {
  return agentContributions(disabledModules())
}

export function credentialContributions(from: Contributor[] = contributors()): CredentialSlotEntry[] {
  return from.flatMap((c) => c.credentials ?? [])
}

// The lines about a chat's host, keyed by their contributor's id.
export function hostFactSlot(from: Contributor[] = contributors()): { id: string; fact: HostFact }[] {
  return from.flatMap((c) => (c.hostFacts ?? []).map((fact) => ({ id: c.id, fact })))
}

// Each module's login switch, by module id.
export function loginSwitchSlot(from: Contributor[] = contributors()): Map<string, ComponentType<LoginSwitchProps>> {
  return new Map(from.flatMap((c) => (c.loginSwitch ? [[c.id, c.loginSwitch] as const] : [])))
}

// sidebarRenderer is the first contributor's renderer named name, with its contributor's id.
export function sidebarRenderer(name: string, from: Contributor[] = contributors()): { id: string; Renderer: ComponentType<SidebarRendererProps> } | undefined {
  for (const c of from) {
    const r = c.sidebarRenderers?.[name]
    if (r) return { id: c.id, Renderer: r }
  }
  return undefined
}

type ChatPatchFn = (chat: Chat) => Chat

const identityChat: ChatPatchFn = (chat) => chat
const guardedChatPatches = new WeakMap<ChatPatchFn, ChatPatchFn>()
const composedChatPatches = new WeakMap<ChatPatchFn, WeakMap<ChatPatchFn, ChatPatchFn>>()

function guardChatPatch(moduleId: string, fn: ChatPatchFn): ChatPatchFn {
  let wrapped = guardedChatPatches.get(fn)
  if (!wrapped) {
    wrapped = (chat) => safeCall(moduleId, 'chatPatch', () => fn(chat), chat)
    guardedChatPatches.set(fn, wrapped)
  }
  return wrapped
}

function composeTwoChatPatches(a: ChatPatchFn, b: ChatPatchFn): ChatPatchFn {
  let inner = composedChatPatches.get(a)
  if (!inner) {
    inner = new WeakMap()
    composedChatPatches.set(a, inner)
  }
  let fn = inner.get(b)
  if (!fn) {
    fn = (chat) => b(a(chat))
    inner.set(b, fn)
  }
  return fn
}

// useChatPatch applies every contributor's pending changes to a chat, in contributor order.
export function useChatPatch(from?: Contributor[]): ChatPatchFn {
  const isolated = useContext(IsolatedChatListHooksContext)
  const list = from ?? contributors()
  const useIsolated = from === undefined && isolated !== null
  const each = useIsolated
    ? list.flatMap((c) => {
        const fn = isolated.patches[c.id]
        return fn ? [guardChatPatch(c.id, fn)] : []
      })
    : list.flatMap((c) => (c.useChatPatch ? [guardChatPatch(c.id, c.useChatPatch())] : []))
  if (each.length === 0) return identityChat
  return each.reduce(composeTwoChatPatches)
}

// useChatRowActions is every contributor's row actions for a chat, in contributor order.
export function useChatRowActions(from?: Contributor[]): (chat: Chat, opts: { top: boolean; now: number }) => RowAction[] {
  const isolated = useContext(IsolatedChatListHooksContext)
  const list = from ?? contributors()
  const useIsolated = from === undefined && isolated !== null
  const each = useIsolated
    ? list.flatMap((c) => {
        const fn = isolated.rowActions[c.id]
        return fn ? [{ id: c.id, fn }] : []
      })
    : list.flatMap((c) => (c.useChatRowActions ? [{ id: c.id, fn: c.useChatRowActions() }] : []))
  return useMemo(
    () => (chat: Chat, opts: { top: boolean; now: number }) =>
      each.flatMap(({ id, fn }) => safeCall(id, 'chatRowActions', () => fn(chat, opts), [])),
    [each],
  )
}

// useBulkChatActions is every contributor's selection-bar buttons, in contributor order.
export function useBulkChatActions(from?: Contributor[]): BulkChatAction[] {
  const isolated = useContext(IsolatedChatListHooksContext)
  const list = from ?? contributors()
  if (from === undefined && isolated !== null) {
    return list.flatMap((c) => isolated.bulkActions[c.id] ?? [])
  }
  return list.flatMap((c) => (c.useBulkChatActions ? c.useBulkChatActions() : []))
}

// chatTouched is when the chat last moved for the reader: its last message, or a contributor's later time.
export function chatTouched(chat: Chat, now = Date.now(), from: Contributor[] = contributors()): string {
  let touched = chat.lastActive || chat.createdAt
  for (const c of from) {
    const t = c.chatTouched ? safeCall(c.id, 'chatTouched', () => c.chatTouched!(chat, now), undefined) : undefined
    if (t && new Date(t).getTime() > new Date(touched).getTime()) touched = t
  }
  return touched
}

// chatCountdown is the first contributor's countdown for a chat's row.
export function chatCountdown(chat: Chat, now = Date.now(), from: Contributor[] = contributors()): { at: string; title: string } | undefined {
  for (const c of from) {
    const d = c.chatCountdown ? safeCall(c.id, 'chatCountdown', () => c.chatCountdown!(chat, now), undefined) : undefined
    if (d) return d
  }
  return undefined
}

export function capabilityRendererContributions(from: Contributor[] = contributors()): CapabilityRenderer[] {
  return from.flatMap((c) => c.capabilityRenderers ?? [])
}
