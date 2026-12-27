import type { Chat, SidebarResponse, SidebarServerSection } from '../api/types'

const WEEK = 7 * 24 * 60 * 60 * 1000

// placeSidebar is GET /api/sidebar for a test: the platform rules' sections over chats, enough of the
// server's placement for the list to draw (tab, sub-chats, the located chat).
export function placeSidebar(chats: Chat[], url: string, rendered?: { id: string; title: string; when: (c: Chat) => boolean; render: string }): SidebarResponse {
  const q = new URL(url, 'http://x').searchParams
  const tabs = [
    { id: 'all', title: 'All', keep: () => true },
    { id: 'mine', title: 'Mine', keep: (c: Chat) => !c.ownerEmail },
    { id: 'shared', title: 'Shared', keep: (c: Chat) => !!c.ownerEmail },
  ]
  const tab = tabs.find((t) => t.id === q.get('tab')) ?? tabs[0]
  const inTab = chats.filter(tab.keep)
  const ids = new Set(inTab.map((c) => c.id))
  const roots = inTab.filter((c) => !c.parentChatId || !ids.has(c.parentChatId))
  const done = (c: Chat) => c.completed || c.state === 'done'
  const recent = (c: Chat) => Date.now() - new Date(c.lastActive ?? c.createdAt).getTime() <= WEEK
  const defs: [string, string, (c: Chat) => boolean, boolean?][] = [
    ...(rendered ? [[rendered.id, rendered.title, rendered.when] as [string, string, (c: Chat) => boolean]] : []),
    ['needs-you', 'Needs you', (c) => c.state === 'you'],
    ['waiting', 'Waiting', (c) => c.state === 'waiting'],
    ['working', 'Working', (c) => c.state === 'working'],
    ['open', 'Open', (c) => !done(c) && recent(c)],
    ['done', 'Done', done, true],
    ['earlier', 'Earlier', () => true, true],
  ]
  const taken = new Set<string>()
  const sections: SidebarServerSection[] = defs.map(([id, title, when, fold]) => {
    const rows = roots.filter((c) => !taken.has(c.id) && when(c))
    for (const c of rows) taken.add(c.id)
    const groups = id === 'done' ? (rows.length ? [{ key: 'w', label: 'This week', chats: rows }] : []) : [{ chats: rows }]
    const layout = id === rendered?.id ? { render: rendered.render, layout: { available: true, chats: chats.filter(rendered.when) } } : {}
    return { id, title, total: rows.length, page: 200, fold, groups, ...layout }
  })
  const order = ['needs-you', rendered?.id ?? '', 'waiting', 'working', 'open', 'earlier', 'done']
  sections.sort((a, b) => order.indexOf(a.id) - order.indexOf(b.id))
  const rootIds = new Set(roots.map((c) => c.id))
  const nested = inTab.filter((c) => !rootIds.has(c.id))
  let located: SidebarResponse['located']
  const at = inTab.find((c) => c.id === q.get('locate') || (c.sessionKey || c.vessel || c.id) === q.get('locate'))
  if (at) {
    const ancestors: string[] = []
    let root = at
    while (!rootIds.has(root.id)) {
      root = inTab.find((c) => c.id === root.parentChatId)!
      ancestors.unshift(root.id)
    }
    located = { chatId: at.id, rootId: root.id, ancestors, section: sections.find((s) => s.groups.some((g) => g.chats.some((c) => c.id === root.id)))?.id }
  }
  // A closed section ships its total, not its rows, as the server does.
  const open = new Set((q.get('open') ?? '').split(','))
  const shut = new Set((q.get('shut') ?? '').split(','))
  for (const sec of sections) {
    const shipped = sec.id === located?.section || open.has('*') || (sec.fold ? open.has(sec.id) : !shut.has(sec.id))
    if (!shipped) sec.groups = []
  }
  return {
    tab: tab.id,
    tabs: tabs.map((t) => {
      const kept = chats.filter(t.keep)
      const tops = kept.filter((c) => !c.parentChatId || !kept.some((p) => p.id === c.parentChatId))
      return { id: t.id, title: t.title, count: tops.length, asks: tops.filter((c) => c.state === 'you').length }
    }),
    sections,
    nested,
    located,
    warnings: [],
  }
}
