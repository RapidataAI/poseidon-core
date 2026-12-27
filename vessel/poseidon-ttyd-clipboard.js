// Injected into ttyd's page: its xterm.js has no OSC 52 support, the only way tmux and the agent can copy.
// Write-only: a clipboard read request is never answered. A pasted image uploads to the pod and pastes as its path.
(() => {
  let term
  let pending

  const attach = (t) =>
    t.parser.registerOscHandler(52, (data) => {
      const b64 = data.slice(data.indexOf(';') + 1)
      if (!b64 || b64 === '?') return true
      let text
      try {
        text = new TextDecoder().decode(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)))
      } catch {
        return true
      }
      pending = text
      navigator.clipboard?.writeText(text).then(
        () => {
          if (pending === text) pending = undefined
        },
        () => {},
      )
      return true
    })

  Object.defineProperty(window, 'term', {
    configurable: true,
    get: () => term,
    set: (t) => {
      term = t
      attach(t)
    },
  })

  // Safari and Firefox refuse a write no click or key led to; the next ⌘C with nothing selected delivers it.
  document.addEventListener('copy', (e) => {
    if (pending === undefined || e.defaultPrevented || term?.hasSelection()) return
    e.clipboardData.setData('text/plain', pending)
    e.preventDefault()
    pending = undefined
  })

  // Off a Mac, Ctrl+V is the agent's image paste, but xterm sends it as ^V and the agent reads the pod's empty
  // clipboard: hold it back from xterm so the browser pastes, and the handler below uploads the image.
  if (!/Mac|iPhone|iPad/.test(navigator.platform))
    window.addEventListener(
      'keydown',
      (e) => {
        if (e.ctrlKey && !e.shiftKey && !e.altKey && !e.metaKey && e.key.toLowerCase() === 'v') e.stopImmediatePropagation()
      },
      true,
    )

  // xterm.js pastes text only and the agent's own ⌘V reads the pod's empty clipboard: hand it a file path instead.
  window.addEventListener(
    'paste',
    (e) => {
      const data = e.clipboardData
      if (!term || !data) return
      const image = Array.from(data.items).find((i) => i.kind === 'file' && i.type.startsWith('image/'))
      const file = image?.getAsFile()
      if (!file) return
      // A file copied in Finder or Explorer carries its name as text; any other text alongside is the paste.
      const text = data.getData('text/plain').trim()
      if (text && text !== file.name && !/^[^\n]+\.(png|jpe?g|gif|webp)$/i.test(text)) return
      e.preventDefault()
      e.stopImmediatePropagation()
      fetch('/__poseidon/paste', { method: 'POST', headers: { 'X-Poseidon-Paste': '1' }, body: file })
        .then((r) => (r.ok ? r.text() : Promise.reject(new Error(`paste upload failed: ${r.status}`))))
        .then((path) => term.paste(`${path} `))
        .catch((err) => console.warn(err))
    },
    true,
  )
})()
