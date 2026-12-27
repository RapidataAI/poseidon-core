import { useEffect, useEffectEvent, useSyncExternalStore } from 'react'
import { boolPref } from '@/lib/boolPref'
import { LIST_SCOPE, MESSAGES_SCOPE, TERMINAL_SCOPE } from '@/lib/keyscopes'
import { keymapContributions } from '@/modules/slots'
import { word } from '@/lib/wording'

// Every dashboard shortcut goes through this one window listener. A command is what a key does,
// handled by whichever mounted component owns it; a keymap says which keys reach it.

export interface KeyCommand {
  id: string
  // What the key does, as the shortcut sheet and Settings › Keyboard explain it.
  label: string
  group: string
}

export interface KeyBinding {
  // As KeyboardEvent.key spells it ('j', 'G', '?', 'Escape'), steps of a sequence split by a space
  // ('g g'), a chord by prefix: 'mod+k' is ⌘K on a Mac and Ctrl+K elsewhere, 'alt+1' is ⌥1.
  keys: string
  command: string
  // Handed to the command's handler: which suggestion ⌥2 sends, which tab g t opens.
  arg?: KeyArg
  // What this binding does, where the command's own label would not say (one command, several tabs).
  label?: string
  // A bare key that still fires while a field has focus; a chord always does.
  inFields?: boolean
  // Fires only while focus is inside an element with this data-keyscope, and then goes before a
  // binding without one: j moves between messages there and between chats elsewhere.
  scope?: string
}

export type KeyArg = number | string

export interface Keymap {
  id: string
  label: string
  commands?: KeyCommand[]
  bindings: KeyBinding[]
  // Read on every key press, so a per-person switch takes effect at once.
  active?: () => boolean
  // Where the shortcut sheet points while the keymap is off.
  offHint?: { text: string; to: string }
  // What the shortcut sheet says above a group of its own commands.
  groups?: { name: string; blurb: string }[]
}

export const KEY_GROUPS: { name: string; blurb: string }[] = [
  { name: 'General', blurb: 'Work on every page while you are not typing.' },
  { name: 'Go to', blurb: 'Press g, then a letter. The list of letters opens as soon as you press g and waits for you; Esc closes it.' },
  { name: 'Tabs', blurb: 'Each tab of an open chat has its own key after g; g n and g p step through them.' },
  {
    name: 'Chat list',
    blurb: 'A pane of its own: h jumps in, j and k move, Enter opens, . acts on a chat and Space selects several. While a chat in it has focus, gg, G, d, u and / work on the list.',
  },
  {
    name: 'Messages',
    blurb: 'The other pane: l, or Esc in the message box, puts a cursor on a message. j and k move it through the conversation, what the agent did, its PRs and the answers to a question; / finds text in it.',
  },
  { name: 'Terminal', blurb: 'Opening the Terminal tab does not hand it the keyboard. Enter or a click does; a click outside hands it back.' },
  { name: 'Message box', blurb: 'i puts you in the message box to type (INSERT); Esc takes you back out (NORMAL).' },
]

export { LIST_SCOPE, MESSAGES_SCOPE, TERMINAL_SCOPE }

