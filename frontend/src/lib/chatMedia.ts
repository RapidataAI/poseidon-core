import type { Message } from '@/api/types'

export type ChatMediaKind = 'image' | 'video' | 'page' | 'file'

// ChatMediaItem is one image, video, page or file shared in a chat, at the latest message that shared it.
export interface ChatMediaItem {
  key: string
  url: string
  kind: ChatMediaKind
  name: string
  // The folder inside the dump, or the host of an outside link.
  where: string
  // Safe to load as a thumbnail: same-origin, or an image the transcript already draws itself.
  preview: boolean
  seq: number
  at?: string
}

interface Hint {
  kind?: ChatMediaKind
  name?: string
  page?: boolean
  drawn?: boolean
  attachment?: boolean
}

const IMAGE_EXT = /\.(png|jpe?g|gif|webp|avif|svg|bmp)$/i
const VIDEO_EXT = /\.(mp4|webm|mov|m4v|ogv)$/i
const PAGE_EXT = /\.html?$/i
const DATA_EXT = /\.(pdf|csv|tsv|jsonl?|ndjson|parquet|zip|tar|gz|tgz|7z|xlsx?|docx?|pptx?|ipynb|mp3|wav|ogg|m4a|flac|glb|gltf|ply|npz|npy|safetensors)$/i
const DUMP_PATH = /^\/dump\/(?:_staged\/)?([^/]+@[^/]+)\/(.+)$/
// Source on GitHub is a reference, not a share, whatever its extension.
const GITHUB_SOURCE = /^\/[^/]+\/[^/]+\/(?:blob|tree|pull|commit)\//

