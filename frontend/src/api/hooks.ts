import { hashKey, keepPreviousData, useMutation, useQuery, useQueryClient, type QueryClient, type QueryKey } from '@tanstack/react-query'
import { useCallback, useEffect, useEffectEvent, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { ApiError, request, upload } from './client'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import { ls } from '@/lib/storage'
import { registerSidebarMove } from '@/lib/sidebarMoves'
import { anyWorking } from '@/lib/sessions'
import { optimistic, patch, type Patch } from '@/lib/optimistic'
import { SerialWrites } from '@/lib/serialWrites'
import { applySharedPolicyPatch } from '@/lib/sharedPolicy'
import type {
  AccessBinding,
  AccessPermission,
  AccessPerson,
  AccessRequestResponse,
  AccessRole,
  AgentProfileSpec,
  AgentProfilesResponse,
  MachineOption,
  ToolEvent,
  ToolEventDetail,
  ToolEventListResponse,
  AvatarOwnerListResponse,
  LinkedAccount,
  CreateSessionRequest,
  CreatedChatOnVessel,
  ChatTarget,
  CredentialKind,
  Credentials,
  SharedCredentialKind,
  SharedCredentials,
  Chat,
  ChatSearchResponse,
  ChatSearchResult,
  ForkChatResponse,
  InboxResponse,
  NavigationResponse,
  SessionSummary,
  SessionSummaryListResponse,
  SidebarResponse,
  SidebarRules,
  Message,
  MessageListResponse,
  ModuleSetting,
  ModuleSettings,
  Maintenance,
  MaintenanceInput,
  SecretEntry,
  SecretsResponse,
  SecretTarget,
  PackChanges,
  PackFile,
  PackRevision,
  PacksResponse,
  UserSettings,
  PromptImage,
  Session,
  Subtask,
  User,
  UserListResponse,
  UserSummary,
  ChatShares,
  ShareRole,
  SharedPolicyPatch,
  SharedPolicyResponse,
} from './types'

// Query keys — one namespace per resource so mutations can invalidate precisely.
export const qk = {
  user: ['user'] as const,
  users: ['users'] as const,
  sessions: ['sessions'] as const,
  navigation: ['navigation'] as const,
  // Under sessions, so every invalidation of the full feed refreshes the summaries too.
  sessionSummaries: ['sessions', 'summary'] as const,
  session: (name: string) => ['session', name] as const,
  chats: ['chats'] as const,
  // Under chats, so every invalidation of the chat list refreshes the sidebar too.
  sidebars: ['chats', 'sidebar'] as const,
  sidebar: (params: string) => ['chats', 'sidebar', params] as const,
  sidebarRules: ['sidebarRules'] as const,
  sidebarPreview: (src: string, tz: string) => ['sidebarPreview', src, tz] as const,
  chat: (routeId: string) => ['chat', routeId] as const,
  chatSearch: (query: string, team: boolean) => ['chatSearch', query, team] as const,
  chatShares: (routeId: string) => ['chatShares', routeId] as const,
  credentials: ['credentials'] as const,
  sharedCredentials: ['shared-credentials'] as const,
  machines: ['machines'] as const,
  avatars: ['avatars'] as const,
  accounts: ['accounts'] as const,
  messages: (chatId: string) => ['messages', chatId] as const,
  chatTools: (chatId: string) => ['chatTools', chatId] as const,
  chatToolDetail: (chatId: string, id: number) => ['chatToolDetail', chatId, id] as const,
  // Outside `messages` so tail invalidations never refetch full history.
  transcript: (chatId: string) => ['transcript', chatId] as const,
  access: (part: string, email = '') => ['access', part, email] as const,
  maintenance: ['maintenance'] as const,
  moduleSettings: ['module-settings'] as const,
  secrets: ['secrets'] as const,
  packs: ['packs'] as const,
  agentProfiles: ['agentProfiles'] as const,
  packFile: (pack: string, path: string) => ['packFile', pack, path] as const,
  packRevisions: (pack: string) => ['packRevisions', pack] as const,
  inbox: (owner: string) => ['inbox', owner] as const,
  userSharedPolicy: ['userSharedPolicy'] as const,
  sessionSharedPolicy: (vessel: string) => ['sessionSharedPolicy', vessel] as const,
}

// A working vessel means the fleet is active; poll faster then (2s) and slower when idle (5s).
const BUSY_MS = 2000
const IDLE_MS = 5000
// The chat list is the heaviest poll; the open chat streams its own state, so the sidebar may lag 2s more.
const CHAT_LIST_BUSY_MS = 4000

export function useUser() {
  return useQuery({
    queryKey: qk.user,
    queryFn: () => request<User>('/api/auth/user'),
    staleTime: 5 * 60 * 1000,
    retry: false,
  })
}

export function useUsers() {
  return useQuery({
    queryKey: qk.users,
    queryFn: () => request<UserListResponse>('/api/users'),
    staleTime: 5 * 60 * 1000,
    select: (data): UserSummary[] => data.items ?? [],
    retry: false,
  })
}

export function useSessionSummaries() {
  return useQuery({
    queryKey: qk.sessionSummaries,
    queryFn: () => request<SessionSummaryListResponse>('/api/sessions?view=summary'),
    refetchInterval: (query) => ((query.state.data?.items ?? []).some((s) => anyWorking(s)) ? BUSY_MS : IDLE_MS),
    select: (data): SessionSummary[] => data.items ?? [],
  })
}

function vesselGone(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404
}

// Fetches one vessel by name; stops polling on 404 unless spawning is still in flight.
export function useSession(name: string | undefined, opts?: { spawning?: boolean }) {
  return useQuery({
    queryKey: name ? qk.session(name) : qk.session('∅'),
    queryFn: () => request<Session>(`/api/sessions/${encodeURIComponent(name as string)}`),
    enabled: !!name,
    retry: false,
    refetchInterval: (query) => {
      if (vesselGone(query.state.error)) return opts?.spawning ? BUSY_MS : false
      const s = query.state.data
      return s && anyWorking(s) ? BUSY_MS : IDLE_MS
    },
  })
}

// useSpawnFailure is why the vessel a chat asked for was never created, from the last useSession read. It must not
// fetch: a refetch clears the 404 that shows the chat as gone.
export function useSpawnFailure(name: string | undefined): string | undefined {
  const error = useQueryClient().getQueryState(qk.session(name ?? '∅'))?.error
  return error instanceof ApiError && error.code === 'spawn_failed' ? error.message : undefined
}

// invalidateLive refetches vessel state wherever it is shown: the session feeds and the
// chat list, whose rows carry their own vessel's state.
export function invalidateLive(qc: QueryClient) {
  void qc.invalidateQueries({ queryKey: qk.sessions })
  void qc.invalidateQueries({ queryKey: qk.chats })
}

interface ApiMutationOptions<TData, TVars> {
  invalidate?: readonly QueryKey[] | ((data: TData | undefined, vars: TVars) => readonly QueryKey[])
  live?: boolean
  onSettled?: boolean
  onSuccess?: (qc: QueryClient, data: TData, vars: TVars) => void
}

function useApiMutation<TData, TVars = void>(
  mutationFn: (vars: TVars) => Promise<TData>,
  opts?: ApiMutationOptions<TData, TVars>,
) {
  const qc = useQueryClient()
  const flush = (data: TData | undefined, vars: TVars) => {
    if (opts?.live) invalidateLive(qc)
    const keys = typeof opts?.invalidate === 'function' ? opts.invalidate(data, vars) : opts?.invalidate
    if (keys) {
      for (const queryKey of keys) void qc.invalidateQueries({ queryKey })
    }
  }
  return useMutation({
    mutationFn,
    onSuccess:
      opts?.onSuccess || (!opts?.onSettled && (opts?.live || opts?.invalidate))
        ? (data, vars) => {
            opts?.onSuccess?.(qc, data, vars)
            if (!opts?.onSettled) flush(data, vars)
          }
        : undefined,
    onSettled: opts?.onSettled ? (data, _err, vars) => flush(data, vars) : undefined,
  })
}

function chatTargetBody(t: ChatTarget): ChatTarget {
  return t.chatId ? { chatId: t.chatId } : {}
}

function useSessionAction(action: string) {
  return useApiMutation(
    (v: { vessel: string } & ChatTarget) =>
      request<void>(`/api/sessions/${encodeURIComponent(v.vessel)}/${action}`, {
        method: 'POST',
        body: chatTargetBody(v),
      }),
    { live: true, invalidate: (_d, v) => [qk.session(v.vessel)] },
  )
}

// useChatRows is every chat the cached sidebars hold, once each (its home row over a copy): the chat
// list's rows for every surface. A chat no sidebar holds is read with useChat.
export function useChatRows(): Chat[] {
  const qc = useQueryClient()
  const subscribe = useCallback((fn: () => void) => qc.getQueryCache().subscribe(fn), [qc])
  const datas = useSyncExternalStore(subscribe, () => cachedSidebars(qc))
  return useMemo(() => {
    const byId = new Map<string, Chat>()
    for (const d of datas) {
      for (const s of d.sections) for (const g of s.groups) for (const c of g.chats) if (!byId.get(c.id) || byId.get(c.id)!.home) byId.set(c.id, c)
      for (const c of d.nested) if (!byId.has(c.id)) byId.set(c.id, c)
    }
    return [...byId.values()]
  }, [datas])
}

let lastSidebars: SidebarResponse[] = []

// cachedSidebars is every loaded sidebar response, the same array while none of them changed.
function cachedSidebars(qc: QueryClient): SidebarResponse[] {
  const next = qc
    .getQueriesData<SidebarResponse>({ queryKey: qk.sidebars })
    .flatMap(([, d]) => (d ? [d] : []))
  if (next.length !== lastSidebars.length || next.some((d, i) => d !== lastSidebars[i])) lastSidebars = next
  return lastSidebars
}

// sidebarRows maps a sidebar response's rows through fn: its sections, their layouts and the nested chats.
export function sidebarRows(cur: SidebarResponse, fn: (c: Chat) => Chat): SidebarResponse {
  return {
    ...cur,
    sections: cur.sections.map((s) => ({
      ...s,
      groups: s.groups.map((g) => ({ ...g, chats: g.chats.map(fn) })),
      layout: s.layout && { ...s.layout, chats: s.layout.chats.map(fn) },
    })),
    nested: cur.nested.map(fn),
  }
}

// dropSidebarRows leaves gone chats out of a sidebar response: its rows, its counts, the layouts and the nested chats.
export function dropSidebarRows(cur: SidebarResponse, gone: ReadonlySet<string>): SidebarResponse {
  if (!gone.size) return cur
  const keep = (c: Chat) => !gone.has(c.id)
  return {
    ...cur,
    sections: cur.sections.map((s) => {
      const groups = s.groups.map((g) => {
        const chats = g.chats.filter(keep)
        return { ...g, chats, total: g.total === undefined ? undefined : g.total - (g.chats.length - chats.length) }
      })
      const count = (gs: typeof groups) => gs.reduce((n, g) => n + g.chats.length, 0)
      return { ...s, groups, total: s.total - (count(s.groups as typeof groups) - count(groups)), layout: s.layout && { ...s.layout, chats: s.layout.chats.filter(keep) } }
    }),
    nested: cur.nested.filter(keep),
  }
}

// patchChatRows patches every cached chat row, in the chat list and in each sidebar: one optimistic
// write for every list that shows the chat.
export function patchChatRows(fn: (c: Chat) => Chat): Patch[] {
  return [
    patch<SidebarResponse>(qk.sidebars, (cur) => sidebarRows(cur, fn)),
  ]
}

export interface SidebarParams {
  tab: string
  // Rows held per section beyond its page (show more raised it).
  rows: Record<string, number>
  tz: string
  expand: string[]
  locate?: string
  // Sections folded by default the reader opened ("*" opens all: a search), and sections open by
  // default the reader closed. A closed section comes with its header and total, no rows.
  open: string[]
  shut: string[]
  // The same for a section's groups, as <section>:<key>: its first group is open by default, the rest closed.
  gopen: string[]
  gshut: string[]
}

export function sidebarSearch(p: SidebarParams): string {
  const q = new URLSearchParams()
  if (p.tab) q.set('tab', p.tab)
  const rows = Object.entries(p.rows).filter(([, n]) => n > 0)
  if (rows.length) q.set('rows', rows.map(([id, n]) => `${id}:${n}`).join(','))
  if (p.tz) q.set('tz', p.tz)
  if (p.expand.length) q.set('expand', p.expand.join(','))
  if (p.locate) q.set('locate', p.locate)
  if (p.open.length) q.set('open', p.open.join(','))
  if (p.shut.length) q.set('shut', p.shut.join(','))
  if (p.gopen.length) q.set('gopen', p.gopen.join(','))
  if (p.gshut.length) q.set('gshut', p.gshut.join(','))
  return q.toString()
}

// useSidebar is the reader's chats as their rules place them, polled like the chat list. A chat
// finished or reopened inside its undo window shows as such at once.
export function useSidebar(p: SidebarParams) {
  const done = usePendingIds(CHAT_DONE)
  const reopened = usePendingIds(CHAT_REOPEN)
  const select = useCallback(
    (data: SidebarResponse): SidebarResponse =>
      done.size || reopened.size
        ? sidebarRows(data, (c) =>
            done.has(c.id)
              ? { ...c, completed: true, state: 'done' as const }
              : reopened.has(c.id)
                ? { ...c, completed: false, state: c.state === 'done' ? ('open' as const) : c.state }
                : c,
          )
        : data,
    [done, reopened],
  )
  const search = sidebarSearch(p)
  const { data: user } = useUser()
  // The last sidebar this person saw paints at once on load; the first read then replaces it.
  const last = useMemo(() => (user ? readLastSidebar(user.id) : undefined), [user])
  return useQuery({
    queryKey: qk.sidebar(search),
    queryFn: async ({ signal }) => {
      const data = await request<SidebarResponse>(`/api/sidebar?${search}`, { signal })
      if (user && !signal.aborted) keepLastSidebar(user.id, data)
      return data
    },
    refetchInterval: (query) =>
      (query.state.data?.sections ?? []).some((s) => s.groups.some((g) => g.chats.some((c) => c.live && anyWorking(c.live)))) ? CHAT_LIST_BUSY_MS : IDLE_MS,
    placeholderData: (prev) => prev ?? last,
    select,
    retry: false,
  })
}

const LAST_SIDEBAR = 'sidebarLast'
// The cached sidebar is skipped above this many characters, so storage stays small.
const LAST_SIDEBAR_MAX = 1_500_000
let lastKeptAt = 0

// keepLastSidebar stores data as userID's last sidebar, at most once a minute.
function keepLastSidebar(userID: string, data: SidebarResponse) {
  if (Date.now() - lastKeptAt < 60_000) return
  lastKeptAt = Date.now()
  const raw = JSON.stringify({ userID, data })
  if (raw.length <= LAST_SIDEBAR_MAX) ls.set(LAST_SIDEBAR, raw)
  else ls.remove(LAST_SIDEBAR)
}

// readLastSidebar is userID's last stored sidebar; another person's is never shown.
function readLastSidebar(userID: string): SidebarResponse | undefined {
  try {
    const v = JSON.parse(ls.get(LAST_SIDEBAR) ?? 'null') as { userID?: string; data?: SidebarResponse } | null
    return v?.userID === userID && Array.isArray(v.data?.sections) ? v.data : undefined
  } catch {
    return undefined
  }
}

export function useSidebarRules() {
  return useQuery({ queryKey: qk.sidebarRules, queryFn: () => request<SidebarRules>('/api/sidebar/rules'), retry: false })
}

// useSidebarPreview checks src (already debounced) and places the reader's chats with it, saving nothing.
export function useSidebarPreview(src: string | undefined, tz: string) {
  return useQuery({
    queryKey: qk.sidebarPreview(src ?? '', tz),
    queryFn: () => request<SidebarRules>(`/api/sidebar/rules?dry=1&tz=${encodeURIComponent(tz)}`, { method: 'PUT', body: { src } }),
    enabled: src !== undefined,
    placeholderData: keepPreviousData,
    retry: false,
  })
}

export function useSaveSidebarRules() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (src: string) => request<SidebarRules>('/api/sidebar/rules', { method: 'PUT', body: { src } }),
    onSuccess: (data) => {
      qc.setQueryData(qk.sidebarRules, data)
      void qc.invalidateQueries({ queryKey: qk.chats })
    },
  })
}

