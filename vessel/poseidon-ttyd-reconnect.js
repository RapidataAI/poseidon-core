// Injected into ttyd's page: a dropped socket redials behind ttyd's back and keystrokes typed meanwhile are sent
// once it's back. Past GIVE_UP_MS ttyd sees the close (⏎ to reconnect), so a sleeping vessel isn't woken forever.
(() => {
  const Native = window.WebSocket
  const GIVE_UP_MS = 120_000
  const INPUT = '0'.charCodeAt(0)
  const OPEN = 1
  const CLOSED = 3
  // Outlives one socket: what's typed before a give-up is sent after the ⏎ reconnect.
  const queue = []
  let badge

  const term = () => window.term
  const queuedText = () =>
    new TextDecoder().decode(new Uint8Array(queue.flatMap((b) => [...b.subarray(1)]))).replace(/[\x00-\x1f\x7f]/g, '')

  const showBadge = () => {
    if (!badge) {
      badge = document.createElement('div')
      badge.style.cssText =
        'position:fixed;top:8px;right:8px;z-index:20;max-width:60%;padding:4px 10px;border-radius:6px;font:12px/1.4 monospace;' +
        'white-space:nowrap;overflow:hidden;text-overflow:ellipsis;pointer-events:none;opacity:.92'
    }
    const theme = term()?.options.theme ?? {}
    badge.style.background = theme.foreground ?? '#ddd'
    badge.style.color = theme.background ?? '#000'
    const typed = queuedText()
    badge.textContent = 'Reconnecting… keep typing, it is sent when back' + (typed ? ` — ${typed.slice(-40)}` : '')
    if (!badge.isConnected) document.body.append(badge)
  }
  const hideBadge = () => badge?.remove()

  class Resilient extends EventTarget {
    constructor(url, protocols) {
      super()
      this.url = url
      this.protocols = protocols
      this.readyState = 0
      this._binaryType = 'blob'
      this.opened = false
      this.closing = false
      this.dial()
    }

    get binaryType() {
      return this._binaryType
    }
    set binaryType(t) {
      this._binaryType = t
      if (this.ws) this.ws.binaryType = t
    }
    get protocol() {
      return this.ws?.protocol ?? ''
    }

    dial() {
      const ws = new Native(this.url, this.protocols)
      this.ws = ws
      ws.binaryType = this._binaryType
      ws.onopen = () => this.onOpen()
      ws.onmessage = (e) => this.dispatchEvent(new MessageEvent('message', { data: e.data }))
      ws.onclose = (e) => this.onClose(e)
    }

    onOpen() {
      if (!this.opened) {
        this.opened = true
        this.readyState = OPEN
        this.dispatchEvent(new Event('open'))
        return
      }
      // ttyd's own reconnect does the same: the new attach repaints tmux from a blank screen.
      term()?.reset()
      const t = term()
      const init = JSON.parse(new TextDecoder().decode(this.init))
      if (t) Object.assign(init, { columns: t.cols, rows: t.rows })
      this.ws.send(new TextEncoder().encode(JSON.stringify(init)))
      this.flush()
      this.downSince = undefined
      this.attempt = 0
    }

    // The first frame is ttyd's handshake; only typed input is held while down, resize and flow control are stale.
    send(data) {
      const bytes = typeof data === 'string' ? new TextEncoder().encode(data) : new Uint8Array(data.buffer ?? data, data.byteOffset ?? 0, data.byteLength)
      const first = !this.init
      if (first) this.init = bytes.slice()
      if (this.ws.readyState === OPEN) {
        this.ws.send(data)
        if (first) this.flush()
      } else if (bytes[0] === INPUT) {
        queue.push(bytes.slice())
        showBadge()
      }
    }

    flush() {
      while (queue.length && this.ws.readyState === OPEN) this.ws.send(queue.shift())
      if (!queue.length) hideBadge()
    }

    onClose(e) {
      if (!this.opened || this.closing || e.code === 1000) return this.forward(e, false)
      this.downSince ??= Date.now()
      if (Date.now() - this.downSince > GIVE_UP_MS) return this.forward(e, true)
      showBadge()
      const delay = Math.min(250 * 2 ** (this.attempt = (this.attempt ?? 0) + 1), 5_000)
      const retry = () => {
        window.clearTimeout(this.timer)
        window.removeEventListener('online', retry)
        if (!this.closing) this.dial()
      }
      this.timer = window.setTimeout(retry, delay)
      window.addEventListener('online', retry)
    }

    // An error first is what turns ttyd's own auto-reconnect off and shows "Press ⏎ to Reconnect".
    forward(e, error) {
      this.readyState = CLOSED
      hideBadge()
      if (error) this.dispatchEvent(new Event('error'))
      this.dispatchEvent(new CloseEvent('close', { code: e.code, reason: e.reason, wasClean: e.wasClean }))
    }

    close(code, reason) {
      this.closing = true
      window.clearTimeout(this.timer)
      this.ws.close(code, reason)
    }
  }

  function PoseidonWebSocket(url, protocols) {
    return [].concat(protocols ?? []).includes('tty') ? new Resilient(url, protocols) : new Native(url, protocols)
  }
  PoseidonWebSocket.prototype = Native.prototype
  Object.assign(PoseidonWebSocket, { CONNECTING: 0, OPEN, CLOSING: 2, CLOSED })
  window.WebSocket = PoseidonWebSocket
})()