const COMMANDS: KeyCommand[] = [
  { id: 'help.open', label: 'Show every shortcut', group: 'General' },
  { id: 'palette.open', label: 'Search chats, pages and commands', group: 'General' },
  { id: 'chat.new', label: 'Start a new chat', group: 'General' },
  { id: 'frame.zen', label: 'Hide or show everything around the page', group: 'General' },
  { id: 'frame.sidebar', label: 'Hide or show the chat list', group: 'General' },
  { id: 'history.back', label: 'Go back', group: 'General' },
  { id: 'history.forward', label: 'Go forward', group: 'General' },
  { id: 'undo', label: 'Undo the last action still in the undo tray', group: 'General' },
  { id: 'goto.chat', label: 'Chats: the last one you had open', group: 'Go to' },
  {
    id: 'goto.inbox',
    get label() {
      return word('nav.inbox')
    },
    group: 'Go to',
  },
  { id: 'goto.group', label: 'A group of pages, named by the binding', group: 'Go to' },
  { id: 'goto.settings', label: 'Settings', group: 'Go to' },
  { id: 'stage.open', label: 'A tab of the chat', group: 'Tabs' },
  { id: 'stage.next', label: 'Next tab', group: 'Tabs' },
  { id: 'stage.prev', label: 'Previous tab', group: 'Tabs' },
  { id: 'chats.next', label: 'Focus the next chat', group: 'Chat list' },
  { id: 'chats.prev', label: 'Focus the previous chat', group: 'Chat list' },
  { id: 'chats.waiting', label: 'Open the first chat waiting on you', group: 'Chat list' },
  { id: 'chats.focus', label: 'Jump into the chat list', group: 'Chat list' },
  { id: 'chat.done', label: 'Mark the focused chat done, or reopen it (the open one, outside the list)', group: 'Chat list' },
  { id: 'chat.rowAction', label: "Run the focused chat's row action, named by the binding", group: 'Chat list' },
  { id: 'chat.actions', label: 'Act on the focused chat, or the open one: done, pin, share, rename, …', group: 'Chat list' },
  { id: 'chat.rename', label: 'Rename the focused chat in place', group: 'Chat list' },
  { id: 'chats.select', label: 'Select the focused chat, to act on several at once', group: 'Chat list' },
  { id: 'chats.first', label: 'Focus the first chat', group: 'Chat list' },
  { id: 'chats.last', label: 'Focus the last chat', group: 'Chat list' },
  { id: 'chat.share', label: 'Share the open chat, or see who has access', group: 'Messages' },
  { id: 'chat.media', label: 'Show or hide the images, pages and files shared in the open chat', group: 'Messages' },
  { id: 'chats.halfDown', label: 'Scroll the list half a page down', group: 'Chat list' },
  { id: 'chats.halfUp', label: 'Scroll the list half a page up', group: 'Chat list' },
  { id: 'chats.pageDown', label: 'Scroll the list a page down', group: 'Chat list' },
  { id: 'chats.pageUp', label: 'Scroll the list a page up', group: 'Chat list' },
  { id: 'chats.filter', label: 'Filter the list as you type (Enter opens the top chat)', group: 'Chat list' },
  { id: 'chats.unfilter', label: 'Clear the selection, else the filter', group: 'Chat list' },
  { id: 'messages.enter', label: 'Put the cursor in the open tab: the last message on screen, or a line of the diff', group: 'Messages' },
  { id: 'messages.next', label: 'Move the cursor down', group: 'Messages' },
  { id: 'messages.prev', label: 'Move the cursor up', group: 'Messages' },
  { id: 'messages.first', label: 'Cursor to the first message', group: 'Messages' },
  { id: 'messages.last', label: 'Cursor to the latest message', group: 'Messages' },
  { id: 'transcript.halfDown', label: 'Scroll half a page down', group: 'Messages' },
  { id: 'transcript.halfUp', label: 'Scroll half a page up', group: 'Messages' },
  { id: 'transcript.pageDown', label: 'Scroll a page down', group: 'Messages' },
  { id: 'transcript.pageUp', label: 'Scroll a page up', group: 'Messages' },
  { id: 'copy', label: "Copy the message under the cursor, or this page's link", group: 'Messages' },
  { id: 'message.quote', label: 'Reply, quoting the message under the cursor', group: 'Messages' },
  { id: 'message.edit', label: 'Edit and resend your message under the cursor (rewinds the chat)', group: 'Messages' },
  { id: 'message.open', label: 'Open what is under the cursor: every step of a "What I did", a PR\'s diff', group: 'Messages' },
  { id: 'message.activate', label: 'Act on what is under the cursor: pick an answer, type "Something else", a PR on GitHub', group: 'Messages' },
  { id: 'question.send', label: "Send your answer to the agent's question", group: 'Messages' },
  { id: 'find.open', label: 'Find in this chat (Enter jumps to the match)', group: 'Messages' },
  { id: 'find.next', label: 'Next match', group: 'Messages' },
  { id: 'find.prev', label: 'Previous match', group: 'Messages' },
  { id: 'messages.leave', label: 'Clear the find highlights, else take the cursor off', group: 'Messages' },
  { id: 'terminal.enter', label: 'Type in the terminal', group: 'Terminal' },
  { id: 'composer.focus', label: 'Write a message', group: 'Message box' },
  { id: 'composer.leave', label: 'Stop typing: leave the message box (cursor on the latest message) or an answer', group: 'Message box' },
]

