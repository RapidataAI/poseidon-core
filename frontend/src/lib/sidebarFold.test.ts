import { beforeEach, describe, expect, it } from 'vitest'
import { setSidebarFold, sidebarFoldOpen } from './sidebarFold'

beforeEach(() => localStorage.clear())

describe('sidebar folds', () => {
  it('stores only a fold that differs from its default', () => {
    setSidebarFold('done', true, false)
    expect(sidebarFoldOpen('done', false)).toBe(true)
    setSidebarFold('done', false, false)
    expect(JSON.parse(localStorage.getItem('poseidon.sidebarFolds')!)).toEqual({})
  })
})