// Caller must pass an already-debounced query; each fetch runs a server-side scan.
export function useChatSearch(query: string, team = false) {
  const q = query.trim()
  return useQuery({
    queryKey: qk.chatSearch(q, team),
    queryFn: () =>
      request<ChatSearchResponse>(
        `/api/chats/search?q=${encodeURIComponent(q)}${team ? '&scope=team' : ''}`,
      ),
    enabled: q.length >= 2,
    select: (data): ChatSearchResult[] => data.items ?? [],
    staleTime: 30_000,
    retry: false, // 404s when the gateway DB is disabled; the local filter still works
  })
}

export function useChat(routeId: string | undefined) {
  const done = usePendingIds(CHAT_DONE)
  const reopened = usePendingIds(CHAT_REOPEN)
  const select = useCallback(
    (c: Chat): Chat => (done.has(c.id) ? { ...c, completed: true } : reopened.has(c.id) ? { ...c, completed: false } : c),
    [done, reopened],
  )
  return useQuery({
    queryKey: routeId ? qk.chat(routeId) : ['chat', 'none'],
    queryFn: () => request<Chat>(`/api/chats/${encodeURIComponent(routeId!)}`),
    select,
    enabled: !!routeId,
    retry: false,
  })
}

// useChatShares is who a chat is shared with; the host vessel's state comes back only to its live owner.
export function useChatShares(chatId?: string) {
  return useQuery({
    queryKey: chatId ? qk.chatShares(chatId) : ['chatShares', 'none'],
    queryFn: () => request<ChatShares>(`/api/chats/${encodeURIComponent(chatId!)}/shares`),
    enabled: !!chatId,
    retry: false,
  })
}

