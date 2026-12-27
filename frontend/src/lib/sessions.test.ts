import { describe, expect, it } from 'vitest'
import type { Session } from '@/api/types'
import { chatModel } from './providers'
import { anyWorking, isOwnChat, isWaiting, isWorking, needsYou, pendingQuestion, usageLimited, waitingReason } from './sessions'

const session = (over: Partial<Session>): Session =>
  ({ name: 'session-abc', phase: 'Running', ready: true, mode: 'cli', ...over }) as Session

describe('isWorking', () => {
  const now = new Date().toISOString()
  const stale = new Date(Date.now() - 60 * 60 * 1000).toISOString()
  it.each([
    ['a busy turn', session({ chats: { c: { activity: 'busy', lastActive: now } } }), true],
    ['a workflow the turn handed off to', session({ chats: { c: { activity: 'idle', backgroundTasks: 1, lastActive: now } } }), true],
    ['subagents in flight', session({ chats: { c: { activity: 'idle', subagents: 2, lastActive: now } } }), true],
    ['idle', session({ chats: { c: { activity: 'idle', lastActive: now } } }), false],
    ['a sibling busy, not this chat', session({ chats: { other: { activity: 'busy', lastActive: now } } }), false],
    ['a stale heartbeat', session({ chats: { c: { activity: 'busy', lastActive: stale } } }), false],
    ['a workflow on a sleeping pod', session({ phase: 'Sleeping', chats: { c: { backgroundTasks: 1 } } }), false],
  ])('%s', (_, s, want) => {
    expect(isWorking(s, 'c')).toBe(want)
  })

  it('rolls up across every chat for the vessel', () => {
    expect(isWorking(session({ chats: { a: { activity: 'idle' }, b: { activity: 'busy', lastActive: now } } }))).toBe(true)
    expect(isWaiting(session({ chats: { a: { activity: 'waiting' } } }))).toBe(true)
    expect(usageLimited(session({ chats: { a: { limit: 'rate_limit' } } }))).toBe(true)
    expect(anyWorking(session({ chats: { a: { activity: 'idle' }, b: { activity: 'busy' } } }))).toBe(true)
    expect(anyWorking(session({ chats: { a: { activity: 'waiting' } } }))).toBe(false)
    expect(anyWorking(session({ phase: 'Sleeping', chats: { a: { activity: 'busy' } } }))).toBe(false)
  })
})

describe('chat scope', () => {
  const s = session({
    chat: 'own',
    chats: { x: { activity: 'waiting', waitingReason: ' Pick one ', waitingKind: 'plan' } },
    pendingQuestions: [{ id: 'q', chatId: 'x', questions: [] }],
  })
  it.each([
    ['the asking chat waits', 'x', true, 'Pick one', 'q'],
    ['the owning chat does not', 'own', false, undefined, undefined],
  ])('%s', (_, chatId, waiting, reason, question) => {
    expect(isWaiting(s, chatId)).toBe(waiting)
    expect(waitingReason(s, chatId)).toBe(reason)
    expect(pendingQuestion(s, chatId)?.id).toBe(question)
    expect(needsYou(s, chatId)).toBe(waiting)
  })

  it.each([
    ['its own chat', { id: 'own' }, s, true],
    ['an extra chat', { id: 'x', sessionKey: 'pane-x' }, s, false],
    ['a row without its session and no pane', { id: 'own' }, undefined, true],
    ['a row without its session on a pane', { id: 'x', sessionKey: 'pane-x' }, undefined, false],
  ])('isOwnChat: %s', (_, chat, live, want) => {
    expect(isOwnChat(chat, live)).toBe(want)
  })
})

describe('chatModel', () => {
  const agent = { model: 'launch', chat: 'own', chats: { own: { model: 'own-pick' }, x: { model: '' } }, sessionModels: { pane: 'recorded' } }
  it.each([
    ['a live override by chat id', { id: 'x', sessionKey: 'pane' }, ''],
    ['a recorded pane override', { sessionKey: 'pane' }, 'recorded'],
    ['the launch model', { id: 'y' }, 'launch'],
    ['no chat: the own chat', undefined, 'own-pick'],
  ])('%s', (_, chat, want) => {
    expect(chatModel(chat, agent)).toBe(want)
  })
})