// Always on: the keys the dashboard had before it had a keymap.
export const CORE_KEYMAP: Keymap = {
  id: 'core',
  label: 'Poseidon',
  commands: COMMANDS,
  bindings: [
    { keys: '?', command: 'help.open' },
    { keys: 'mod+k', command: 'palette.open' },
    { keys: 'c', command: 'chat.new' },
    { keys: 'mod+.', command: 'frame.zen' },
    { keys: 'mod+\\', command: 'frame.sidebar' },
    { keys: 'j', command: 'chats.next' },
    { keys: 'k', command: 'chats.prev' },
    { keys: 'r', command: 'chats.waiting' },
    { keys: 'z', command: 'undo' },
    { keys: 's', command: 'chat.share' },
    { keys: '.', command: 'chat.actions' },
    { keys: 'F2', command: 'chat.rename', scope: LIST_SCOPE },
    { keys: 'Space', command: 'chats.select', scope: LIST_SCOPE },
    { keys: 'Escape', command: 'chats.unfilter', scope: LIST_SCOPE },
    { keys: 'mod+enter', command: 'question.send', scope: MESSAGES_SCOPE },
  ],
}

// Per device, on until someone switches them off in Settings › Keyboard.
export const vimKeys = boolPref('vimMotions', true)

export const VIM_KEYMAP: Keymap = {
  id: 'vim',
  label: 'Vim keys',
  bindings: [
    { keys: '/', command: 'palette.open' },
    { keys: 'H', command: 'history.back' },
    { keys: 'L', command: 'history.forward' },
    { keys: 'g c', command: 'goto.chat' },
    { keys: 'g i', command: 'goto.inbox' },
    { keys: 'g s', command: 'goto.settings' },
    { keys: 'g m', command: 'stage.open', arg: 'chat', label: 'Messages' },
    { keys: 'g t', command: 'stage.open', arg: 'terminal', label: 'Terminal' },
    { keys: 'g n', command: 'stage.next' },
    { keys: 'g p', command: 'stage.prev' },
    { keys: 'g a', command: 'chat.media' },
    { keys: 'h', command: 'chats.focus' },
    { keys: 'x', command: 'chat.done', scope: LIST_SCOPE },
    { keys: 'x', command: 'chat.done' },
    { keys: 'g g', command: 'chats.first', scope: LIST_SCOPE },
    { keys: 'G', command: 'chats.last', scope: LIST_SCOPE },
    { keys: 'd', command: 'chats.halfDown', scope: LIST_SCOPE },
    { keys: 'u', command: 'chats.halfUp', scope: LIST_SCOPE },
    { keys: 'f', command: 'chats.pageDown', scope: LIST_SCOPE },
    { keys: 'b', command: 'chats.pageUp', scope: LIST_SCOPE },
    { keys: '/', command: 'chats.filter', scope: LIST_SCOPE },
    { keys: 'l', command: 'messages.enter' },
    { keys: 'j', command: 'messages.next', scope: MESSAGES_SCOPE },
    { keys: 'k', command: 'messages.prev', scope: MESSAGES_SCOPE },
    { keys: 'g g', command: 'messages.first' },
    { keys: 'G', command: 'messages.last' },
    { keys: 'd', command: 'transcript.halfDown' },
    { keys: 'u', command: 'transcript.halfUp' },
    { keys: 'f', command: 'transcript.pageDown' },
    { keys: 'b', command: 'transcript.pageUp' },
    { keys: 'y', command: 'copy' },
    { keys: 'r', command: 'message.quote', scope: MESSAGES_SCOPE },
    { keys: 'e', command: 'message.edit', scope: MESSAGES_SCOPE },
    { keys: 'o', command: 'message.open', scope: MESSAGES_SCOPE },
    { keys: '/', command: 'find.open', scope: MESSAGES_SCOPE },
    { keys: 'n', command: 'find.next', scope: MESSAGES_SCOPE },
    { keys: 'N', command: 'find.prev', scope: MESSAGES_SCOPE },
    { keys: 'Enter', command: 'terminal.enter', scope: TERMINAL_SCOPE },
    { keys: 'Enter', command: 'message.activate', scope: MESSAGES_SCOPE },
    { keys: 'Escape', command: 'messages.leave', scope: MESSAGES_SCOPE },
    { keys: 'i', command: 'composer.focus' },
    { keys: 'Escape', command: 'composer.leave', inFields: true },
  ],
  active: vimKeys.get,
  offHint: { text: 'Vim keys (i, Esc, h, l, gg, gt, …) are off on this device.', to: '/settings/keyboard' },
}

