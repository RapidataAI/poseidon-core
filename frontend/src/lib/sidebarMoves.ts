// The section each kind of undoable action (actLater) moves its chats to while its window is open:
// the reader's own action shows at once, and the server places the row for good once it commits.
// A leaf module: modules register at load, so importing anything here could close an import cycle.
const moves = new Map<string, string>()

// registerSidebarMove makes actLater(kind, chatIds, …) draw those chats in section (a rules id, e.g.
// done or snoozed) until the action settles; a sidebar without that section hides them meanwhile.
export function registerSidebarMove(kind: string, section: string) {
  moves.set(kind, section)
}

// sidebarMoveOf is the section kind moves its chats to, undefined when it moves none.
export function sidebarMoveOf(kind: string): string | undefined {
  return moves.get(kind)
}