interface ShareLaneState {
  body?: ChatShares
  extra: QueryKey[]
  // Another chat's write invalidated this one while its lane was busy, so its own last body may be older.
  stale?: boolean
}

const shareWrites = new SerialWrites<ShareLaneState>(() => ({ extra: [] }))

// settleShareWrite folds a settled write into its chat's lane. Once the lane drains it installs the last
// response, unless the final write failed (it may have committed), and refetches every other chat's shares.
function settleShareWrite(qc: QueryClient, chatId: string, ok: boolean, body: ChatShares | undefined, extra: QueryKey[] = []) {
  const drained = shareWrites.settle(chatId, (s) => ({ ...s, body: ok ? body : undefined, extra: [...s.extra, ...extra] }))
  if (!drained) return
  for (const q of qc.getQueryCache().findAll({ queryKey: ['chatShares'] })) {
    const other = shareWrites.busy(String(q.queryKey[1]))
    if (other && q.queryKey[1] !== chatId) other.stale = true
  }
  const fresh = drained.stale ? undefined : drained.body
  void (async () => {
    // A read started while the lane was busy predates the last write; let it land after and it undoes it.
    await qc.cancelQueries({ queryKey: qk.chatShares(chatId) })
    // A write started since owns this chat's shares now; its own drain installs or refetches them.
    const busy = !!shareWrites.busy(chatId)
    if (fresh && !busy) qc.setQueryData(qk.chatShares(chatId), fresh)
    void qc.invalidateQueries({ queryKey: ['chatShares'], predicate: (q) => q.queryKey[1] !== chatId || (!fresh && !busy) })
    const seen = new Set<string>()
    for (const queryKey of [['sessionSharedPolicy'], qk.chats, ...drained.extra]) {
      const id = JSON.stringify(queryKey)
      if (seen.has(id)) continue
      seen.add(id)
      void qc.invalidateQueries({ queryKey })
    }
  })()
}

// useShareChat adds a person or changes their role; an omitted role adds a new person as a viewer and
// keeps an existing person's role. `user` lets a new person show at once.
export function useShareChat() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { chatId: string; userId: string; role?: ShareRole; user?: UserSummary }) =>
      shareWrites.enqueue(v.chatId, () =>
        request<ChatShares>(`/api/chats/${encodeURIComponent(v.chatId)}/shares`, {
          method: 'POST',
          body: { userId: v.userId, role: v.role },
        }),
      
        true,
      ),
    onMutate: (v) => {
      shareWrites.reserve(v.chatId)
      return optimistic(qc, [
        patch<ChatShares>(qk.chatShares(v.chatId), (cur) => {
          const had = cur.items.find((x) => x.id === v.userId)
          const items = had
            ? cur.items.map((x) => (x.id === v.userId ? { ...x, role: v.role ?? x.role, via: 'share' as const } : x))
            : v.user
              ? [...cur.items, { ...v.user, role: v.role ?? 'viewer', via: 'share' as const, sharedAt: new Date().toISOString() }]
              : cur.items
          const vessel = cur.vessel && v.role === 'collaborator' ? { ...cur.vessel, shared: true } : cur.vessel
          return { ...cur, items, vessel }
        }),
      ])
    },
    onError: (_e, _v, undo) => undo?.(),
    onSettled: (data, e, v) => settleShareWrite(qc, v.chatId, !e, data, [['inbox']]),
  })
}

export function useUnshareChat() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { chatId: string; userId: string }) =>
      shareWrites.enqueue(v.chatId, () =>
        request<ChatShares>(
          `/api/chats/${encodeURIComponent(v.chatId)}/shares/${encodeURIComponent(v.userId)}`,
          { method: 'DELETE' },
        ),
      
        true,
      ),
    onMutate: (v) => {
      shareWrites.reserve(v.chatId)
      return optimistic(qc, [
        patch<ChatShares>(qk.chatShares(v.chatId), (cur) => ({
          ...cur,
          items: cur.items.filter((x) => x.id !== v.userId || x.via === 'posted'),
        })),
      ])
    },
    onError: (_e, _v, undo) => undo?.(),
    onSettled: (data, e, v) => settleShareWrite(qc, v.chatId, !e, data),
  })
}

export function useSetChatVisibility() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { chatId: string; visibility: 'private' | 'org' }) =>
      shareWrites.enqueue(v.chatId, () =>
        request<void>(`/api/chats/${encodeURIComponent(v.chatId)}/visibility`, {
          method: 'PUT',
          body: { visibility: v.visibility },
        }),
      
        true,
      ),
    onMutate: (v) => {
      shareWrites.reserve(v.chatId)
      const set = (c: Chat): Chat => {
        if (c.id !== v.chatId) return c
        const next = { ...c }
        if (v.visibility === 'org') next.visibility = 'org'
        else delete next.visibility
        return next
      }
      return optimistic(qc, [
        patch<ChatShares>(qk.chatShares(v.chatId), (cur) => ({ ...cur, visibility: v.visibility })),
        patch<Chat>(['chat'], set),
        ...patchChatRows(set),
      ])
    },
    onError: (_e, _v, undo) => undo?.(),
    onSettled: (_d, e, v) => settleShareWrite(qc, v.chatId, !e, undefined, [['chat']]),
  })
}

export function useAddChatToList() {
  return useApiMutation(
    (v: { chatId: string }) => request<void>(`/api/chats/${encodeURIComponent(v.chatId)}/list`, { method: 'POST' }),
    { invalidate: (_d, v) => [qk.chats, qk.chat(v.chatId)] },
  )
}

export function useRequestChatAccess() {
  return useApiMutation(
    (v: { chatId: string }) =>
      request<AccessRequestResponse>(`/api/chats/${encodeURIComponent(v.chatId)}/access-request`, { method: 'POST' }),
    { invalidate: (data, v) => (data?.status === 'granted' ? [qk.chat(v.chatId)] : []) },
  )
}

export function useDeclineChatAccess() {
  return useApiMutation(
    (v: { chatId: string; userId: string }) =>
      request<void>(
        `/api/chats/${encodeURIComponent(v.chatId)}/access-request/${encodeURIComponent(v.userId)}`,
        { method: 'DELETE' },
      ),
    { invalidate: [['inbox']] },
  )
}

export function useRemoveChatFromList() {
  return useApiMutation(
    (v: { chatId: string }) => request<void>(`/api/chats/${encodeURIComponent(v.chatId)}/list`, { method: 'DELETE' }),
    { invalidate: (_d, v) => [qk.chats, qk.chat(v.chatId)] },
  )
}