const FENCE = /(`{3,}|~{3,})[\s\S]*?(?:\1|$)/g
const INLINE_CODE = /(`+)(?!`)[\s\S]*?[^`]\1(?!`)/g
const DESTINATION = String.raw`\(\s*(?:<([^>\n]+)>|([^\s()<>]+(?:\([^\s()<>]*\)[^\s()<>]*)*))(?:\s+"([^"]*)")?\s*\)`
const IMAGE = new RegExp(String.raw`!\[([^\]]*)\]` + DESTINATION, 'g')
const LINK = new RegExp(String.raw`\[([^[\]]*)\]` + DESTINATION, 'g')
const HTML_IMAGE = /<img\b[^>]*?\bsrc\s*=\s*["']([^"']+)["'][^>]*>/gi
const BARE_URL = /\bhttps?:\/\/[^\s<>()[\]"'`]+[^\s<>()[\]"'`.,;:!?*_]/g

// collectChatMedia lists what a chat shared, newest first, from its messages oldest first: images and links,
// a person's attachments and the dump's upload notes. A URL shared twice shows once, at its latest message.
export function collectChatMedia(messages: Message[], chatId: string, origin: string): ChatMediaItem[] {
  const found = new Map<string, ChatMediaItem>()
  const add = (raw: string, m: Message, hint: Hint) => {
    const item = classifyUrl(raw, origin, hint)
    if (!item) return
    const prior = found.get(item.key)
    found.set(item.key, {
      ...item,
      name: hint.name?.trim() ? (hint.attachment ? hint.name : cleanLabel(hint.name)) : prior && prior.name !== item.name ? prior.name : item.name,
      kind: prior?.kind === 'image' || prior?.kind === 'video' ? prior.kind : item.kind,
      preview: item.preview || !!prior?.preview,
      seq: m.seq,
      at: m.createdAt,
    })
  }
  for (const m of messages) {
    if (m.origin === 'vcs') continue
    for (const img of m.images ?? []) {
      const mime = img.mime ?? ''
      const kind = mime.startsWith('image/') ? 'image' : mime.startsWith('video/') ? 'video' : 'file'
      add(`/api/chats/${chatId}/images/${img.id}`, m, { kind, name: img.filename || 'attachment', attachment: true })
    }
    if (m.role === 'system') {
      if (m.action?.kind === 'dump.upload' && m.action.url) add(m.action.url, m, {})
      continue
    }
    // Only a plain reply renders its Markdown images; a relay or a person's turn shows its text as written.
    const drawn = m.role === 'assistant' && !m.origin
    scanText(m.text, (url, hint) => add(url, m, { ...hint, drawn: drawn && hint.drawn }))
  }
  return [...found.values()].sort((a, b) => b.seq - a.seq)
}

function scanText(text: string, visit: (url: string, hint: Hint) => void) {
  let rest = text.replace(FENCE, ' ').replace(INLINE_CODE, ' ')
  rest = rest.replace(IMAGE, (_, alt: string, angled: string | undefined, plain: string | undefined, _title: unknown, at: number, all: string) => {
    const url = angled ?? plain ?? ''
    // A line indented four spaces may be a code block, which the transcript prints instead of drawing;
    // a video it draws as a broken image, so only an image counts as already loaded.
    const indented = /^[ >]*(?: {4}|\t)/.test(all.slice(all.lastIndexOf('\n', at) + 1, at))
    const video = VIDEO_EXT.test(pathOf(url))
    visit(url, { kind: video ? 'video' : 'image', name: alt, drawn: !indented && !video })
    return ' '
  })
  rest = rest.replace(HTML_IMAGE, (_, src: string) => {
    visit(src, { kind: VIDEO_EXT.test(pathOf(src)) ? 'video' : 'image' })
    return ' '
  })
  rest = rest.replace(LINK, (_, label: string, angled?: string, plain?: string, title?: string) => {
    const url = angled ?? plain ?? ''
    visit(url, { name: label === url ? undefined : label, page: title === 'Poseidon visualization' })
    return ' '
  })
  for (const url of rest.match(BARE_URL) ?? []) visit(url, {})
}

// classifyUrl says what a URL is, or undefined for a link that is no media, page or file (a PR, a doc).
function classifyUrl(raw: string, origin: string, hint: Hint): Omit<ChatMediaItem, 'seq' | 'at'> | undefined {
  // A relative link in a reply names a file in a repository, not something served here.
  if (!/^(?:https?:\/\/|\/(?![/\\]))/i.test(raw.trim())) return undefined
  let url: URL
  try {
    url = new URL(raw.trim(), origin)
  } catch {
    return undefined
  }
  const home = new URL(origin)
  const sameOrigin = url.origin === home.origin
  const path = decodePath(url.pathname)
  // An encoded slash hides `..` from the URL parser, and the server would follow it out of the dump.
  const dump = /%2f|%5c/i.test(url.pathname) ? null : DUMP_PATH.exec(path)
  // On the dashboard's own host only the dump and attachments are shares; any other path is a page of the app, or a file path.
  if (sameOrigin && !dump && !hint.attachment) return undefined
  if (url.hostname === 'github.com' && GITHUB_SOURCE.test(path)) return undefined
  if (url.searchParams.has('download')) url.searchParams.delete('download')
  const key = (sameOrigin ? '' : url.origin) + url.pathname.replace(/\/index\.html?$/i, '/') + url.search
  const href = sameOrigin ? url.pathname + url.search : url.href
  const inDump = dump?.[2]
  const kind = hint.kind ?? kindOf(path, { page: hint.page, dump: !!dump, preview: url.hostname.endsWith('.' + home.hostname) })
  if (!kind) return undefined
  return {
    key,
    url: href,
    kind,
    name: nameOf(inDump ?? (sameOrigin ? path : url.hostname + path)),
    where: inDump ? folderOf(inDump) : sameOrigin ? '' : url.hostname,
    preview: sameOrigin || !!hint.drawn,
  }
}

function kindOf(path: string, at: { page?: boolean; dump: boolean; preview: boolean }): ChatMediaKind | undefined {
  if (IMAGE_EXT.test(path)) return 'image'
  if (VIDEO_EXT.test(path)) return 'video'
  if (at.page) return 'page'
  if (at.dump) return PAGE_EXT.test(path) || /\/$|\/[^/.]+$/.test(path) ? 'page' : 'file'
  if (DATA_EXT.test(path)) return 'file'
  // A session's preview or a Poseidon app answers on a subdomain of the dashboard's own host.
  return at.preview ? 'page' : undefined
}

// nameOf is a path's last segment, or its folder's for an index page.
function nameOf(path: string): string {
  const parts = path.split('/').filter(Boolean)
  const last = parts.at(-1) ?? path
  if (/^index\.html?$/i.test(last) && parts.length > 1) return parts.at(-2)!
  return last || path
}

function folderOf(path: string): string {
  const parts = path.split('/').filter(Boolean)
  if (parts.length > 1 && /^index\.html?$/i.test(parts.at(-1)!)) parts.pop()
  return parts.slice(0, -1).join('/')
}

function pathOf(raw: string): string {
  return raw.split(/[?#]/)[0]
}

function decodePath(path: string): string {
  try {
    return decodeURIComponent(path)
  } catch {
    return path
  }
}

// cleanLabel drops the Markdown a link's label may carry, so `**report**` reads as report and eval_v2 stays.
function cleanLabel(label: string): string {
  return label.replace(/[*`~]|(?<!\w)_+|_+(?!\w)/g, '').replace(/\s+/g, ' ').trim() || label.trim()
}

// mediaKey is the key a rendered element's src or href is filed under, to find it again in the transcript.
export function mediaKey(raw: string, origin: string): string | undefined {
  return classifyUrl(raw, origin, { kind: 'file', attachment: true })?.key
}