// Only a dev build: a mock-up's VariantSwitcher takes the bare digits.
export const VARIANT_KEYMAP: Keymap = {
  id: 'variants',
  label: 'Design variants',
  commands: [{ id: 'variant.pick', label: 'Show design variant N; 0 is the page as shipped', group: 'General' }],
  bindings: Array.from({ length: 10 }, (_, n) => ({ keys: String(n), command: 'variant.pick', arg: n, label: n ? `Variant ${n}` : 'As shipped' })),
}

export function keymaps(): Keymap[] {
  return [CORE_KEYMAP, VIM_KEYMAP, ...(import.meta.env.DEV ? [VARIANT_KEYMAP] : []), ...keymapContributions()]
}

function isKeymapActive(k: Keymap): boolean {
  try {
    return k.active?.() ?? true
  } catch (err) {
    console.error(`[poseidon] keymap "${k.id}" active() threw`, err)
    return false
  }
}

function activeBindings(): KeyBinding[] {
  return keymaps()
    .filter(isKeymapActive)
    .flatMap((k) => k.bindings)
}

function commandIndex(): Map<string, KeyCommand> {
  return new Map(keymaps().flatMap((k) => (k.commands ?? []).map((c) => [c.id, c] as const)))
}

// --- Handlers ---------------------------------------------------------------

// A handler returning false passes the key on to the one mounted before it.
type Run = (arg?: KeyArg) => boolean | void

const handlers = new Map<string, Run[]>()
const listeners = new Set<() => void>()
let version = 0
let attached = false

function changed() {
  version++
  for (const l of listeners) l()
}

function register(id: string, run: Run): () => void {
  handlers.set(id, [...(handlers.get(id) ?? []), run])
  if (!attached && typeof window !== 'undefined') {
    window.addEventListener('keydown', onKeyDown)
    window.addEventListener('pointerdown', dropPending, true)
    window.addEventListener('blur', dropPending)
    attached = true
  }
  changed()
  return () => {
    const rest = (handlers.get(id) ?? []).filter((r) => r !== run)
    if (rest.length) handlers.set(id, rest)
    else handlers.delete(id)
    if (handlers.size === 0 && attached) {
      window.removeEventListener('keydown', onKeyDown)
      window.removeEventListener('pointerdown', dropPending, true)
      window.removeEventListener('blur', dropPending)
      attached = false
      setPending([])
    }
    changed()
  }
}