export function useCredentials() {
  return useQuery({
    queryKey: qk.credentials,
    queryFn: () => request<Credentials>('/api/user/credentials'),
    retry: false,
    staleTime: 60 * 1000,
  })
}

export function useSaveCredential() {
  return useApiMutation(
    (v: { kind: CredentialKind; token?: string }) =>
      request<void>('/api/user/credentials', { method: 'PUT', body: { kind: v.kind, token: v.token ?? '' } }),
    { invalidate: [qk.credentials] },
  )
}

export function useRemoveCredential() {
  return useApiMutation(
    (kind: CredentialKind) => request<void>(`/api/user/credentials?kind=${encodeURIComponent(kind)}`, { method: 'DELETE' }),
    { invalidate: [qk.credentials] },
  )
}

// Deployment-wide credential slots use their own query key so personal updates never invalidate them.
export function useSharedCredentials() {
  return useQuery({
    queryKey: qk.sharedCredentials,
    queryFn: () => request<SharedCredentials>('/api/shared/credentials'),
    retry: false,
    staleTime: 60 * 1000,
  })
}

export function useSaveSharedCredential() {
  return useApiMutation(
    (v: { kind: SharedCredentialKind; token: string }) =>
      request<void>(`/api/shared/credentials/${encodeURIComponent(v.kind)}`, { method: 'PUT', body: { token: v.token } }),
    { invalidate: [qk.sharedCredentials] },
  )
}

export function useRemoveSharedCredential() {
  return useApiMutation(
    (kind: SharedCredentialKind) =>
      request<void>(`/api/shared/credentials/${encodeURIComponent(kind)}`, { method: 'DELETE' }),
    { invalidate: [qk.sharedCredentials] },
  )
}

const MESSAGE_PAGE = 50
const POLL_TIMEOUT_MS = 15_000

// Bounds each poll fetch so a stalled response never freezes TanStack Query polling.
async function pollRequest<T>(path: string, signal: AbortSignal): Promise<T> {
  const bounded = new AbortController()
  const cancel = () => bounded.abort(signal.reason)
  signal.addEventListener('abort', cancel, { once: true })
  const timer = setTimeout(() => bounded.abort(new DOMException('poll timed out', 'TimeoutError')), POLL_TIMEOUT_MS)
  try {
    return await request<T>(path, { signal: bounded.signal })
  } finally {
    clearTimeout(timer)
    signal.removeEventListener('abort', cancel)
  }
}

export interface Transcript {
  items: Message[]
  hasOlder: boolean
  contextBaseline?: number
}

const EMPTY_TRANSCRIPT: Transcript = { items: [], hasOlder: false }

// Merges a fetched page by seq; hasOlder stays owned by whichever page reaches furthest back.
function foldPage(prev: Transcript | undefined, page: MessageListResponse): Transcript {
  const items = page.items ?? []
  const bySeq = new Map<number, Message>()
  for (const m of prev?.items ?? []) bySeq.set(m.seq, m)
  for (const m of items) bySeq.set(m.seq, m)
  const prevOldest = prev?.items[0]?.seq
  const pageOldest = items[0]?.seq
  const hasOlder =
    prevOldest === undefined || (pageOldest !== undefined && pageOldest <= prevOldest)
      ? !!page.hasMore
      : (prev?.hasOlder ?? false)
  return { items: [...bySeq.values()].sort((a, b) => a.seq - b.seq), hasOlder, contextBaseline: prev?.contextBaseline }
}

export function fetchLatestMessages(chatId: string): Promise<Message[]> {
  return request<MessageListResponse>(`/api/chats/${chatId}/messages?limit=${MESSAGE_PAGE}`).then(
    (r) => r.items ?? [],
  )
}

// Polls the newest MESSAGE_PAGE messages and folds them into the accumulated cache.
export function useChatMessages(chatId: string | undefined, opts: { busy?: boolean; poll?: boolean } = {}) {
  const qc = useQueryClient()
  const passive = opts.poll === false
  return useQuery({
    queryKey: chatId ? qk.messages(chatId) : ['messages', 'none'],
    queryFn: async ({ signal }) => {
      const page = await pollRequest<MessageListResponse>(`/api/chats/${chatId}/messages?limit=${MESSAGE_PAGE}`, signal)
      // Only the tail page carries the baseline, and it is unset again right after a compaction.
      return { ...foldPage(qc.getQueryData<Transcript>(qk.messages(chatId!)), page), contextBaseline: page.contextBaseline }
    },
    enabled: !!chatId,
    refetchInterval: passive ? false : opts.busy ? 1500 : 4000,
    ...(passive && { refetchOnMount: false, refetchOnWindowFocus: false }),
  })
}

// useChatTools is the chat's tool log ("What I did"). Each read asks only for what came after the
// last call it holds and appends; the chat stream's tool frame and a running turn's poll trigger it.
export function useChatTools(chatId: string | undefined, opts: { busy?: boolean } = {}) {
  const qc = useQueryClient()
  return useQuery({
    queryKey: chatId ? qk.chatTools(chatId) : ['chatTools', 'none'],
    queryFn: async ({ signal }): Promise<ToolEvent[]> => {
      const held = qc.getQueryData<ToolEvent[]>(qk.chatTools(chatId!)) ?? []
      const after = held.at(-1)?.id ?? 0
      const res = await pollRequest<ToolEventListResponse>(`/api/chats/${chatId}/tools${after ? `?after=${after}` : ''}`, signal)
      return res.items?.length ? [...held, ...res.items] : held
    },
    enabled: !!chatId,
    refetchInterval: opts.busy ? BUSY_MS * 3 : false,
    staleTime: 2_000,
    retry: false,
  })
}

// useToolEventDetail is one logged call whole, read when its step is opened. A call never changes
// once logged, so it is read once.
export function useToolEventDetail(chatId: string | undefined, id: number, enabled: boolean) {
  return useQuery({
    queryKey: qk.chatToolDetail(chatId ?? 'none', id),
    queryFn: () => request<ToolEventDetail>(`/api/chats/${chatId}/tools/${id}`),
    enabled: enabled && !!chatId,
    staleTime: Infinity,
    retry: false,
  })
}

export function useLoadOlderMessages(chatId: string | undefined) {
  const qc = useQueryClient()
  const [loadingOlder, setLoadingOlder] = useState(false)
  const inFlight = useRef(false)

  const loadOlder = useCallback(() => {
    if (!chatId || inFlight.current) return
    const key = qk.messages(chatId)
    const cur = qc.getQueryData<Transcript>(key) ?? EMPTY_TRANSCRIPT
    const oldest = cur.items[0]?.seq
    // seq is 1-based, so page 1 being loaded means there is nothing behind it.
    if (!cur.hasOlder || !oldest || oldest <= 1) return
    inFlight.current = true
    setLoadingOlder(true)
    request<MessageListResponse>(`/api/chats/${chatId}/messages?limit=${MESSAGE_PAGE}&before=${oldest}`)
      .then((page) => {
        qc.setQueryData<Transcript>(key, (prev) => foldPage(prev, page))
      })
      .catch(() => {})
      .finally(() => {
        inFlight.current = false
        setLoadingOlder(false)
      })
  }, [chatId, qc])

  return { loadOlder, loadingOlder }
}

// Unpolled full-transcript fetch for useChatMedia when scanning all historical attachments.
export function useChatTranscript(chatId: string | undefined, enabled = true) {
  return useQuery({
    queryKey: chatId ? qk.transcript(chatId) : ['transcript', 'none'],
    queryFn: () => request<MessageListResponse>(`/api/chats/${chatId}/messages`),
    enabled: !!chatId && enabled,
    staleTime: 60_000,
    select: (data): Message[] => data.items ?? [],
  })
}

// Called by lib/outbox.ts; composers send through the outbox for retry and optimistic echo.
export function sendPrompt(v: {
  vessel: string
  prompt: string
  chatId?: string
  images?: PromptImage[]
  signal?: AbortSignal
}): Promise<void> {
  return request<void>(`/api/sessions/${encodeURIComponent(v.vessel)}/prompt`, {
    method: 'POST',
    body: {
      prompt: v.prompt,
      ...chatTargetBody(v),
      ...(v.images && v.images.length ? { images: v.images } : {}),
    },
    signal: v.signal,
  })
}

