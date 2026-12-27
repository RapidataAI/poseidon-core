import type { Meta, StoryObj } from '@storybook/react-vite'
import { NewVersionBanner } from './NewVersionBanner'

function staleBuild() {
  document.getElementById('poseidon-runtime-config')?.remove()
  const el = Object.assign(document.createElement('script'), { id: 'poseidon-runtime-config', type: 'application/json' })
  el.textContent = JSON.stringify({ buildId: 'old' })
  document.head.appendChild(el)
  const realFetch = window.fetch
  window.fetch = async (input, init) => (String(input) === '/build-id' ? new Response('new') : realFetch(input, init))
  return () => {
    window.fetch = realFetch
    el.remove()
  }
}

const meta = { component: NewVersionBanner } satisfies Meta<typeof NewVersionBanner>
export default meta
export const Stale: StoryObj<typeof meta> = {
  beforeEach: staleBuild,
  play: async ({ canvas }) => {
    // React attaches the listener after paint; an earlier event is lost.
    await new Promise((r) => setTimeout(r, 50))
    document.dispatchEvent(new Event('visibilitychange'))
    await canvas.findByText(/new version of Poseidon/)
  },
}
