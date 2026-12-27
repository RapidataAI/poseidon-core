import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { uploadChatImage } from '@/api/hooks'
import { useComposerImages } from '@/lib/composerImages'

vi.mock('@/api/hooks', () => ({ uploadChatImage: vi.fn() }))

afterEach(() => vi.mocked(uploadChatImage).mockReset())

// A file the deployment cannot keep says why on its chip instead of failing silently.
describe('useComposerImages', () => {
  it.each([
    {
      name: 'the gateway refuses the upload',
      upload: new ApiError(503, { error: 'attachments_unconfigured', message: 'no store here' }, 'x'),
      want: 'no store here',
    },
    { name: 'a failure with no reason to show', upload: new Error('network'), want: undefined },
  ])('$name', async ({ upload, want }) => {
    vi.mocked(uploadChatImage).mockRejectedValue(upload)
    const { result } = renderHook(() => useComposerImages())
    act(() => result.current.addFiles([new File(['x'], 'a.txt', { type: 'text/plain' })]))
    await waitFor(() => expect(result.current.images[0]?.status).toBe('error'))
    expect(result.current.images[0].error).toBe(want)
  })
})
