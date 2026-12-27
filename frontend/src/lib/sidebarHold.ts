import type { Chat, SidebarResponse, SidebarServerSection } from '@/api/types'

type Group = SidebarServerSection['groups'][number]

const rowCount = (s: SidebarServerSection) => s.groups.reduce((n, g) => n + g.chats.length, 0)

// insertAs puts item into list right after the nearest item that comes before it in order.
function insertAs<T>(list: T[], order: string[], item: T, id: (t: T) => string) {
  for (let i = order.indexOf(id(item)) - 1; i >= 0; i--) {
    const at = list.findIndex((x) => id(x) === order[i])
    if (at >= 0) return void list.splice(at + 1, 0, item)
  }
  list.unshift(item)
}

const chatKey = (c: Chat) => c.id
const groupKey = (g: Group) => g.key ?? ''

// holdSidebar draws now with every row where drawn has it, so nothing moves under the pointer: rows keep
// their section and order with fresh contents, ones the server took away stay, and new ones wait.
// What the reader did still shows at once: chats in acted, a pin or folder set or cleared, dragged's
// new place in its layout, the opened chat, and the rows of a section just opened or paged.
export function holdSidebar(drawn: SidebarResponse, now: SidebarResponse, acted: ReadonlySet<string>, dragged?: string): SidebarResponse {
  if (drawn.tab !== now.tab) return now
  const live = new Map<string, { chat: Chat; section: SidebarServerSection }>()
  for (const s of now.sections) if (!s.copies) for (const g of s.groups) for (const c of g.chats) live.set(c.id, { chat: c, section: s })
  const nested = new Set(now.nested.map(chatKey))
  const before = new Map(drawn.sections.map((s) => [s.id, s]))
  const lays = (s: SidebarServerSection | undefined, id: string) => !!s?.layout?.chats.some((c) => c.id === id)

  const stays = (c: Chat, s: SidebarServerSection) => {
    if (acted.has(c.id) || nested.has(c.id)) return false
    if (s.copies) return true
    if (s.layout && c.id === dragged) return false
    const at = live.get(c.id)?.section
    if (!at || at.id === s.id) return true
    const unpinned = !!s.layout?.available && !lays(s, c.id)
    const pinned = lays(at, c.id) && !lays(before.get(at.id), c.id)
    return !unpinned && !pinned
  }

  // kept is every row that stays put; follows is every row the reader moved, which the server places.
  const kept = new Set<string>()
  const follows = new Set([...acted, ...drawn.nested.map(chatKey)])
  if (now.located) follows.add(now.located.rootId)
  const keptRows = new Map<Group, Chat[]>()
  for (const s of now.sections) {
    if (rowCount(s) === 0 && s.total > 0) continue // folded: it ships no rows
    for (const g of before.get(s.id)?.groups ?? []) {
      const same = s.groups.find((x) => groupKey(x) === groupKey(g))
      if (same && same.chats.length === 0 && (same.total ?? 0) > 0) continue
      const rows = g.chats.filter((c) => stays(c, s))
      for (const c of g.chats) if (!s.copies && !rows.includes(c)) follows.add(c.id)
      if (!s.copies) for (const c of rows) kept.add(c.id)
      keptRows.set(g, rows.map((c) => same?.chats.find((x) => x.id === c.id) ?? { ...(live.get(c.id)?.chat ?? c), home: c.home }))
    }
  }

  const sections = now.sections.map((s) => {
    const was = before.get(s.id)
    // Rows it had not shipped before arrive when the reader opens it or asks for more.
    const grew = !was || (rowCount(was) < was.total && rowCount(s) > rowCount(was))
    const draw = (g: Group, held?: Group): Group => {
      const chats = [...((held && keptRows.get(held)) ?? [])]
      const here = new Set(chats.map(chatKey))
      const order = g.chats.map(chatKey)
      for (const c of g.chats) {
        if (here.has(c.id) || (!s.copies && kept.has(c.id))) continue
        if (follows.has(c.id)) insertAs(chats, order, c, chatKey)
        else if (grew) chats.push(c)
      }
      return { ...g, chats, total: g.total === undefined ? undefined : g.total + chats.length - g.chats.length }
    }
    const groups = s.groups.map((g) => draw(g, was?.groups.find((x) => groupKey(x) === groupKey(g))))
    const order = (was?.groups ?? []).map(groupKey)
    for (const g of was?.groups ?? []) {
      if (!keptRows.get(g)?.length || groups.some((x) => groupKey(x) === groupKey(g))) continue
      insertAs(groups, order, draw({ ...g, chats: [], total: g.total === undefined ? undefined : 0 }, g), groupKey)
    }
    const next = { ...s, groups: groups.filter((g) => !g.label || g.chats.length > 0 || (g.total ?? 0) > 0) }
    return { ...next, total: s.total + rowCount(next) - rowCount(s) }
  })

  const place = new Map(drawn.nested.map((c, i) => [c.id, i]))
  const at = (c: Chat) => place.get(c.id) ?? drawn.nested.length
  return { ...now, sections, nested: [...now.nested].sort((a, b) => at(a) - at(b)) }
}
