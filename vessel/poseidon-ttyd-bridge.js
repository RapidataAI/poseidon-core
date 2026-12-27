// Injected into ttyd's page: the dashboard that frames it restyles and focuses the terminal, and hears its
// focus and the ⌘ chords that belong to the dashboard. Only the dashboard's own origin is heard.
(() => {
  if (window.parent === window) return
  const KIND = 'poseidon-term'
  // A vessel is served at <vessel>.<dashboard host>, or through the dashboard's own origin.
  const dashboard = location.hostname.split('.').slice(1).join('.')
  const allowed = (origin) => {
    try {
      const host = new URL(origin).hostname
      return host === location.hostname || host === dashboard
    } catch {
      return false
    }
  }
  let term
  let parentOrigin
  let pending

  // ttyd applies the query's theme only once connected; until then xterm would paint its default grey.
  let initial
  try {
    const q = new URLSearchParams(location.search)
    initial = { theme: q.get('theme') && JSON.parse(q.get('theme')), fontFamily: q.get('fontFamily') }
    if (initial.theme?.background) document.documentElement.style.background = initial.theme.background
  } catch {}

  const post = (msg) => parentOrigin && window.parent.postMessage({ kind: KIND, ...msg }, parentOrigin)

  const apply = (o) => {
    if (o.theme) {
      term.options.theme = o.theme
      document.documentElement.style.background = o.theme.background
    }
    if (o.fontFamily && o.fontFamily !== term.options.fontFamily) {
      const face = o.fontFamily.split(',')[0].replace(/['"]/g, '').trim()
      const font = `${term.options.fontSize}px "${face}"`
      // The symbols face loads only on demand, after xterm has measured and cached its glyphs from a fallback.
      Promise.allSettled([document.fonts?.load(font), document.fonts?.load(font, '⌘→⏺')]).finally(() => {
        term.options.fontFamily = o.fontFamily
        window.dispatchEvent(new Event('resize'))
      })
    }
  }

  const onTerm = (t) => {
    term = t
    // xterm types nothing for a ⌘ chord; the browser's own (copy, paste, reload) still happen.
    t.attachCustomKeyEventHandler((e) => {
      if (e.type !== 'keydown' || !e.metaKey || e.ctrlKey || ['c', 'v', 'x', 'a', 'z'].includes(e.key.toLowerCase())) return true
      post({ op: 'key', key: e.key, code: e.code, shift: e.shiftKey, alt: e.altKey })
      return false
    })
    if (initial) apply(initial)
    if (pending) apply(pending)
    post({ op: 'ready' })
  }

  window.addEventListener('focus', () => post({ op: 'focus', focused: true }))
  window.addEventListener('blur', () => post({ op: 'focus', focused: false }))

  const prior = Object.getOwnPropertyDescriptor(window, 'term')
  Object.defineProperty(window, 'term', {
    configurable: true,
    get: () => (prior?.get ? prior.get() : term),
    set: (t) => {
      prior?.set?.(t)
      onTerm(t)
    },
  })

  window.addEventListener('message', (e) => {
    const m = e.data
    if (!m || m.kind !== KIND || e.source !== window.parent || !allowed(e.origin)) return
    parentOrigin = e.origin
    if (m.op === 'hello' && term) {
      post({ op: 'ready' })
      post({ op: 'focus', focused: document.hasFocus() })
    }
    if (m.op === 'style') term ? apply(m) : (pending = m)
    if (m.op === 'focus') term?.focus()
  })
})()