export function useInterrupt() {
  return useSessionAction('interrupt')
}

export function useApprovePlan() {
  return useSessionAction('approve-plan')
}

export function useResendUndelivered() {
  return useSessionAction('resend')
}

export function useCompact() {
  return useSessionAction('compact')
}

export function useSetModel() {
  return useApiMutation(
    (v: { vessel: string; model: string } & ChatTarget) =>
      request<void>(`/api/sessions/${encodeURIComponent(v.vessel)}/model`, {
        method: 'POST',
        body: { model: v.model, ...chatTargetBody(v) },
      }),
    { live: true, invalidate: (_d, v) => [qk.session(v.vessel), ['messages']] },
  )
}

export function useSetEffort() {
  return useApiMutation(
    (v: { vessel: string; effort: string } & ChatTarget) =>
      request<void>(`/api/sessions/${encodeURIComponent(v.vessel)}/effort`, {
        method: 'POST',
        body: { effort: v.effort, ...chatTargetBody(v) },
      }),
    { live: true, invalidate: (_d, v) => [qk.session(v.vessel), ['messages']] },
  )
}

export function useAnswerQuestion() {
  return useApiMutation(
    (v: {
      vessel: string
      questionId: string
      chatId?: string
      responses: { selected?: string[]; other?: string }[]
    }) =>
      request<void>(`/api/sessions/${encodeURIComponent(v.vessel)}/answer`, {
        method: 'POST',
        body: {
          questionId: v.questionId,
          ...chatTargetBody(v),
          responses: v.responses,
        },
      }),
    { live: true, invalidate: (_d, v) => [qk.session(v.vessel)] },
  )
}

export function uploadChatImage(file: File): Promise<PromptImage> {
  return upload<PromptImage>('/api/chats/images', file)
}

export function useAvatars() {
  return useQuery({
    queryKey: qk.avatars,
    queryFn: async () => {
      const res = await request<AvatarOwnerListResponse>('/api/users/avatars')
      const map: Record<string, number> = {}
      for (const o of res.items ?? []) map[o.email.toLowerCase()] = o.version
      return map
    },
    staleTime: 60 * 1000,
    retry: false,
  })
}

// avatarSrc builds the serve URL for one user's avatar. The version is baked in
// so a freshly uploaded image replaces the browser-cached one.
export function avatarSrc(email: string, version: number): string {
  return `/api/users/avatar?email=${encodeURIComponent(email)}&v=${version}`
}

export function useUploadAvatar() {
  return useApiMutation((file: File) => upload<void>('/api/user/avatar', file), { invalidate: [qk.avatars] })
}

export function useLinkedAccounts() {
  return useQuery({
    queryKey: qk.accounts,
    queryFn: async () => (await request<{ accounts: LinkedAccount[] }>('/api/user/accounts')).accounts ?? [],
  })
}

export function useUnlinkAccount() {
  return useApiMutation(
    (a: Pick<LinkedAccount, 'kind' | 'issuer' | 'externalId'>) =>
      request<void>('/api/user/accounts', { method: 'DELETE', body: { kind: a.kind, issuer: a.issuer, externalId: a.externalId } }),
    { invalidate: [qk.accounts] },
  )
}

// useLinkCode draws a single-use code the person sends from a channel account to link it.
export function useLinkCode() {
  return useApiMutation(() => request<{ code: string; expiresAt: string }>('/api/user/accounts/codes', { method: 'POST' }), {
    invalidate: [qk.accounts],
  })
}

export function useDeleteAvatar() {
  return useApiMutation(() => request<void>('/api/user/avatar', { method: 'DELETE' }), { invalidate: [qk.avatars] })
}

export function useWake() {
  return useApiMutation((name: string) => request<Session>(`/api/sessions/${encodeURIComponent(name)}/wake`, { method: 'POST' }), {
    live: true,
  })
}

// useMachines lists the machine profiles this deployment enables, standard first.
export function useMachines() {
  return useQuery({
    queryKey: qk.machines,
    queryFn: () => request<MachineOption[]>('/api/machines'),
    staleTime: 10 * 60 * 1000,
  })
}

export function useSetMachine() {
  return useApiMutation(
    ({ name, machine }: { name: string; machine: string }) =>
      request<Session>(`/api/sessions/${encodeURIComponent(name)}/machine`, { method: 'POST', body: { machine } }),
    { live: true, onSuccess: (qc, s, { name }) => qc.setQueryData(qk.session(name), s) },
  )
}

export function useRestart() {
  return useApiMutation((name: string) => request<Session>(`/api/sessions/${encodeURIComponent(name)}/restart`, { method: 'POST' }), {
    live: true,
  })
}

export function useSleepSettings() {
  return useApiMutation(
    (v: { vessel: string; idleTimeoutMinutes?: number; extendHours?: number; retainDays?: number }) =>
      request<Session>(`/api/sessions/${encodeURIComponent(v.vessel)}/sleep-settings`, {
        method: 'POST',
        body: {
          ...(v.idleTimeoutMinutes !== undefined && { idleTimeoutMinutes: v.idleTimeoutMinutes }),
          ...(v.extendHours !== undefined && { extendHours: v.extendHours }),
          ...(v.retainDays !== undefined && { retainDays: v.retainDays }),
        },
      }),
    { live: true, invalidate: (_d, v) => [qk.session(v.vessel)] },
  )
}

export function useResizeDisk() {
  return useApiMutation(
    (v: { vessel: string; sizeGi: number }) =>
      request<Session>(`/api/sessions/${encodeURIComponent(v.vessel)}/resize`, {
        method: 'POST',
        body: { sizeGi: v.sizeGi },
      }),
    { live: true, invalidate: (_d, v) => [qk.session(v.vessel)] },
  )
}

export function useCreateSession() {
  return useApiMutation((body: CreateSessionRequest) => request<Session>('/api/sessions', { method: 'POST', body }), {
    live: true,
  })
}

export function useCreateChatOnVessel() {
  return useApiMutation(
    (v: { vessel: string; prompt?: string; model?: string; images?: PromptImage[] }) =>
      request<CreatedChatOnVessel>(`/api/sessions/${encodeURIComponent(v.vessel)}/chats`, {
        method: 'POST',
        body: {
          ...(v.prompt ? { prompt: v.prompt } : {}),
          ...(v.model ? { model: v.model } : {}),
          ...(v.images?.length ? { images: v.images } : {}),
        },
      }),
    { invalidate: [qk.chats] },
  )
}

export interface SessionsSnapshot {
  summary?: SessionSummaryListResponse
}

export function patchSessions(qc: ReturnType<typeof useQueryClient>, fn: <S extends Session | SessionSummary>(s: S) => S): SessionsSnapshot {
  const prev = { summary: qc.getQueryData<SessionSummaryListResponse>(qk.sessionSummaries) }
  qc.setQueryData<SessionSummaryListResponse>(qk.sessionSummaries, (cur) => (cur ? { ...cur, items: (cur.items ?? []).map(fn) } : cur))
  return prev
}

export function restoreSessions(qc: ReturnType<typeof useQueryClient>, prev: SessionsSnapshot | undefined) {
  if (prev?.summary) qc.setQueryData(qk.sessionSummaries, prev.summary)
}

// --- Module settings (admin: what modules let people change without Helm) -----

// The modules whose settings the reader may change; none for whoever is refused, also when an earlier read listed some.
export function useModuleSettings() {
  return useQuery({
    queryKey: qk.moduleSettings,
    queryFn: () =>
      request<ModuleSettings[]>('/api/settings/modules').catch((e: unknown) => {
        if (e instanceof ApiError && e.status === 403) return []
        throw e
      }),
    // Settings waits for one read per visit (isFetchedAfterMount), so a cached list still fresh is read again too.
    refetchOnMount: 'always',
    retry: false,
  })
}

// A null puts the setting back to Helm's value or its default; the call saves all of changes or none.
export function useSaveModuleSettings(id: string) {
  return useApiMutation(
    (changes: Record<string, string | null>) => request<void>(`/api/settings/modules/${encodeURIComponent(id)}`, { method: 'PUT', body: changes }),
    {
      invalidate: [qk.moduleSettings],
      // Drawn at once, so the form does not fall back to the old values until the refetch lands.
      onSuccess: (qc, _, changes) =>
        qc.setQueryData<ModuleSettings[]>(qk.moduleSettings, (ms) =>
          ms?.map((m) => (m.id === id ? { ...m, settings: m.settings.map((s) => (s.key in changes ? withSaved(s, changes[s.key]) : s)) } : m)),
        ),
    },
  )
}

