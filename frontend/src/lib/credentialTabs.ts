import type { ReactNode } from 'react'

// A credential card as the tabs place it: kind says whether it runs agents or connects a service.
export interface CredentialCard {
  id: string
  kind: 'agent' | 'account'
  node: ReactNode
  attention?: boolean
  // An account card with a label gets a tab of its own, whose id (a URL, ?tab=) is the card's.
  tabLabel?: string
  // The query parameter its Connect callback returns with; the page then opens on its tab.
  callbackParam?: string
}

export interface CredentialTab {
  id: string
  label: string
  holds: (card: CredentialCard) => boolean
}

// credentialTabs splits the API keys page: Agents, each account card that brings a tab, then Other services
// when any card lands there. A tab's id is a URL (?tab=), so never rename one.
export function credentialTabs(cards: CredentialCard[]): CredentialTab[] {
  const own = cards.filter((c) => c.kind === 'account' && c.tabLabel)
  const other: CredentialTab = { id: 'other', label: 'Other services', holds: (c) => c.kind === 'account' && !c.tabLabel }
  return [
    { id: 'agents', label: 'Agents', holds: (c) => c.kind === 'agent' },
    ...own.map((o): CredentialTab => ({ id: o.id, label: o.tabLabel ?? o.id, holds: (c) => c.id === o.id })),
    ...(cards.some(other.holds) ? [other] : []),
  ]
}

// tabFor picks the open tab: ?tab=, else the tab holding the card a Connect callback or a
// highlight names, else the first.
export function tabFor(tabs: CredentialTab[], cards: CredentialCard[], params: URLSearchParams, highlight?: string): string {
  const asked = params.get('tab')
  if (asked && tabs.some((t) => t.id === asked)) return asked
  const target = cards.find((c) => c.callbackParam && params.has(c.callbackParam))?.id ?? highlight
  const card = cards.find((c) => c.id === target)
  return (card && tabs.find((t) => t.holds(card))?.id) ?? tabs[0].id
}