// useKeyCommand handles command id while the caller is mounted and enabled; the handler mounted
// last wins.
export function useKeyCommand(id: string, run: Run, enabled = true) {
  const fire = useEffectEvent(run)
  useEffect(() => (enabled ? register(id, (arg) => fire(arg)) : undefined), [id, enabled])
}

// runCommand runs id as if its key were pressed; false when nothing on screen handles it.
export function runCommand(id: string, arg?: KeyArg): boolean {
  const stack = handlers.get(id) ?? []
  for (let i = stack.length - 1; i >= 0; i--) {
    try {
      if (stack[i](arg) !== false) return true
    } catch (err) {
      console.error(`[poseidon] key command "${id}" handler threw`, err)
      setPending([])
      return true
    }
  }
  return false
}

function handled(id: string): boolean {
  return (handlers.get(id)?.length ?? 0) > 0
}

function subscribe(l: () => void) {
  listeners.add(l)
  return () => {
    listeners.delete(l)
  }
}

// Re-renders the caller whenever a handler comes or goes, a sequence starts or ends, focus moves
// or a flash shows.
export function useKeymapVersion(): number {
  return useSyncExternalStore(subscribe, () => version)
}

// --- The listener -----------------------------------------------------------

const MODIFIERS = new Set(['Shift', 'Control', 'Alt', 'Meta', 'AltGraph', 'CapsLock', 'Fn', 'OS'])

let pending: string[] = []

// A started sequence waits, with its list of what can follow on screen, until a key, Esc, a click or
// leaving the window: a timer would hand a slow reader's second key to its own single-key binding.
function dropPending() {
  setPending([])
}

function setPending(next: string[]) {
  if (next.length === 0 && pending.length === 0) return
  pending = next
  changed()
}

// keyTokens names a key press: a chord by its physical letter or digit (⌥1 types '¡' on a Mac), a
// bare key by what it typed, so ⇧G is 'G'. Ctrl+Alt is AltGr on Windows: it types a character.
export function keyTokens(e: KeyboardEvent): string[] {
  if (!e.key && !e.code) return []
  if (MODIFIERS.has(e.key) || e.isComposing || e.keyCode === 229) return []
  const altGr = e.ctrlKey && e.altKey
  const letter = /^Key([A-Z])$/.exec(e.code)?.[1]?.toLowerCase() ?? /^Digit(\d)$/.exec(e.code)?.[1]
  const base = letter ?? e.key.toLowerCase()
  if ((e.metaKey || e.ctrlKey) && !altGr) return [`mod+${e.altKey ? 'alt+' : ''}${e.shiftKey ? 'shift+' : ''}${base}`]
  // Option types a layout's brackets on a Mac (⌥8 is '{' in German), so try the character too.
  if (e.altKey && !altGr) return e.key.length === 1 ? [`alt+${base}`, e.key] : [`alt+${base}`]
  return [e.key === ' ' ? 'Space' : e.key]
}

function isChord(keys: string): boolean {
  return keys.startsWith('mod+') || keys.startsWith('alt+')
}

// isTyping is true while a key would land in a field, an editor or a framed page.
export function isTyping(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  return target.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT', 'IFRAME'].includes(target.tagName)
}

function scopeOf(target: EventTarget | null): string | null {
  return target instanceof Element ? (target.closest('[data-keyscope]')?.getAttribute('data-keyscope') ?? null) : null
}

// The bindings a key press can reach, a scoped one before an unscoped one with the same keys.
function reachable(target: EventTarget | null, chordsOnly = false): KeyBinding[] {
  const inField = isTyping(target)
  // A dialog animating out keeps focus for a moment; a key pressed then belongs to the page.
  const inDialog = target instanceof Element && !!target.closest('[role="dialog"]:not([data-state="closed"])')
  const scope = scopeOf(target)
  return activeBindings()
    .filter((b) => isChord(b.keys) || (!chordsOnly && !inDialog && (!inField || b.inFields)))
    .filter((b) => !b.scope || b.scope === scope)
    .sort((a, b) => Number(!!b.scope) - Number(!!a.scope))
}