function withSaved(s: ModuleSetting, text: string | null): ModuleSetting {
  const saved = text === null ? undefined : { value: text, at: new Date().toISOString() }
  if (s.source === 'helm') return { ...s, saved }
  return { ...s, saved, value: text ?? s.default, source: text === null ? 'default' : 'saved' }
}

// --- Access (read-only: roles and bindings are custom resources changed in git) -------------

export function useAccessCatalog() {
  return useQuery({ queryKey: qk.access('catalog'), queryFn: () => request<AccessPermission[]>('/api/access/catalog'), retry: false })
}

export function useAccessRoles() {
  return useQuery({ queryKey: qk.access('roles'), queryFn: () => request<AccessRole[]>('/api/access/roles'), retry: false })
}

export function useAccessBindings() {
  return useQuery({ queryKey: qk.access('bindings'), queryFn: () => request<AccessBinding[]>('/api/access/bindings'), retry: false })
}

// useAccessPeople lists everyone; the server refuses that to a non-admin with 403, and then
// this asks again for the signed-in person alone, reporting `self` so the view can say so.
export function useAccessPeople() {
  const { data: user } = useUser()
  const all = useQuery({ queryKey: qk.access('people'), queryFn: () => request<AccessPerson[]>('/api/access/people'), retry: false })
  const refused = all.error instanceof ApiError && all.error.status === 403
  const email = user?.email ?? ''
  const own = useQuery({
    queryKey: qk.access('people', email),
    queryFn: () => request<AccessPerson[]>(`/api/access/people?email=${encodeURIComponent(email)}`),
    enabled: refused && !!email,
    retry: false,
  })
  return refused ? { ...own, isLoading: own.isLoading || !email, self: true } : { ...all, self: false }
}

// --- Maintenance (admins keep working, everyone else sees the maintenance page) ---------------

export function useMaintenance() {
  return useQuery({
    queryKey: qk.maintenance,
    queryFn: () => request<Maintenance>('/api/maintenance'),
    refetchInterval: 15_000,
    retry: false,
  })
}

export function useSetMaintenance() {
  return useApiMutation((m: MaintenanceInput) => request<Maintenance>('/api/maintenance', { method: 'PUT', body: m }), {
    onSuccess: (qc, m) => qc.setQueryData(qk.maintenance, m),
  })
}

// --- Secrets (Settings › What sessions get) ----------------------------------------

export function useSecrets() {
  return useQuery({
    queryKey: qk.secrets,
    queryFn: () => request<SecretsResponse>('/api/secrets'),
    retry: false,
  })
}

const sameSecret = (e: SecretEntry, layer: string, name: string, target: SecretTarget) => e.layer === layer && e.name === name && (e.target ?? 'session') === target

// secretHint mirrors the gateway's secrets.Hint, so a saved value shows its hint before the reply.
const secretHint = (v: string) => (v.length < 12 ? '••••' : '••••' + v.slice(-4))

const secretPath = (layer: string, name: string, target: SecretTarget = 'session') =>
  `/api/secrets/${target === 'run' ? 'run/' : ''}${layer.split('/').map(encodeURIComponent).join('/')}/${encodeURIComponent(name)}`

export function useSetSecret() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ layer, name, value, target }: { layer: string; name: string; value: string; target?: SecretTarget }) =>
      request<{ hint: string }>(secretPath(layer, name, target), { method: 'PUT', body: { value } }),
    onMutate: ({ layer, name, value, target = 'session' }) =>
      optimistic(qc, [
        patch<SecretsResponse>(qk.secrets, (cur) => ({
          ...cur,
          secrets: [
            ...cur.secrets.filter((e) => !(sameSecret(e, layer, name, target) && e.source !== 'managed')),
            { name, layer, target, hint: secretHint(value), source: 'settings', winning: true },
          ],
        })),
      ]),
    onError: (_e, _v, undo) => undo?.(),
    onSettled: () => void qc.invalidateQueries({ queryKey: qk.secrets }),
  })
}

export function useDeleteSecret() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ layer, name, target }: { layer: string; name: string; target?: SecretTarget }) =>
      request<void>(secretPath(layer, name, target), { method: 'DELETE' }),
    onMutate: ({ layer, name, target = 'session' }) =>
      optimistic(qc, [
        patch<SecretsResponse>(qk.secrets, (cur) => ({ ...cur, secrets: cur.secrets.filter((e) => !(sameSecret(e, layer, name, target) && e.source !== 'managed')) })),
      ]),
    onError: (_e, _v, undo) => undo?.(),
    onSettled: () => void qc.invalidateQueries({ queryKey: qk.secrets }),
  })
}

// --- Packs + personal settings (Settings › What sessions get) ------------------------

export function usePacks() {
  return useQuery({
    queryKey: qk.packs,
    queryFn: () => request<PacksResponse>('/api/packs'),
    retry: false,
  })
}

// usePackFile reads one org or user pack file; pack is "org/acme", path "skills/x/SKILL.md".
export function usePackFile(pack: string, path: string | null) {
  return useQuery({
    queryKey: qk.packFile(pack, path ?? ''),
    queryFn: () => request<PackFile>(`/api/packs/${pack}/files/${path}`),
    enabled: path !== null,
    staleTime: Infinity,
  })
}

export function usePackRevisions(pack: string | null) {
  return useQuery({
    queryKey: qk.packRevisions(pack ?? ''),
    queryFn: () => request<PackRevision[]>(`/api/packs/${pack}/revisions`),
    enabled: pack !== null,
  })
}

// usePackChanges reads what one revision changed. Its files never change, so it is cached for good once
// decided; a proposal is refetched, since someone else may settle it.
export function usePackChanges(pack: string, rev: number | null) {
  return useQuery({
    queryKey: ['packChanges', pack, rev],
    queryFn: () => request<PackChanges>(`/api/packs/${pack}/revisions/${rev}`),
    enabled: rev !== null,
    staleTime: (q) => (q.state.data?.revision.state === 'proposed' ? 0 : Infinity),
    refetchInterval: (q) => (q.state.data?.revision.state === 'proposed' ? 5_000 : false),
  })
}

const packKeys = (pack: string): readonly QueryKey[] => [qk.packs, ['packFile', pack], qk.packRevisions(pack)]

// content null deletes the file; 409 means someone published after baseRev.
export function useSavePackFile() {
  return useApiMutation(
    (v: { pack: string; path: string; content: string | null; baseRev: number; message: string }) =>
      request<{ rev: number }>(`/api/packs/${v.pack}/files/${v.path}`, {
        method: v.content === null ? 'DELETE' : 'PUT',
        body: { content: v.content ?? '', baseRev: v.baseRev, message: v.message },
      }),
    { invalidate: (_d, v) => packKeys(v.pack), onSettled: true },
  )
}

export function useDecidePackProposal() {
  return useApiMutation(
    (v: { pack: string; rev: number; approve: boolean; reason?: string }) =>
      request<PackRevision>(`/api/packs/${v.pack}/revisions/${v.rev}/${v.approve ? 'approve' : 'reject'}`, {
        method: 'POST',
        body: { reason: v.reason ?? '' },
      }),
    { invalidate: (_d, v) => [...packKeys(v.pack), ['packChanges', v.pack, v.rev], ['inbox']], onSettled: true },
  )
}

export function useRevertPack() {
  return useApiMutation(
    (v: { pack: string; rev: number; baseRev: number }) =>
      request<{ rev: number }>(`/api/packs/${v.pack}/revert`, { method: 'POST', body: { rev: v.rev, baseRev: v.baseRev } }),
    { invalidate: (_d, v) => packKeys(v.pack), onSettled: true },
  )
}

export function useSaveSettings() {
  return useApiMutation((settings: UserSettings) => request<void>('/api/user/profile', { method: 'PUT', body: { settings } }), {
    invalidate: [qk.packs],
    onSettled: true,
  })
}

