import { describe, expect, it } from 'vitest'
import type { Message } from '@/api/types'
import { collectChatMedia, mediaKey } from './chatMedia'

const ORIGIN = 'https://poseidon.example'
const DUMP = `${ORIGIN}/dump/ada@example.com`

const reply = (seq: number, text: string): Message => ({ role: 'assistant', text, seq, createdAt: `2026-12-01T10:0${seq}:00Z` })

describe('collectChatMedia', () => {
  it.each<[string, Message[], { kind: string; name: string; url: string; where: string; preview: boolean }[]]>([
    [
      'an embedded dump image, named by its alt text',
      [reply(1, `Here it is: ![loss curve](${DUMP}/runs/loss.png)`)],
      [{ kind: 'image', name: 'loss curve', url: '/dump/ada@example.com/runs/loss.png', where: 'runs', preview: true }],
    ],
    [
      'a visualization page, named by its label',
      [reply(1, `[Stopping map](${DUMP}/maps/stop/index.html "Poseidon visualization")`)],
      [{ kind: 'page', name: 'Stopping map', url: '/dump/ada@example.com/maps/stop/index.html', where: 'maps', preview: true }],
    ],
    [
      'a dump folder link is a page, a dump CSV a file',
      [reply(1, `[**recap_v2**](${DUMP}/recap/) and [${DUMP}/data/votes.csv?download=1](${DUMP}/data/votes.csv?download=1)`)],
      [
        { kind: 'page', name: 'recap_v2', url: '/dump/ada@example.com/recap/', where: '', preview: true },
        { kind: 'file', name: 'votes.csv', url: '/dump/ada@example.com/data/votes.csv', where: 'data', preview: true },
      ],
    ],
    [
      'outside media by extension; a PR or a source file on GitHub is no share',
      [reply(1, 'Clip https://cdn.example.org/a/clip.mp4, PR https://github.com/o/r/pull/1, code https://github.com/o/r/blob/main/arch.png')],
      [{ kind: 'video', name: 'clip.mp4', url: 'https://cdn.example.org/a/clip.mp4', where: 'cdn.example.org', preview: false }],
    ],
    [
      'a session preview on a subdomain is a page',
      [reply(1, '[preview](https://app.ves-1.poseidon.example/)')],
      [{ kind: 'page', name: 'preview', url: 'https://app.ves-1.poseidon.example/', where: 'app.ves-1.poseidon.example', preview: false }],
    ],
    [
      'an outside image drawn in a reply previews; the same in a relay or a bare link waits for a click',
      [
        reply(1, '![chart](https://cdn.example.org/c.png) ![clip](https://cdn.example.org/v.mp4) and https://cdn.example.org/d.png\n\n    ![code](https://cdn.example.org/f.png)\n\n>     ![quoted](https://cdn.example.org/q.png)\n\n<p><img src="https://cdn.example.org/e.png"></p> <img src="https://cdn.example.org/w.mp4">'),
        { role: 'user', origin: 'stakeholder', text: '![x](https://evil.example/x.png?leak=1)', seq: 2 },
      ],
      [
        { kind: 'image', name: 'x', url: 'https://evil.example/x.png?leak=1', where: 'evil.example', preview: false },
        { kind: 'image', name: 'chart', url: 'https://cdn.example.org/c.png', where: 'cdn.example.org', preview: true },
        { kind: 'video', name: 'clip', url: 'https://cdn.example.org/v.mp4', where: 'cdn.example.org', preview: false },
        { kind: 'image', name: 'code', url: 'https://cdn.example.org/f.png', where: 'cdn.example.org', preview: false },
        { kind: 'image', name: 'quoted', url: 'https://cdn.example.org/q.png', where: 'cdn.example.org', preview: false },
        { kind: 'image', name: 'e.png', url: 'https://cdn.example.org/e.png', where: 'cdn.example.org', preview: false },
        { kind: 'video', name: 'w.mp4', url: 'https://cdn.example.org/w.mp4', where: 'cdn.example.org', preview: false },
        { kind: 'image', name: 'd.png', url: 'https://cdn.example.org/d.png', where: 'cdn.example.org', preview: false },
      ],
    ],
    [
      'a repository path, a page of the dashboard or a path climbing out of the dump is no share',
      [reply(1, '[handler.go](gateway/web/handler.go), [shot](docs/a.png), [board](/sketches/abc), ![tmp](/tmp/x.png), ![out](/dump/ada@example.com/..%2f..%2fauth%2flogout), ![b](/\\evil.example/x.png)')],
      [],
    ],
    [
      'links inside code are not shared',
      [reply(1, '```\ncurl https://cdn.example.org/a.png\n```\nand `https://cdn.example.org/b.png`')],
      [],
    ],
    [
      'the same file twice shows once, at its latest message, keeping its name',
      [reply(1, `![plot](${DUMP}/p.png)`), reply(2, `again: ${DUMP}/p.png`)],
      [{ kind: 'image', name: 'plot', url: '/dump/ada@example.com/p.png', where: '', preview: true }],
    ],
    [
      "a person's attachments and the dump's upload notes, a staged one too",
      [
        { role: 'user', text: 'see', seq: 1, images: [{ id: 'i1', mime: 'image/jpeg', filename: '_DSC0042.JPG' }, { id: 'i2', mime: 'application/pdf', filename: 'spec.pdf' }] },
        { role: 'system', origin: 'action', text: 'Uploaded `a/index.html` (2 KB) to the file dump.', seq: 2, action: { kind: 'dump.upload', url: `${DUMP}/a/index.html` } },
        { role: 'system', origin: 'action', text: 'Uploaded `s.png` (2 KB) to the file dump.', seq: 3, action: { kind: 'dump.upload', url: `${ORIGIN}/dump/_staged/ada@example.com/s.png` } },
      ],
      [
        { kind: 'image', name: 's.png', url: '/dump/_staged/ada@example.com/s.png', where: '', preview: true },
        { kind: 'page', name: 'a', url: '/dump/ada@example.com/a/index.html', where: '', preview: true },
        { kind: 'image', name: '_DSC0042.JPG', url: '/api/chats/c1/images/i1', where: '', preview: true },
        { kind: 'file', name: 'spec.pdf', url: '/api/chats/c1/images/i2', where: '', preview: true },
      ],
    ],
  ])('%s', (_, messages, want) => {
    const got = collectChatMedia(messages, 'c1', ORIGIN).map(({ kind, name, url, where, preview }) => ({ kind, name, url, where, preview }))
    expect(got).toEqual(want)
  })
})

describe('mediaKey', () => {
  it.each([
    [`${DUMP}/a/index.html`, '/dump/ada@example.com/a/'],
    ['/dump/ada@example.com/a/', '/dump/ada@example.com/a/'],
    ['https://cdn.example.org/x.png?download=1', 'https://cdn.example.org/x.png'],
    ['https://cdn.example.org/x.png?sig=a~b%20c', 'https://cdn.example.org/x.png?sig=a~b%20c'],
  ])('%s', (raw, want) => {
    expect(mediaKey(raw, ORIGIN)).toBe(want)
  })
})