function onKeyDown(e: KeyboardEvent) {
  if (e.defaultPrevented) return
  const tokens = keyTokens(e)
  if (tokens.length === 0) return
  if (pending.length && tokens[0] === 'Escape') {
    e.preventDefault()
    setPending([])
    return
  }
  const usable = reachable(e.target)
  for (const start of pending.length ? [pending, []] : [[]]) {
    for (const token of tokens) {
      const steps = [...start, token]
      const seq = steps.join(' ')
      if (usable.some((b) => b.keys === seq && runCommand(b.command, b.arg))) {
        e.preventDefault()
        setPending([])
        return
      }
      if (usable.some((b) => b.keys.startsWith(`${seq} `) && handled(b.command))) {
        e.preventDefault()
        setPending(steps)
        return
      }
    }
  }
  setPending([])
}

// --- What the reader sees ---------------------------------------------------

export interface KeyState {
  // The steps of a sequence typed so far ('g').
  pending: string[]
  // The data-keyscope focus sits in, and whether keys land in a field (INSERT) or not (NORMAL).
  scope: string | null
  typing: boolean
  // A short confirmation of the last command that changed nothing visible ("Copied").
  flash: string
}

let state: KeyState = { pending: [], scope: null, typing: false, flash: '' }
let flashText = ''
let flashTimer: ReturnType<typeof setTimeout> | undefined
let watchingFocus = false

function readState(): KeyState {
  const el = typeof document === 'undefined' ? null : document.activeElement
  const next = { pending, scope: scopeOf(el), typing: isTyping(el), flash: flashText }
  if (next.pending !== state.pending || next.scope !== state.scope || next.typing !== state.typing || next.flash !== state.flash)
    state = next
  return state
}

function onFocusMove() {
  queueMicrotask(changed)
}

function subscribeState(l: () => void) {
  if (!watchingFocus && typeof document !== 'undefined') {
    document.addEventListener('focusin', onFocusMove)
    document.addEventListener('focusout', onFocusMove)
    watchingFocus = true
  }
  return subscribe(l)
}

// useKeyState is what the mode line and the which-key popup draw from.
export function useKeyState(): KeyState {
  return useSyncExternalStore(subscribeState, readState)
}

// flash shows a confirmation for a moment, for a command whose effect is out of sight.
export function flash(text: string) {
  flashText = text
  clearTimeout(flashTimer)
  flashTimer = setTimeout(() => {
    flashText = ''
    changed()
  }, 2000)
  changed()
}

// continuations are the keys that can finish the pending sequence right now, with what each does.
export function continuations(): { key: string; label: string; group: string }[] {
  if (pending.length === 0) return []
  const prefix = `${pending.join(' ')} `
  const commands = commandIndex()
  const el = typeof document === 'undefined' ? null : document.activeElement
  const order = [...commands.keys()]
  return reachable(el)
    .filter((b) => b.keys.startsWith(prefix) && handled(b.command))
    .sort((a, b) => order.indexOf(a.command) - order.indexOf(b.command))
    .map((b) => ({
      key: keyLabel(b.keys.slice(prefix.length)).join(' '),
      label: b.label ?? commands.get(b.command)?.label ?? b.command,
      group: commands.get(b.command)?.group ?? '',
    }))
}

function isMac(): boolean {
  return typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent)
}

const NAMES: Record<string, string> = { Escape: 'Esc', Enter: '⏎', enter: '⏎', ArrowUp: '↑', ArrowDown: '↓', ArrowLeft: '←', ArrowRight: '→', ' ': 'Space' }

