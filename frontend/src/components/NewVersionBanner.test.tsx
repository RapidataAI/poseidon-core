import { act, fireEvent, render, screen } from '@testing-library/react'
import { NewVersionBanner } from '@/components/NewVersionBanner'

function mount(buildId: string, served: string) {
  document.body.innerHTML = `<script id="poseidon-runtime-config" type="application/json">${JSON.stringify({ buildId })}</script>`
  vi.stubGlobal('fetch', vi.fn(async () => new Response(served)))
  const reload = vi.fn()
  vi.stubGlobal('location', { ...window.location, reload })
  render(<NewVersionBanner />, { container: document.body.appendChild(document.createElement('div')) })
  return reload
}

async function setVisibility(state: DocumentVisibilityState) {
  await act(async () => {
    Object.defineProperty(document, 'visibilityState', { value: state, configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
    await new Promise((r) => setTimeout(r, 0))
  })
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
  localStorage.clear()
})

test('offers a refresh after a new build is deployed, without reloading', async () => {
  const reload = mount('old', 'new')
  await setVisibility('visible')
  expect(screen.getByText(/new version of Poseidon/)).toBeInTheDocument()
  expect(reload).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(reload).toHaveBeenCalledOnce()
})

test('stays hidden while the build is current', async () => {
  mount('same', 'same')
  await setVisibility('visible')
  expect(screen.queryByText(/new version of Poseidon/)).not.toBeInTheDocument()
})

test('never reloads a stale tab when it is hidden', async () => {
  const reload = mount('old', 'new')
  await setVisibility('visible')
  await setVisibility('hidden')
  expect(reload).not.toHaveBeenCalled()
})

test('snoozing hides the banner for an hour', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  mount('old', 'new')
  await setVisibility('visible')
  fireEvent.click(screen.getByRole('button', { name: 'Snooze 1h' }))
  expect(screen.queryByText(/new version of Poseidon/)).not.toBeInTheDocument()
  await act(async () => vi.advanceTimersByTime(60 * 60 * 1000))
  expect(screen.getByText(/new version of Poseidon/)).toBeInTheDocument()
})
