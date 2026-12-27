import { createElement, Suspense } from 'react'
import { render } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { installStaleChunkReload, lazyPage, prefetchRoute, registerRoutePrefetch } from './lazyPage'

describe('lazyPage', () => {
  it('loads once, retries after a failure, and prefetches by route pattern', async () => {
    const Page = () => null
    const load = vi.fn().mockRejectedValueOnce(new Error('chunk gone')).mockResolvedValue(Page)
    const Lazy = lazyPage(load)
    await expect(Lazy.preload()).rejects.toThrow('chunk gone')
    await Lazy.preload()
    await Lazy.preload()
    expect(load).toHaveBeenCalledTimes(2)

    const other = vi.fn().mockResolvedValue(Page)
    registerRoutePrefetch('sketches/:sketchId', createElement(lazyPage(other)))
    prefetchRoute('/sketches')
    expect(other).not.toHaveBeenCalled()
    prefetchRoute('/sketches/abc')
    expect(other).toHaveBeenCalledTimes(1)
  })

  it('reloads for a removed chunk only once a page needs it, not on a hover prefetch', async () => {
    const reload = vi.fn()
    vi.stubGlobal('location', { ...window.location, reload })
    installStaleChunkReload()
    // Vite announces a missing chunk with vite:preloadError before the import rejects.
    const missingChunk = async () => {
      await Promise.resolve()
      const e = new Event('vite:preloadError', { cancelable: true })
      window.dispatchEvent(e)
      return e.defaultPrevented ? new Promise<never>(() => {}) : Promise.reject(new Error('chunk gone'))
    }
    const Lazy = lazyPage(vi.fn(missingChunk))
    registerRoutePrefetch('flags/:flagId', createElement(Lazy))

    prefetchRoute('/flags/a')
    await new Promise((r) => setTimeout(r))
    expect(reload).not.toHaveBeenCalled()

    prefetchRoute('/flags/a')
    render(createElement(Suspense, { fallback: null }, createElement(Lazy)))
    await vi.waitFor(() => expect(reload).toHaveBeenCalledTimes(1))
    vi.unstubAllGlobals()
  })
})