// keyLabel spells each step of a binding for a <kbd>: 'g g' → ['g', 'g'], 'mod+k' → ['⌘K'].
export function keyLabel(keys: string): string[] {
  const mac = isMac()
  return keys.split(' ').map((step) => {
    if (!isChord(step)) return NAMES[step] ?? step
    const parts = step.split('+')
    const key = parts.pop() || '+'
    const mods = parts.map((m) => (mac ? { mod: '⌘', alt: '⌥', shift: '⇧' }[m] : { mod: 'Ctrl+', alt: 'Alt+', shift: 'Shift+' }[m]))
    return mods.join('') + (NAMES[key] ?? key.toUpperCase())
  })
}

// keyHint is the first active key for a command, spelled for a hint ('⌘K', 'g g'), if any.
export function keyHint(command: string): string | undefined {
  const b = activeBindings().find((x) => x.command === command)
  return b && keyLabel(b.keys).join(' ')
}

export interface SheetRow {
  command: KeyCommand
  // The binding's own label, else the command's.
  label: string
  keys: string[]
  // Whether something on screen handles it right now.
  available: boolean
}

// shortcutSheet groups every binding by its command, in KEY_GROUPS order, with the keymaps that are
// switched off; all=false leaves out the bindings of those.
export function shortcutSheet(all = false): { groups: { group: string; blurb?: string; rows: SheetRow[] }[]; off: Keymap[] } {
  const maps = keymaps()
  const commands = commandIndex()
  const rows = new Map<string, SheetRow>()
  for (const b of maps.filter((k) => all || isKeymapActive(k)).flatMap((k) => k.bindings)) {
    const command = commands.get(b.command)
    if (!command) continue
    const id = b.label ? `${command.id} ${b.keys}` : command.id
    const row = rows.get(id) ?? { command, label: b.label ?? command.label, keys: [], available: handled(command.id) }
    if (!row.keys.includes(b.keys)) row.keys.push(b.keys)
    rows.set(id, row)
  }
  const known = [...KEY_GROUPS, ...maps.flatMap((k) => k.groups ?? [])]
  const names = known.map((g) => g.name)
  const order = (g: string) => (names.includes(g) ? names.indexOf(g) : names.length)
  const groups = [...new Set([...rows.values()].map((r) => r.command.group))].sort((a, b) => order(a) - order(b))
  return {
    groups: groups.map((group) => ({
      group,
      blurb: known.find((g) => g.name === group)?.blurb,
      rows: [...rows.values()].filter((r) => r.command.group === group),
    })),
    off: maps.filter((k) => k.offHint && !isKeymapActive(k)),
  }
}

// keymapConflicts lists what would make keys ambiguous across keymaps that can be on together:
// two bindings can only share keys, or a prefix, in different scopes.
export function keymapConflicts(maps: Keymap[]): string[] {
  const out: string[] = []
  const commands = new Set<string>()
  for (const c of maps.flatMap((k) => k.commands ?? [])) {
    if (commands.has(c.id)) out.push(`command ${c.id} is declared twice`)
    commands.add(c.id)
  }
  const bindings = maps.flatMap((k) => k.bindings.map((b) => ({ ...b, map: k.id })))
  const name = (b: (typeof bindings)[number]) => `${b.keys} (${b.map}${b.scope ? ` in ${b.scope}` : ''})`
  for (const [i, b] of bindings.entries()) {
    if (!commands.has(b.command)) out.push(`${b.map}: ${b.keys} runs undeclared command ${b.command}`)
    const steps = b.keys.split(' ')
    if (steps.length > 1 && steps.some(isChord)) out.push(`${b.map}: ${b.keys} puts a chord in a sequence`)
    for (const other of bindings.slice(i + 1)) {
      if (other.keys === b.keys) {
        if (other.scope === b.scope) out.push(`${name(b)} and ${name(other)} share keys`)
      } else if ((other.keys.startsWith(`${b.keys} `) || b.keys.startsWith(`${other.keys} `)) && (!b.scope || !other.scope || b.scope === other.scope))
        out.push(`${name(b)} and ${name(other)} share a prefix`)
    }
  }
  return out
}