export function useMoveSkill() {
  return useApiMutation(
    (v: { pack: string; skill: string; to: string; keep: boolean; baseRev: number; toBaseRev: number }) =>
      request<{ rev: number }>(`/api/packs/${v.pack}/skills/${v.skill}/move`, {
        method: 'POST',
        body: { to: v.to, keep: v.keep, baseRev: v.baseRev, toBaseRev: v.toBaseRev },
      }),
    { invalidate: (_d, v) => [...packKeys(v.pack), ...packKeys(v.to)], onSettled: true },
  )
}

// useNavigation is the top bar's badges in one read, refreshed while the tab is visible and
// keyed by who is signed in, so another identity never sees the last one's counts.
export function useNavigation() {
  const { data: user } = useUser()
  return useQuery({
    queryKey: [...qk.navigation, user?.email ?? ''],
    queryFn: () => request<NavigationResponse>('/api/navigation'),
    enabled: !!user?.email,
    refetchInterval: 15_000,
    retry: false,
  })
}

// useInbox fetches the prioritised Inbox for one owner; the key includes the owner so the
// "view as someone else" switcher never shows stale buckets. Only the Inbox page polls fast.
export function useInbox(owner: string | undefined, opts: { live?: boolean } = {}) {
  return useQuery({
    queryKey: qk.inbox(owner ?? ''),
    queryFn: () => request<InboxResponse>(`/api/inbox${owner ? `?owner=${encodeURIComponent(owner)}` : ''}`),
    enabled: owner !== undefined,
    refetchInterval: opts.live ? IDLE_MS : 15_000,
    retry: false,
  })
}

export function useDismissBlocked() {
  return useApiMutation(
    (name: string) => request<Session>(`/api/sessions/${encodeURIComponent(name)}/dismiss-blocked`, { method: 'POST' }),
    { live: true, invalidate: [['inbox']] },
  )
}

export function useDismissQuestion() {
  return useApiMutation(
    (name: string) => request<Session>(`/api/sessions/${encodeURIComponent(name)}/dismiss-question`, { method: 'POST' }),
    { live: true, invalidate: [['inbox']] },
  )
}

export function useDismissDraftPr() {
  return useApiMutation(
    ({ name, repo, number }: { name: string; repo: string; number: number }) =>
      request<Session>(
        `/api/sessions/${encodeURIComponent(name)}/dismiss-draft-pr?repo=${encodeURIComponent(repo)}&number=${number}`,
        { method: 'POST' },
      ),
    { live: true, invalidate: [['inbox']] },
  )
}

// Takes the opaque chats.id (not route id); cascades across the decomposition subtree.
export function useRenameChat() {
  return useApiMutation(
    (v: { chatId: string; title: string }) =>
      request<Chat>(`/api/chats/${encodeURIComponent(v.chatId)}`, { method: 'PATCH', body: { title: v.title } }),
    { invalidate: [qk.chats, ['chat']] },
  )
}

export function useRetitleChat() {
  return useApiMutation((chatId: string) => request<void>(`/api/chats/${encodeURIComponent(chatId)}/retitle`, { method: 'POST' }))
}

export function useSetChatRead() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { chatId: string; read: boolean }) =>
      request<void>(`/api/chats/${encodeURIComponent(v.chatId)}/read`, {
        method: v.read ? 'POST' : 'DELETE',
      }),
    onMutate: (v) =>
      optimistic(qc, patchChatRows((c) => (c.id === v.chatId ? { ...c, unread: !v.read } : c))),
    onError: (_e, _v, undo) => undo?.(),
    onSettled: () => void qc.invalidateQueries({ queryKey: qk.chats }),
  })
}

// CHAT_DONE and CHAT_REOPEN are the pendingAction kinds of a finish inside its undo window; useChats draws them.
export const CHAT_DONE = 'chat.done'
export const CHAT_REOPEN = 'chat.reopen'
registerSidebarMove(CHAT_DONE, 'done')
registerSidebarMove(CHAT_REOPEN, 'open')

// useCompleteLater marks chats done (POST .../complete) or reopens them (DELETE) on screen at once and on
// the server after the undo window. The chat's own flag, never its board card.
export function useCompleteLater() {
  const qc = useQueryClient()
  return (chatIds: string[], completed: boolean, label: string) =>
    actLater(completed ? CHAT_DONE : CHAT_REOPEN, chatIds, label, () =>
      Promise.allSettled(
        chatIds.map((id) => request<void>(`/api/chats/${encodeURIComponent(id)}/complete`, { method: completed ? 'POST' : 'DELETE' })),
      ).then(async (results) => {
        await forgetSidebars(qc)
        await qc.invalidateQueries({ queryKey: qk.chats })
        throwFailed(results)
      }),
    )
}

// throwFailed rejects a bulk action some of whose requests failed, so the undo card says so.
function throwFailed(results: PromiseSettledResult<unknown>[]) {
  const failed = results.filter((r) => r.status === 'rejected')
  if (failed.length === 0) return
  if (results.length === 1) throw failed[0].reason
  const why = failed[0].reason instanceof Error ? failed[0].reason.message : String(failed[0].reason)
  throw new Error(`${failed.length} of ${results.length} failed: ${why}`)
}

// forgetSidebars drops every sidebar read that predates a write: the ones in flight, off screen and in storage.
// Invalidation alone reuses a first fetch still loading after navigation.
async function forgetSidebars(qc: QueryClient) {
  await qc.cancelQueries({ queryKey: qk.sidebars })
  qc.removeQueries({ queryKey: qk.sidebars, type: 'inactive' })
  ls.remove(LAST_SIDEBAR)
  lastKeptAt = 0
}

export const CHAT_DELETE = 'chat.delete'

// A chat to take off the list with the sub-chats that leave with it; a shared one is only unlisted.
export interface ChatRemoval {
  id: string
  shared: boolean
  hides: string[]
}

// useRemoveChatsLater takes chats off the screen at once and deletes or unlists them on the server after the
// undo window.
export function useRemoveChatsLater() {
  const qc = useQueryClient()
  return (removals: ChatRemoval[], label: string) =>
    actLater(CHAT_DELETE, removals.flatMap((r) => r.hides), label, async () => {
      const results = await Promise.allSettled(
        removals.map((r) => request<void>(`/api/chats/${encodeURIComponent(r.id)}${r.shared ? '/list' : ''}`, { method: 'DELETE' })),
      )
      const gone = new Set(removals.flatMap((r, i) => (results[i].status === 'fulfilled' ? r.hides : [])))
      await forgetSidebars(qc)
      // Waiting for the refetch is not enough: another invalidation cancels it, and the row would flash back.
      qc.setQueriesData<SidebarResponse>({ queryKey: qk.sidebars }, (cur) => cur && dropSidebarRows(cur, gone))
      invalidateLive(qc)
      for (const key of ['chat', 'session']) void qc.invalidateQueries({ queryKey: [key] })
      throwFailed(results)
    })
}

export function useUnlinkChatPR() {
  return useApiMutation(
    (v: { chatId: string; repo: string; number: number }) =>
      request<void>(`/api/chats/${encodeURIComponent(v.chatId)}/unlink-pr`, {
        method: 'POST',
        body: { repo: v.repo, number: v.number },
      }),
    { live: true, invalidate: (_d, v) => [qk.chat(v.chatId)], onSettled: true },
  )
}

export function useForkChat() {
  return useApiMutation(
    (v: { chatId: string; prompt?: string; fromSeq?: number }) =>
      request<ForkChatResponse>(`/api/chats/${encodeURIComponent(v.chatId)}/fork`, {
        method: 'POST',
        body: { prompt: v.prompt ?? '', fromSeq: v.fromSeq ?? 0 },
      }),
    { invalidate: [qk.chats] },
  )
}

export function useRewindChat() {
  return useApiMutation(
    (v: { chatId: string; seq: number }) =>
      request<{ rewound: number }>(`/api/chats/${encodeURIComponent(v.chatId)}/rewind`, {
        method: 'POST',
        body: { seq: v.seq },
      }),
    {
      // The poll folds pages in and never drops one, so cut the rewound tail directly.
      onSuccess: (qc, _r, v) =>
        qc.setQueryData<Transcript>(qk.messages(v.chatId), (prev) =>
          prev ? { ...prev, items: prev.items.filter((m) => m.seq < v.seq) } : prev,
        ),
      invalidate: (_d, v) => [qk.transcript(v.chatId)],
    },
  )
}

