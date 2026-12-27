// @vitest-environment node
import type { IncomingMessage, ServerResponse } from 'node:http'
import { Readable } from 'node:stream'
import { describe, expect, it } from 'vitest'
import type { Connect, Plugin, ViteDevServer } from 'vite'
import { mockApiPlugin, mockApiPluginName, runtimeConfigPlugin, runtimeConfigPluginName, type MockModules } from '../../mock/server.ts'
import { createStorybookConfig } from '../../storybook-config.ts'

function mountApiMiddleware(mods?: MockModules): Connect.NextHandleFunction {
  let apiHandler: Connect.NextHandleFunction | undefined
  const fakeServer = {
    middlewares: {
      use(route: string, fn: Connect.NextHandleFunction) {
        if (route === '/api') apiHandler = fn
      },
    },
    config: { logger: { info() {} } },
  } as unknown as ViteDevServer

  const plugin = mockApiPlugin(mods)
  const hook = plugin.configureServer
  if (typeof hook === 'function') hook.call({} as never, fakeServer)
  else hook?.handler.call({} as never, fakeServer)
  if (!apiHandler) throw new Error('mockApiPlugin did not register /api middleware')
  return apiHandler
}

async function callMockApi(
  handler: Connect.NextHandleFunction,
  method: string,
  url: string,
  body?: unknown,
): Promise<{ status: number; body: unknown }> {
  const payload = body === undefined ? '' : JSON.stringify(body)
  const req = Readable.from(payload ? [Buffer.from(payload)] : []) as unknown as IncomingMessage
  req.method = method
  req.url = url
  req.headers = body === undefined ? {} : { 'content-type': 'application/json' }

  return new Promise((resolve) => {
    let raw = ''
    const res = {
      statusCode: 200,
      setHeader() {},
      end(chunk?: string | Uint8Array) {
        raw = chunk === undefined ? '' : typeof chunk === 'string' ? chunk : Buffer.from(chunk).toString('utf8')
        resolve({ status: res.statusCode, body: raw ? JSON.parse(raw) : undefined })
      },
    } as unknown as ServerResponse
    handler(req, res, () => resolve({ status: 404, body: undefined }))
  })
}

describe('mockApiPlugin mods.handle precedence', () => {
  const mods: MockModules = {
    ids: ['notes-ext', 'groups-ext'],
    handle({ path, method }) {
      if (path === '/sessions/notes' && method === 'GET') return [200, { items: [{ id: 'n1' }] }]
      if (path === '/sessions/drafts' && method === 'DELETE') return [200, { cleared: true }]
      if (path === '/sessions/custom-id/promote' && method === 'POST') return [200, { promoted: true }]
      if (path === '/chats/groups' && method === 'GET') return [200, { items: [{ id: 'g1' }] }]
      return undefined
    },
  }

  it.each([
    ['GET', '/sessions/notes', 200, { items: [{ id: 'n1' }] }],
    ['DELETE', '/sessions/drafts', 200, { cleared: true }],
    ['POST', '/sessions/custom-id/promote', 200, { promoted: true }],
    ['GET', '/chats/groups', 200, { items: [{ id: 'g1' }] }],
    ['GET', '/sessions/does-not-exist', 404, { error: 'not_found' }],
    ['GET', '/chats/does-not-exist', 404, { error: 'not_found' }],
  ] as const)('routes %s %s to %i before core catch-all 404/204 handlers', async (method, url, status, expected) => {
    const handler = mountApiMiddleware(mods)
    const reply = await callMockApi(handler, method, url)
    expect(reply.status).toBe(status)
    expect(reply.body).toEqual(expected)
  })
})

describe('createStorybookConfig', () => {
  it('deduplicates managed mock plugins and forwards mocks.ids to runtimeConfigPlugin', async () => {
    const mocks: MockModules = { ids: ['custom-mod', 'extra-mod'] }
    const cfg = createStorybookConfig({ stories: ['../custom/**/*.stories.tsx'], mocks, viteConfigPath: '/tmp/vite.config.ts' })
    expect(cfg.framework).toEqual({
      name: '@storybook/react-vite',
      options: { builder: { viteConfigPath: '/tmp/vite.config.ts' } },
    })

    const existing = [
      runtimeConfigPlugin('http://localhost:8080'),
      [runtimeConfigPlugin('http://localhost:8080'), mockApiPlugin(), { name: 'keep-nested' } as Plugin],
      Promise.resolve(mockApiPlugin()),
      Promise.resolve([Promise.resolve(runtimeConfigPlugin('http://localhost:8080')), { name: 'keep-promised' } as Plugin]),
      mockApiPlugin(),
      { name: 'keep-me' } as Plugin,
    ]
    const finalCfg = await cfg.viteFinal!({ plugins: existing }, {} as never)
    const plugins = ((finalCfg.plugins ?? []) as unknown[]).flat(Infinity) as Plugin[]
    expect(plugins.filter((p) => p.name === runtimeConfigPluginName)).toHaveLength(1)
    expect(plugins.filter((p) => p.name === mockApiPluginName)).toHaveLength(1)
    expect(plugins.some((p) => p.name === 'keep-me')).toBe(true)
    expect(plugins.some((p) => p.name === 'keep-nested')).toBe(true)
    expect(plugins.some((p) => p.name === 'keep-promised')).toBe(true)

    const rc = plugins.find((p) => p.name === runtimeConfigPluginName)!
    const transform = rc.transformIndexHtml
    const tags = typeof transform === 'function' ? transform.call({} as never, '', {} as never) : undefined
    const script = Array.isArray(tags) ? (tags[0] as { children?: string }).children ?? '' : ''
    expect(script).toContain('"custom-mod"')
    expect(script).toContain('"extra-mod"')
  })
})