export function useReassign() {
  return useApiMutation(
    (v: { name: string; userId: string }) =>
      request<Session>(`/api/sessions/${encodeURIComponent(v.name)}/reassign`, {
        method: 'POST',
        body: { userId: v.userId },
      }),
    { live: true },
  )
}

export function useDecomposition() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: {
      name: string
      action: 'approve' | 'reject'
      subtasks?: Subtask[]
      autoGrant?: number
    }) =>
      request<unknown>(`/api/sessions/${encodeURIComponent(v.name)}/decomposition`, {
        method: 'POST',
        body: {
          action: v.action,
          ...(v.subtasks?.length ? { subtasks: v.subtasks } : {}),
          ...(v.autoGrant ? { autoGrant: v.autoGrant } : {}),
        },
      }),
    onMutate: async (v) => {
      await Promise.all([
        qc.cancelQueries({ queryKey: qk.session(v.name) }),
        qc.cancelQueries({ queryKey: qk.sessions }),
      ])
      const prevSession = qc.getQueryData<Session>(qk.session(v.name))
      if (prevSession) {
        qc.setQueryData<Session>(qk.session(v.name), { ...prevSession, proposal: undefined })
      }
      const prevSessions = patchSessions(qc, (s) =>
        s.name === v.name ? { ...s, proposal: undefined } : s,
      )
      return { name: v.name, prevSession, prevSessions }
    },
    onError: (_e, _v, ctx) => {
      if (ctx?.prevSession) qc.setQueryData(qk.session(ctx.name), ctx.prevSession)
      restoreSessions(qc, ctx?.prevSessions)
    },
    onSettled: (_d, _e, v) => {
      void qc.invalidateQueries({ queryKey: qk.session(v.name) })
      invalidateLive(qc)
    },
  })
}

export interface ChatStatus {
  phase: string
  label: string
}

const TOOL_READ_WINDOW_MS = 250

// Opens SSE for a streamable chat; invalidates durable transcript on message/turn/stream end.
export function useChatStream(chatId: string | undefined, streamable: boolean, onIdle?: () => void) {
  const qc = useQueryClient()
  const [liveText, setLiveText] = useState('')
  const [streaming, setStreaming] = useState(false)
  const [status, setStatus] = useState<ChatStatus | null>(null)
  const fireIdle = useEffectEvent(() => onIdle?.())

  useEffect(() => {
    if (!chatId || !streamable) return
    const es = new EventSource(`/api/chats/${chatId}/stream`)
    let buf = ''
    // One tool-log read per window: an agent's burst of calls each send a frame.
    let toolRead: ReturnType<typeof setTimeout> | undefined

    es.onmessage = (e) => {
      let ev: { type?: string; text?: string; phase?: string; label?: string }
      try {
        ev = JSON.parse(e.data)
      } catch {
        return
      }
      switch (ev.type) {
        case 'status':
          if (ev.phase === 'idle') {
            setStatus(null)
            fireIdle()
          } else {
            setStatus({ phase: ev.phase ?? '', label: ev.label ?? '' })
          }
          break
        case 'delta':
          buf += ev.text ?? ''
          setLiveText(buf)
          setStreaming(true)
          setStatus(null)
          break
        case 'message-end':
        case 'turn-end':
          buf = ''
          setLiveText('')
          setStreaming(false)
          void qc.invalidateQueries({ queryKey: qk.messages(chatId) })
          break
        case 'tool':
          toolRead ??= setTimeout(() => {
            toolRead = undefined
            void qc.invalidateQueries({ queryKey: qk.chatTools(chatId) })
          }, TOOL_READ_WINDOW_MS)
          break
        case 'stream-end':
          buf = ''
          setLiveText('')
          setStreaming(false)
          setStatus(null)
          void qc.invalidateQueries({ queryKey: qk.messages(chatId) })
          invalidateLive(qc)
          break
      }
    }
    // Reconnect replays sticky status on open, so clear stale status here rather than on error.
    es.onopen = () => setStatus(null)
    es.onerror = () => {
      buf = ''
      setLiveText('')
      setStreaming(false)
    }
    return () => {
      clearTimeout(toolRead)
      es.close()
      setLiveText('')
      setStreaming(false)
      setStatus(null)
    }
  }, [chatId, streamable, qc])

  return { liveText, streaming, status }
}

// useAgentProfiles lists the profiles running modules declare, with their pack content.
export function useAgentProfiles() {
  return useQuery({
    queryKey: qk.agentProfiles,
    queryFn: () => request<AgentProfilesResponse>('/api/agent-profiles'),
    retry: false,
  })
}

export function useSaveAgentProfile() {
  return useApiMutation(
    (v: { name: string; baseRev: number; spec: AgentProfileSpec; agents: string; message: string }) =>
      request<{ rev: number }>(`/api/agent-profiles/${v.name}`, {
        method: 'PUT',
        body: { baseRev: v.baseRev, spec: v.spec, agents: v.agents, message: v.message },
      }),
    { invalidate: [qk.agentProfiles, qk.packs], onSettled: true },
  )
}

// A policy lane keeps the last policy the server confirmed and the patches still out; the cache shows
// those patches replayed over it, so a failure drops only its own patch.
interface PolicyLane {
  confirmed?: SharedPolicyResponse
  outstanding: SharedPolicyPatch[]
  failed: boolean
  // Something invalidated the policy while writes were out (a share can flip `shared`), so the last
  // PATCH answer may predate it: the drain refetches instead of installing it.
  invalidated?: boolean
  unwatch?: () => void
}

const policyWrites = new SerialWrites<PolicyLane>(() => ({ outstanding: [], failed: false }))

export function useSharedPolicy(vessel?: string, enabled = true) {
  const qc = useQueryClient()
  const key = vessel ? qk.sessionSharedPolicy(vessel) : qk.userSharedPolicy
  const path = vessel ? `/api/sessions/${encodeURIComponent(vessel)}/shared-policy` : '/api/user/shared-policy'
  const query = useQuery({
    queryKey: key,
    queryFn: () => request<SharedPolicyResponse>(path),
    enabled,
    retry: false,
  })
  // showLane draws lane's patches over its confirmed policy; a drained lane yields to a write started since
  // and to an invalidation it saw.
  const showLane = async (lane: PolicyLane, drained = false) => {
    await qc.cancelQueries({ queryKey: key })
    if (!lane.confirmed || (drained && (policyWrites.busy(path) || lane.invalidated))) return
    qc.setQueryData(key, lane.outstanding.reduce<SharedPolicyResponse>((cur, p) => applySharedPolicyPatch(cur, p, !!vessel), lane.confirmed))
  }
  const update = useMutation({
    mutationFn: (body: SharedPolicyPatch) =>
      policyWrites.enqueue(path, () => request<SharedPolicyResponse>(path, { method: 'PATCH', body }), true),
    onMutate: async (body) => {
      const lane = policyWrites.reserve(path)
      if (lane.outstanding.length === 0) lane.confirmed = qc.getQueryData<SharedPolicyResponse>(key)
      lane.unwatch ??= qc.getQueryCache().subscribe((ev) => {
        if (ev.type === 'updated' && ev.action.type === 'invalidate' && ev.query.queryHash === hashKey(key)) lane.invalidated = true
      })
      lane.outstanding.push(body)
      await showLane(lane)
    },
    onSettled: async (data, e, body) => {
      const drained = policyWrites.settle(path, (s) => {
        const i = s.outstanding.indexOf(body)
        if (i >= 0) s.outstanding.splice(i, 1)
        if (e) s.failed = true
        else s.confirmed = data
        return s
      })
      if (!drained) return showLane(policyWrites.busy(path)!)
      drained.unwatch?.()
      await showLane(drained, true)
      if (policyWrites.busy(path)) return
      // A failed PATCH may still have committed: reconcile, and a failed GET leaves the confirmed policy shown.
      if (drained.failed || !drained.confirmed || drained.invalidated) void qc.invalidateQueries({ queryKey: key })
      if (!vessel) void qc.invalidateQueries({ queryKey: ['sessionSharedPolicy'] })
    },
  })
  return { ...query, update }
}
